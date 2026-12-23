package engine

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type LiveFeedState struct {
	facts       []timeline.Fact
	seen        map[string]bool
	latestBars  map[string]pit.MarketBar
	latestBarAv map[string]timeline.UtcMicros
	discIdx     *pit.DisclosureIndex
	fundIdx     *pit.FundamentalIndex
	seriesIdx   *pit.SeriesIndex
}

func NewLiveFeedState() *LiveFeedState {
	return &LiveFeedState{
		seen:        make(map[string]bool),
		latestBars:  make(map[string]pit.MarketBar),
		latestBarAv: make(map[string]timeline.UtcMicros),
		discIdx:     pit.NewDisclosureIndex(),
		fundIdx:     pit.NewFundamentalIndex(),
		seriesIdx:   pit.NewSeriesIndex(),
	}
}

func (s *LiveFeedState) LatestBar(symbol string) (pit.MarketBar, bool) {
	if s == nil {
		return pit.MarketBar{}, false
	}
	b, ok := s.latestBars[symbol]
	return b, ok
}

func liveFactKey(f timeline.Fact) string {
	switch f.Kind {
	case timeline.FactBar:
		if bar, ok := f.Payload.(pit.MarketBar); ok {
			return fmt.Sprintf("bar|%s|%d|%d|%s|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%t|%t|%t|%t",
				f.Symbol, f.TS.Event.Micros(), f.TS.Available.Micros(),
				bar.Date.ISO(), bar.Market, bar.Interval, bar.Session, bar.BarStartUs,
				bar.RawOpen.Ticks(), bar.RawHigh.Ticks(), bar.RawLow.Ticks(), bar.RawClose.Ticks(),
				bar.PrevClose.Ticks(), bar.Volume.Ticks(),
				bar.IsHalted, bar.IsVITriggered, bar.IsDelisted, bar.VerifiedRaw)
		}
	case timeline.FactDisclosure:
		if disc, ok := f.Payload.(pit.DisclosureRecord); ok {
			return fmt.Sprintf("disc|%s|%d|%d|%s|%s|%s|%s|%d|%d|%T|%#v",
				f.Symbol, f.TS.Event.Micros(), f.TS.Available.Micros(),
				strings.TrimSpace(disc.RceptNo), strings.TrimSpace(disc.Supersedes),
				strings.TrimSpace(disc.StockCode), disc.ReportName,
				disc.EventTs.Micros(), disc.AvailableTs.Micros(),
				disc.Payload, disc.Payload)
		}
	case timeline.FactFundamental:
		if rec, ok := f.Payload.(pit.FundamentalRecord); ok {
			return fmt.Sprintf("fund|%s|%d|%d|%s|%s|%s|%s|%s|%s|%s|%d|%d|%d",
				f.Symbol, f.TS.Event.Micros(), f.TS.Available.Micros(),
				rec.Symbol, rec.Metric, rec.PeriodStart.ISO(), rec.PeriodEnd.ISO(),
				rec.ReportCode, rec.FilingID, rec.Unit, rec.Value, rec.ScaleExp, rec.AvailableTs.Micros())
		}
	case timeline.FactSeries:
		if rec, ok := f.Payload.(pit.SeriesRecord); ok {
			return fmt.Sprintf("ser|%s|%d|%d|%s|%s|%s|%s|%d|%d|%s|%d",
				f.Symbol, f.TS.Event.Micros(), f.TS.Available.Micros(),
				rec.Date.ISO(), rec.Series, rec.Symbol, rec.Unit, rec.Value, rec.ScaleExp,
				rec.RevisionID, rec.AvailableTs.Micros())
		}
	}
	return fmt.Sprintf("other|%d|%s|%d|%d|%T|%#v", f.Kind, f.Symbol, f.TS.Event.Micros(), f.TS.Available.Micros(), f.Payload, f.Payload)
}

func (s *LiveFeedState) IngestFacts(facts []timeline.Fact) error {
	if s == nil {
		return fmt.Errorf("engine: nil LiveFeedState")
	}
	if len(facts) == 0 {
		return nil
	}
	if s.seen == nil {
		s.seen = make(map[string]bool)
	}
	batchSeen := make(map[string]bool, len(facts))
	toAdd := make([]timeline.Fact, 0, len(facts))
	keysToAdd := make([]string, 0, len(facts))
	for _, f := range facts {
		if err := validateLiveFact(f); err != nil {
			return err
		}
		k := liveFactKey(f)
		if s.seen[k] || batchSeen[k] {
			continue
		}
		batchSeen[k] = true
		toAdd = append(toAdd, f)
		keysToAdd = append(keysToAdd, k)
	}
	if len(toAdd) == 0 {
		return nil
	}
	staged := make([]timeline.Fact, len(s.facts)+len(toAdd))
	copy(staged, s.facts)
	copy(staged[len(s.facts):], toAdd)
	replay, err := replayLiveFacts(staged)
	if err != nil {
		return err
	}
	s.facts = staged
	for _, k := range keysToAdd {
		s.seen[k] = true
	}
	s.latestBars = replay.bars
	s.latestBarAv = replay.barAv
	s.discIdx = replay.discIdx
	s.fundIdx = replay.fundIdx
	s.seriesIdx = replay.seriesIdx
	return nil
}

func (s *LiveFeedState) IngestFact(f timeline.Fact) error {
	return s.IngestFacts([]timeline.Fact{f})
}

type InvokeRequest struct {
	Strategy     Strategy
	Ledger       *ledger.Ledger
	Decision     timeline.DecisionTime
	Date         timeline.Date
	StepFacts    []timeline.Causal[timeline.Fact]
	PendingBySym map[string]int
}

func validateInvokeRequest(s *LiveFeedState, req InvokeRequest) error {
	if s == nil {
		return fmt.Errorf("engine: nil LiveFeedState")
	}
	if req.Strategy == nil {
		return fmt.Errorf("engine: nil strategy")
	}
	if req.Ledger == nil {
		return fmt.Errorf("engine: nil ledger")
	}
	for _, cf := range req.StepFacts {
		if cf.Available().Micros() > req.Decision.Micros() {
			return fmt.Errorf("%w: step fact available %d exceeds decision %d", ErrInvalidFactPayload, cf.Available().Micros(), req.Decision.Micros())
		}
	}
	return nil
}

func (s *LiveFeedState) InvokeStrategy(req InvokeRequest) ([]execution.OrderRequest, error) {
	if err := validateInvokeRequest(s, req); err != nil {
		return nil, err
	}
	stream, err := timeline.NewStream(s.facts)
	if err != nil {
		return nil, err
	}
	causalFacts := stream.CausalSlice(req.Decision)
	gatedFacts := make([]timeline.Fact, len(causalFacts))
	for i, cf := range causalFacts {
		gatedFacts[i] = cf.Value()
	}
	replay, err := replayLiveFacts(gatedFacts)
	if err != nil {
		return nil, err
	}
	pendCopy := make(map[string]int, len(req.PendingBySym))
	for k, v := range req.PendingBySym {
		pendCopy[k] = v
	}
	ctx := CausalContext{state: &visibleState{
		decision:     req.Decision,
		date:         req.Date,
		stepFacts:    append([]timeline.Causal[timeline.Fact](nil), req.StepFacts...),
		stream:       stream,
		led:          req.Ledger.Clone(),
		marks:        replay.marks,
		latestBars:   replay.bars,
		discIdx:      replay.discIdx,
		fundIdx:      replay.fundIdx,
		seriesIdx:    replay.seriesIdx,
		pendingBySym: pendCopy,
	}}
	orders, err := invokeOnDecision(req.Strategy, &ctx)
	if err != nil {
		return nil, fmt.Errorf("strategy %s at %d: %w", req.Strategy.Name(), req.Decision.Micros(), err)
	}
	if len(orders) == 0 {
		return nil, nil
	}
	return sortOrdersCanonical(orders), nil
}

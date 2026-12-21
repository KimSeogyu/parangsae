package engine

import (
	"fmt"
	"sort"
	"strings"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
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

func validateLiveFact(f timeline.Fact) error {
	if _, err := timeline.NewStream([]timeline.Fact{f}); err != nil {
		return err
	}
	switch f.Kind {
	case timeline.FactBar:
		bar, ok := f.Payload.(pit.MarketBar)
		if !ok {
			return fmt.Errorf("%w: FactBar got %T", ErrInvalidFactPayload, f.Payload)
		}
		if bar.Symbol == "" || bar.Symbol != f.Symbol {
			return fmt.Errorf("%w: FactBar symbol mismatch for %s", ErrInvalidFactPayload, f.Symbol)
		}
	case timeline.FactDisclosure:
		disc, ok := f.Payload.(pit.DisclosureRecord)
		if !ok {
			return fmt.Errorf("%w: FactDisclosure got %T", ErrInvalidFactPayload, f.Payload)
		}
		if strings.TrimSpace(disc.RceptNo) == "" {
			return pit.ErrEmptyRceptNo
		}
	case timeline.FactFundamental:
		rec, ok := f.Payload.(pit.FundamentalRecord)
		if !ok {
			return fmt.Errorf("%w: FactFundamental got %T", ErrInvalidFactPayload, f.Payload)
		}
		if f.Symbol == "" || rec.Symbol != f.Symbol || rec.AvailableTs != f.TS.Available {
			return fmt.Errorf("%w: FactFundamental metadata mismatch for %s", ErrInvalidFactPayload, f.Symbol)
		}
		if _, err := pit.ValidateFundamentalRecord(rec); err != nil {
			return err
		}
	case timeline.FactSeries:
		rec, ok := f.Payload.(pit.SeriesRecord)
		if !ok {
			return fmt.Errorf("%w: FactSeries got %T", ErrInvalidFactPayload, f.Payload)
		}
		if rec.Symbol != f.Symbol || rec.AvailableTs != f.TS.Available {
			return fmt.Errorf("%w: FactSeries metadata mismatch for %s", ErrInvalidFactPayload, f.Symbol)
		}
		if _, err := pit.ValidateSeriesRecord(rec); err != nil {
			return err
		}
	}
	return nil
}

func replayLiveFacts(facts []timeline.Fact) (map[string]pit.MarketBar, map[string]timeline.UtcMicros, map[string]fixed.Price, *pit.DisclosureIndex, *pit.FundamentalIndex, *pit.SeriesIndex, error) {
	stream, err := timeline.NewStream(facts)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, err
	}
	bars := make(map[string]pit.MarketBar)
	barAv := make(map[string]timeline.UtcMicros)
	marks := make(map[string]fixed.Price)
	discIdx := pit.NewDisclosureIndex()
	fundIdx := pit.NewFundamentalIndex()
	seriesIdx := pit.NewSeriesIndex()
	lastAv, ok := stream.LastAvailable()
	if !ok {
		return bars, barAv, marks, discIdx, fundIdx, seriesIdx, nil
	}
	cur := stream.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			break
		}
		f := cf.Value()
		switch f.Kind {
		case timeline.FactBar:
			bar := f.Payload.(pit.MarketBar)
			bars[bar.Symbol] = bar
			barAv[bar.Symbol] = f.TS.Available.Micros()
			if isValidVerifiedCloseMark(bar) {
				marks[bar.Symbol] = bar.RawClose
			} else if _, hasMark := marks[bar.Symbol]; !hasMark && bar.RawClose.Ticks() > 0 && !bar.IsHalted && !bar.IsDelisted && !bar.IsVITriggered {
				marks[bar.Symbol] = bar.RawClose
			}
		case timeline.FactDisclosure:
			disc := f.Payload.(pit.DisclosureRecord)
			if err := discIdx.Add(disc); err != nil {
				return nil, nil, nil, nil, nil, nil, err
			}
		case timeline.FactFundamental:
			rec := f.Payload.(pit.FundamentalRecord)
			if err := fundIdx.Add(rec); err != nil {
				return nil, nil, nil, nil, nil, nil, err
			}
		case timeline.FactSeries:
			rec := f.Payload.(pit.SeriesRecord)
			if err := seriesIdx.Add(rec); err != nil {
				return nil, nil, nil, nil, nil, nil, err
			}
		}
	}
	return bars, barAv, marks, discIdx, fundIdx, seriesIdx, nil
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
	bars, barAv, _, discIdx, fundIdx, seriesIdx, err := replayLiveFacts(staged)
	if err != nil {
		return err
	}
	s.facts = staged
	for _, k := range keysToAdd {
		s.seen[k] = true
	}
	s.latestBars = bars
	s.latestBarAv = barAv
	s.discIdx = discIdx
	s.fundIdx = fundIdx
	s.seriesIdx = seriesIdx
	return nil
}

func (s *LiveFeedState) IngestFact(f timeline.Fact) error {
	return s.IngestFacts([]timeline.Fact{f})
}

func (s *LiveFeedState) InvokeStrategy(
	strat Strategy,
	led *ledger.Ledger,
	decision timeline.DecisionTime,
	date timeline.Date,
	stepFacts []timeline.Causal[timeline.Fact],
	pendingBySym map[string]int,
) ([]execution.OrderRequest, error) {
	if s == nil {
		return nil, fmt.Errorf("engine: nil LiveFeedState")
	}
	if strat == nil {
		return nil, fmt.Errorf("engine: nil strategy")
	}
	if led == nil {
		return nil, fmt.Errorf("engine: nil ledger")
	}
	for _, cf := range stepFacts {
		if cf.Available().Micros() > decision.Micros() {
			return nil, fmt.Errorf("%w: step fact available %d exceeds decision %d", ErrInvalidFactPayload, cf.Available().Micros(), decision.Micros())
		}
	}
	stream, err := timeline.NewStream(s.facts)
	if err != nil {
		return nil, err
	}
	causalFacts := stream.CausalSlice(decision)
	gatedFacts := make([]timeline.Fact, len(causalFacts))
	for i, cf := range causalFacts {
		gatedFacts[i] = cf.Value()
	}
	barsCopy, _, marksCopy, discIdx, fundIdx, seriesIdx, err := replayLiveFacts(gatedFacts)
	if err != nil {
		return nil, err
	}
	pendCopy := make(map[string]int, len(pendingBySym))
	for k, v := range pendingBySym {
		pendCopy[k] = v
	}
	stepCopy := append([]timeline.Causal[timeline.Fact](nil), stepFacts...)
	ctx := CausalContext{
		decision:     decision,
		date:         date,
		stream:       stream,
		stepFacts:    stepCopy,
		led:          led.Clone(),
		marks:        marksCopy,
		latestBars:   barsCopy,
		discIdx:      discIdx,
		fundIdx:      fundIdx,
		seriesIdx:    seriesIdx,
		pendingBySym: pendCopy,
	}
	orders, err := invokeOnDecision(strat, &ctx)
	if err != nil {
		return nil, fmt.Errorf("strategy %s at %d: %w", strat.Name(), decision.Micros(), err)
	}
	if len(orders) == 0 {
		return nil, nil
	}
	canonical := make([]execution.OrderRequest, len(orders))
	copy(canonical, orders)
	sort.SliceStable(canonical, func(i, j int) bool {
		return CompareOrderRequests(canonical[i], canonical[j]) < 0
	})
	return canonical, nil
}

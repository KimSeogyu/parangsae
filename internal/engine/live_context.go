package engine

import (
	"fmt"
	"sort"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type LiveFeedState struct {
	facts      []timeline.Fact
	latestBars map[string]pit.MarketBar
	discIdx    *pit.DisclosureIndex
	fundIdx    *pit.FundamentalIndex
	seriesIdx  *pit.SeriesIndex
}

func NewLiveFeedState() *LiveFeedState {
	return &LiveFeedState{
		latestBars: make(map[string]pit.MarketBar),
		discIdx:    pit.NewDisclosureIndex(),
		fundIdx:    pit.NewFundamentalIndex(),
		seriesIdx:  pit.NewSeriesIndex(),
	}
}

func (s *LiveFeedState) LatestBar(symbol string) (pit.MarketBar, bool) {
	if s == nil {
		return pit.MarketBar{}, false
	}
	b, ok := s.latestBars[symbol]
	return b, ok
}

func (s *LiveFeedState) IngestFact(f timeline.Fact) error {
	switch f.Kind {
	case timeline.FactBar:
		bar, ok := f.Payload.(pit.MarketBar)
		if !ok {
			return fmt.Errorf("%w: FactBar got %T", ErrInvalidFactPayload, f.Payload)
		}
		if bar.Symbol == "" || bar.Symbol != f.Symbol {
			return fmt.Errorf("%w: FactBar symbol mismatch for %s", ErrInvalidFactPayload, f.Symbol)
		}
		s.latestBars[bar.Symbol] = bar
	case timeline.FactDisclosure:
		disc, ok := f.Payload.(pit.DisclosureRecord)
		if !ok {
			return fmt.Errorf("%w: FactDisclosure got %T", ErrInvalidFactPayload, f.Payload)
		}
		if err := s.discIdx.Add(disc); err != nil {
			return err
		}
	case timeline.FactFundamental:
		rec, ok := f.Payload.(pit.FundamentalRecord)
		if !ok {
			return fmt.Errorf("%w: FactFundamental got %T", ErrInvalidFactPayload, f.Payload)
		}
		if f.Symbol == "" || rec.Symbol != f.Symbol || rec.AvailableTs != f.TS.Available {
			return fmt.Errorf("%w: FactFundamental metadata mismatch for %s", ErrInvalidFactPayload, f.Symbol)
		}
		if err := s.fundIdx.Add(rec); err != nil {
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
		if err := s.seriesIdx.Add(rec); err != nil {
			return err
		}
	}
	s.facts = append(s.facts, f)
	return nil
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
	barsCopy := make(map[string]pit.MarketBar, len(s.latestBars))
	marksCopy := make(map[string]fixed.Price, len(s.latestBars))
	for k, v := range s.latestBars {
		barsCopy[k] = v
		if v.RawClose.Ticks() > 0 {
			marksCopy[k] = v.RawClose
		}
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
		discIdx:      s.discIdx,
		fundIdx:      s.fundIdx,
		seriesIdx:    s.seriesIdx,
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

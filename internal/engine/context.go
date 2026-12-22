package engine

import (
	"sort"

	"parangsae/internal/fixed"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type CausalContext struct {
	decision     timeline.DecisionTime
	date         timeline.Date
	stream       *timeline.Stream
	stepFacts    []timeline.Causal[timeline.Fact]
	led          *ledger.Ledger
	marks        map[string]fixed.Price
	latestBars   map[string]pit.MarketBar
	discIdx      *pit.DisclosureIndex
	fundIdx      *pit.FundamentalIndex
	seriesIdx    *pit.SeriesIndex
	pendingBySym map[string]int
	closed       bool
}

func (c *CausalContext) checkOpen() {
	if c == nil || c.closed {
		panic(ErrContextClosed)
	}
}

func (c *CausalContext) close() {
	c.closed = true
	c.stream = nil
	c.stepFacts = nil
	c.led = nil
	c.marks = nil
	c.latestBars = nil
	c.discIdx = nil
	c.fundIdx = nil
	c.seriesIdx = nil
	c.pendingBySym = nil
}

func (c *CausalContext) DecisionTime() timeline.DecisionTime {
	c.checkOpen()
	return c.decision
}

func (c *CausalContext) Date() timeline.Date {
	c.checkOpen()
	return c.date
}

func (c *CausalContext) Cash() fixed.Cash {
	c.checkOpen()
	return c.led.Cash
}

func (c *CausalContext) PendingCash() (fixed.Cash, error) {
	c.checkOpen()
	return c.led.PendingCash()
}

func (c *CausalContext) PositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	if pos := c.led.Positions[symbol]; pos != nil {
		return pos.Qty
	}
	return fixed.Qty{}
}

func (c *CausalContext) UnlockedPositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	return c.led.UnlockedQty(symbol)
}

func (c *CausalContext) Mark(symbol string) (fixed.Price, bool) {
	c.checkOpen()
	m, ok := c.marks[symbol]
	return m, ok
}

func (c *CausalContext) Equity() (fixed.Cash, error) {
	c.checkOpen()
	return c.led.Equity(c.marks)
}

func (c *CausalContext) Position(symbol string) (ledger.Position, bool) {
	c.checkOpen()
	pos := c.led.Positions[symbol]
	if pos == nil || pos.Qty.IsZero() {
		return ledger.Position{}, false
	}
	var lots []ledger.TaxLot
	if len(pos.Lots) > 0 {
		lots = make([]ledger.TaxLot, len(pos.Lots))
		copy(lots, pos.Lots)
	}
	return ledger.Position{
		Symbol:         pos.Symbol,
		Qty:            pos.Qty,
		LockedQty:      pos.LockedQty,
		Lots:           lots,
		CostBasisTicks: pos.CostBasisTicks,
	}, true
}

func (c *CausalContext) HeldSymbols() []string {
	c.checkOpen()
	if len(c.led.Positions) == 0 {
		return nil
	}
	out := make([]string, 0, len(c.led.Positions))
	for sym, pos := range c.led.Positions {
		if pos != nil && !pos.Qty.IsZero() {
			out = append(out, sym)
		}
	}
	sort.Strings(out)
	return out
}

func (c *CausalContext) ShortPositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	if sp := c.led.ShortPositions[symbol]; sp != nil {
		return sp.Qty
	}
	return fixed.Qty{}
}

func (c *CausalContext) ShortHeldSymbols() []string {
	c.checkOpen()
	if len(c.led.ShortPositions) == 0 {
		return nil
	}
	out := make([]string, 0, len(c.led.ShortPositions))
	for sym, sp := range c.led.ShortPositions {
		if sp != nil && !sp.Qty.IsZero() {
			out = append(out, sym)
		}
	}
	sort.Strings(out)
	return out
}

func (c *CausalContext) HasPendingOrder(symbol string) bool {
	c.checkOpen()
	return c.pendingBySym[symbol] > 0
}

func (c *CausalContext) Ledger() *ledger.Ledger {
	c.checkOpen()
	return c.led.Clone()
}

func (c *CausalContext) StepFacts() func(yield func(timeline.Causal[timeline.Fact]) bool) {
	c.checkOpen()
	return func(yield func(timeline.Causal[timeline.Fact]) bool) {
		c.checkOpen()
		for _, cf := range c.stepFacts {
			if !yield(cf) {
				return
			}
		}
	}
}

func (c *CausalContext) Facts() []timeline.Causal[timeline.Fact] {
	c.checkOpen()
	return c.stream.CausalSlice(c.decision)
}

func (c *CausalContext) LatestBar(symbol string) (pit.MarketBar, bool) {
	c.checkOpen()
	b, ok := c.latestBars[symbol]
	return b, ok
}

func (c *CausalContext) ActiveDisclosures() []pit.DisclosureRecord {
	c.checkOpen()
	return c.discIdx.Active()
}

func (c *CausalContext) LatestFundamental(symbol, metric string) (pit.FundamentalRecord, bool) {
	c.checkOpen()
	return c.fundIdx.Latest(symbol, metric)
}

func (c *CausalContext) FundamentalHistory(symbol, metric string) []pit.FundamentalRecord {
	c.checkOpen()
	return c.fundIdx.History(symbol, metric)
}

func (c *CausalContext) LatestSeries(series, symbol string) (pit.SeriesRecord, bool) {
	c.checkOpen()
	return c.seriesIdx.Latest(series, symbol)
}

func (c *CausalContext) SeriesHistory(series, symbol string) []pit.SeriesRecord {
	c.checkOpen()
	return c.seriesIdx.History(series, symbol)
}

package engine

import (
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type visibleState struct {
	decision     timeline.DecisionTime
	date         timeline.Date
	stepFacts    []timeline.Causal[timeline.Fact]
	stream       *timeline.Stream
	led          *ledger.Ledger
	marks        map[string]fixed.Price
	latestBars   map[string]pit.MarketBar
	books        *bookState
	discIdx      *pit.DisclosureIndex
	fundIdx      *pit.FundamentalIndex
	seriesIdx    *pit.SeriesIndex
	pendingBySym map[string]int
}

func newVisibleState(stream *timeline.Stream, led *ledger.Ledger, marks map[string]fixed.Price) visibleState {
	return visibleState{
		stream:       stream,
		led:          led,
		marks:        marks,
		latestBars:   make(map[string]pit.MarketBar),
		books:        newBookState(),
		discIdx:      pit.NewDisclosureIndex(),
		fundIdx:      pit.NewFundamentalIndex(),
		seriesIdx:    pit.NewSeriesIndex(),
		pendingBySym: make(map[string]int),
	}
}

type CausalContext struct {
	state *visibleState
}

func (c *CausalContext) checkOpen() {
	if c == nil || c.state == nil {
		panic(ErrContextClosed)
	}
}

func (c *CausalContext) close() {
	c.state = nil
}

func (c *CausalContext) DecisionTime() timeline.DecisionTime {
	c.checkOpen()
	return c.state.decision
}

func (c *CausalContext) Date() timeline.Date {
	c.checkOpen()
	return c.state.date
}

func (c *CausalContext) Cash() fixed.Cash {
	c.checkOpen()
	return c.state.led.Cash
}

func (c *CausalContext) PendingCash() (fixed.Cash, error) {
	c.checkOpen()
	return c.state.led.PendingCash()
}

func (c *CausalContext) PositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	if pos := c.state.led.Positions[symbol]; pos != nil {
		return pos.Qty
	}
	return fixed.Qty{}
}

func (c *CausalContext) UnlockedPositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	return c.state.led.UnlockedQty(symbol)
}

func (c *CausalContext) Mark(symbol string) (fixed.Price, bool) {
	c.checkOpen()
	m, ok := c.state.marks[symbol]
	return m, ok
}

func (c *CausalContext) Equity() (fixed.Cash, error) {
	c.checkOpen()
	return c.state.led.Equity(c.state.marks)
}

func (c *CausalContext) Position(symbol string) (ledger.Position, bool) {
	c.checkOpen()
	pos := c.state.led.Positions[symbol]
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
	if len(c.state.led.Positions) == 0 {
		return nil
	}
	return c.AppendHeldSymbols(make([]string, 0, len(c.state.led.Positions)))
}

func (c *CausalContext) AppendHeldSymbols(syms []string) []string {
	c.checkOpen()
	appended := len(syms)
	for sym, pos := range c.state.led.Positions {
		if pos != nil && !pos.Qty.IsZero() {
			syms = append(syms, sym)
		}
	}
	sort.Strings(syms[appended:])
	return syms
}

func (c *CausalContext) ShortPositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	if sp := c.state.led.ShortPositions[symbol]; sp != nil {
		return sp.Qty
	}
	return fixed.Qty{}
}

func (c *CausalContext) ShortHeldSymbols() []string {
	c.checkOpen()
	if len(c.state.led.ShortPositions) == 0 {
		return nil
	}
	out := make([]string, 0, len(c.state.led.ShortPositions))
	for sym, sp := range c.state.led.ShortPositions {
		if sp != nil && !sp.Qty.IsZero() {
			out = append(out, sym)
		}
	}
	sort.Strings(out)
	return out
}

func (c *CausalContext) HasPendingOrder(symbol string) bool {
	c.checkOpen()
	return c.state.pendingBySym[symbol] > 0
}

func (c *CausalContext) Ledger() *ledger.Ledger {
	c.checkOpen()
	return c.state.led.Clone()
}

func (c *CausalContext) StepFacts() func(yield func(timeline.Causal[timeline.Fact]) bool) {
	c.checkOpen()
	return func(yield func(timeline.Causal[timeline.Fact]) bool) {
		c.checkOpen()
		for _, cf := range c.state.stepFacts {
			if !yield(cf) {
				return
			}
			c.checkOpen()
		}
	}
}

func (c *CausalContext) Facts() []timeline.Causal[timeline.Fact] {
	c.checkOpen()
	return c.state.stream.CausalSlice(c.state.decision)
}

func (c *CausalContext) LatestBar(symbol string) (pit.MarketBar, bool) {
	c.checkOpen()
	b, ok := c.state.latestBars[symbol]
	return b, ok
}

func (c *CausalContext) LatestTradeTick(symbol string) (pit.TradeTick, bool) {
	c.checkOpen()
	if c.state.books == nil {
		return pit.TradeTick{}, false
	}
	t, ok := c.state.books.latestTrades[symbol]
	return t, ok
}

func (c *CausalContext) LatestQuoteL1(symbol string) (pit.QuoteL1, bool) {
	c.checkOpen()
	if c.state.books == nil {
		return pit.QuoteL1{}, false
	}
	q, ok := c.state.books.latestQuotes[symbol]
	return q.QuoteL1, ok
}

func (c *CausalContext) OrderBook(symbol string) (pit.OrderBookL2, bool) {
	c.checkOpen()
	if c.state.books == nil {
		return pit.OrderBookL2{}, false
	}
	b, ok := c.state.books.l2Books[symbol]
	if !ok {
		return pit.OrderBookL2{}, false
	}
	return b.snapshot(), true
}

func (c *CausalContext) ActiveDisclosures() []pit.DisclosureRecord {
	c.checkOpen()
	return c.state.discIdx.Active()
}

func (c *CausalContext) LatestFundamental(symbol, metric string) (pit.FundamentalRecord, bool) {
	c.checkOpen()
	return c.state.fundIdx.Latest(symbol, metric)
}

func (c *CausalContext) FundamentalHistory(symbol, metric string) []pit.FundamentalRecord {
	c.checkOpen()
	return c.state.fundIdx.History(symbol, metric)
}

func (c *CausalContext) LatestSeries(series, symbol string) (pit.SeriesRecord, bool) {
	c.checkOpen()
	return c.state.seriesIdx.Latest(series, symbol)
}

func (c *CausalContext) SeriesHistory(series, symbol string) []pit.SeriesRecord {
	c.checkOpen()
	return c.state.seriesIdx.History(series, symbol)
}

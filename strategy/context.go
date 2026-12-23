package strategy

import (
	"math"

	"github.com/KimSeogyu/parangsae/fixed"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

// ContextBindings wires fixed-point causal state accessors into a strategy Context.
type ContextBindings struct {
	// Date returns the calendar date of the current decision step.
	Date func() timeline.Date

	// DecisionTime returns the causal cutoff timestamp of the current step.
	DecisionTime func() timeline.DecisionTime

	// Cash returns settled cash in 10^8 fixed-point ticks.
	Cash func() fixed.Cash

	// Equity returns total mark-to-market equity in 10^8 fixed-point ticks.
	Equity func() (fixed.Cash, error)

	// PositionQty returns current long position quantity in 10^8 fixed-point ticks.
	PositionQty func(symbol string) fixed.Qty

	// HeldSymbols returns sorted symbols currently held in long positions.
	HeldSymbols func() []string

	// Mark returns the latest verified mark price for symbol, if available.
	Mark func(symbol string) (fixed.Price, bool)

	// LatestBar returns the latest visible MarketBar for symbol, if available.
	LatestBar func(symbol string) (intpit.MarketBar, bool)

	// LatestTradeTick returns the latest visible TradeTick for symbol, if available.
	LatestTradeTick func(symbol string) (intpit.TradeTick, bool)

	// LatestQuoteL1 returns the latest visible QuoteL1 for symbol, if available.
	LatestQuoteL1 func(symbol string) (intpit.QuoteL1, bool)

	// OrderBook returns a cloned L2 OrderBook for symbol, if available.
	OrderBook func(symbol string) (intpit.OrderBookL2, bool)

	// StepBars returns market bars that arrived at the current decision step.
	StepBars func() []intpit.MarketBar

	// HasPendingOrder reports whether symbol currently has an unfilled working order.
	HasPendingOrder func(symbol string) bool

	// LatestSeries returns the latest visible macro or reference series record.
	LatestSeries func(series, symbol string) (intpit.SeriesRecord, bool)
}

// Context provides read-only causal market, portfolio, and series access inside OnBar.
type Context struct {
	b ContextBindings
}

// NewContext wraps ContextBindings into a strategy Context.
func NewContext(b ContextBindings) *Context {
	return &Context{b: b}
}

// Date returns the calendar date of the current decision step.
func (c *Context) Date() timeline.Date {
	return c.b.Date()
}

// DecisionTime returns the causal cutoff timestamp of the current decision step.
func (c *Context) DecisionTime() timeline.DecisionTime {
	return c.b.DecisionTime()
}

// Cash returns available settled cash as float64 currency units.
func (c *Context) Cash() float64 {
	return float64(c.b.Cash().Ticks()) / float64(fixed.Scale)
}

// CashFixed returns available settled cash in exact 10^8 fixed-point ticks.
func (c *Context) CashFixed() fixed.Cash {
	return c.b.Cash()
}

// Equity returns total mark-to-market account equity as float64 currency units.
func (c *Context) Equity() (float64, error) {
	eq, err := c.b.Equity()
	if err != nil {
		return 0, err
	}
	return float64(eq.Ticks()) / float64(fixed.Scale), nil
}

// PositionQty returns current long holdings for symbol as float64 units.
func (c *Context) PositionQty(symbol string) float64 {
	return float64(c.b.PositionQty(symbol).Ticks()) / float64(fixed.Scale)
}

// Mark returns the latest verified mark price for symbol as float64.
func (c *Context) Mark(symbol string) (float64, bool) {
	p, ok := c.b.Mark(symbol)
	if !ok {
		return 0, false
	}
	return float64(p.Ticks()) / float64(fixed.Scale), true
}

// Bar returns the latest visible Bar for symbol.
func (c *Context) Bar(symbol string) (Bar, bool) {
	mb, ok := c.b.LatestBar(symbol)
	if !ok {
		return Bar{}, false
	}
	return barFromPIT(mb), true
}

// StepBars returns all market bars visible for the first time at the current step.
func (c *Context) StepBars() []Bar {
	raw := c.b.StepBars()
	if len(raw) == 0 {
		return nil
	}
	out := make([]Bar, len(raw))
	for i, mb := range raw {
		out[i] = barFromPIT(mb)
	}
	return out
}

// HasPendingOrder reports whether symbol currently has an open queued order.
func (c *Context) HasPendingOrder(symbol string) bool {
	return c.b.HasPendingOrder(symbol)
}

// Series returns the latest visible value of a macro or reference series.
func (c *Context) Series(series, symbol string) (float64, bool) {
	rec, ok := c.b.LatestSeries(series, symbol)
	if !ok {
		return 0, false
	}
	return float64(rec.Value) * math.Pow10(int(rec.ScaleExp)), true
}

func barFromPIT(mb intpit.MarketBar) Bar {
	scale := float64(fixed.Scale)
	return Bar{
		Date:        mb.Date,
		Symbol:      mb.Symbol,
		Market:      mb.Market,
		Open:        float64(mb.RawOpen.Ticks()) / scale,
		High:        float64(mb.RawHigh.Ticks()) / scale,
		Low:         float64(mb.RawLow.Ticks()) / scale,
		Close:       float64(mb.RawClose.Ticks()) / scale,
		PrevClose:   float64(mb.PrevClose.Ticks()) / scale,
		Volume:      float64(mb.Volume.Ticks()) / scale,
		VerifiedRaw: mb.VerifiedRaw,
	}
}

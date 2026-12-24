// Package strategy defines the public Strategy interface, bar/order models, and float-to-fixed builders.
package strategy

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intexecution "github.com/KimSeogyu/parangsae/internal/execution"
	intledger "github.com/KimSeogyu/parangsae/internal/ledger"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

// ErrInvalidOrderInput indicates invalid order parameters such as NaN, Inf, or non-positive amounts.
var ErrInvalidOrderInput = errors.New("strategy: invalid order input")

// Side identifies buy or sell direction for an Order.
type Side = intledger.Side

const (
	// SideBuy represents a buy order.
	SideBuy Side = intledger.SideBuy

	// SideSell represents a sell order.
	SideSell Side = intledger.SideSell
)

// OrderType specifies the execution price condition of an Order.
type OrderType = intexecution.OrderType

const (
	// OrderMarket executes at the next eligible market price.
	OrderMarket OrderType = intexecution.OrderMarket

	// OrderLimit executes at limitPrice or better.
	OrderLimit OrderType = intexecution.OrderLimit

	// OrderStop triggers a market order once stopPrice is reached.
	OrderStop OrderType = intexecution.OrderStop

	// OrderStopLimit triggers a limit order once stopPrice is reached.
	OrderStopLimit OrderType = intexecution.OrderStopLimit
)

// TimeInForce specifies the lifetime and session behavior of an Order.
type TimeInForce = intexecution.TimeInForce

const (
	// TIFDay fills on the first bar after the fill delay or is rejected, so on intraday bars it lasts one bar
	// and not the whole day. Matched against quotes or an order book it lasts until that session ends, but a
	// bar still ends it after one try.
	TIFDay TimeInForce = intexecution.TIFDay

	// TIFGTC remains active across sessions up to the engine TTL.
	TIFGTC TimeInForce = intexecution.TIFGTC

	// TIFMOO executes at the open of the next regular bar, which is the opening auction only for daily bars.
	// It is rejected when it is matched against quotes or an order book instead of a bar.
	TIFMOO TimeInForce = intexecution.TIFMOO

	// TIFMOC executes at the close of the next regular bar, which is the closing auction only for daily bars.
	// It is rejected when it is matched against quotes or an order book instead of a bar.
	TIFMOC TimeInForce = intexecution.TIFMOC
)

// Bar represents a decoded OHLCV market bar presented to strategies.
type Bar struct {
	// Date is the market session date.
	Date timeline.Date

	// Symbol is the instrument ticker or code.
	Symbol string

	// Market identifies the trading venue and regulatory rules.
	Market instrument.Market

	// Open is the session opening price.
	Open float64

	// High is the session highest price.
	High float64

	// Low is the session lowest price.
	Low float64

	// Close is the session closing price.
	Close float64

	// PrevClose is the prior session closing price.
	PrevClose float64

	// Volume is the traded volume during the bar.
	Volume float64

	// VerifiedRaw indicates the prices come from an unadjusted verified source.
	VerifiedRaw bool
}

// Order represents a strategy-emitted order in exact 10^8 fixed-point ticks.
type Order struct {
	// ClientOrderID uniquely identifies the order; auto-assigned by the engine if empty.
	ClientOrderID string

	// Symbol is the target instrument ticker or code.
	Symbol string

	// Market optionally overrides the symbol market; inferred from bars if zero.
	Market instrument.Market

	// Side specifies buy or sell.
	Side Side

	// Type specifies market, limit, stop, or stop-limit execution.
	Type OrderType

	// TIF specifies time-in-force (defaults to TIFDay when zero).
	TIF TimeInForce

	// Qty is the order quantity in 10^8 fixed-point ticks.
	Qty fixed.Qty

	// LimitPrice is the limit price for limit and stop-limit orders.
	LimitPrice fixed.Price

	// StopPrice is the trigger price for stop and stop-limit orders.
	StopPrice fixed.Price

	// ReduceOnly restricts the order to reducing an existing position.
	ReduceOnly bool
}

// Strategy defines a causal trading strategy evaluated at each decision step.
// The court records the fields of a fresh instance as the trial parameters, so keep parameters in plain
// value fields: a nested pointer, func, or channel is recorded as a memory address, which differs in every run.
// Every element of a slice or map field is recorded too, and a very large record makes the court fail. Build a
// large table in OnBar, or give it an exported field whose type has a String method that identifies its contents.
// A String or Format method on the strategy itself replaces the recorded fields, so it must print every parameter.
type Strategy interface {
	// Name returns the stable identifier for this strategy.
	Name() string

	// OnBar evaluates newly visible facts at ctx.DecisionTime and returns orders to submit.
	OnBar(ctx *Context) ([]Order, error)
}

// NewBarFact converts a daily Bar into a bitemporal timeline.Fact available at instrument.DailyBarCloseMicros.
// It rejects an unknown Market and prices outside [Low, High], and marks a zero-volume session as halted.
// A halted session may leave Open, High, and Low all zero, but it always needs a Close.
func NewBarFact(seq uint64, bar Bar) (timeline.Fact, error) {
	sym := strings.TrimSpace(bar.Symbol)
	if sym == "" || bar.Date.IsZero() {
		return timeline.Fact{}, fmt.Errorf("%w: symbol and date required", ErrInvalidOrderInput)
	}
	if _, err := instrument.FormatMarket(bar.Market); err != nil {
		return timeline.Fact{}, fmt.Errorf("%w: %w", ErrInvalidOrderInput, err)
	}
	prices, err := parseBarPrices(bar)
	if err != nil {
		return timeline.Fact{}, err
	}
	vol, err := parseBarVolume(bar.Volume)
	if err != nil {
		return timeline.Fact{}, err
	}
	closeUs := instrument.DailyBarCloseMicros(bar.Date, bar.Market)
	return timeline.Fact{
		TS: timeline.Timestamps{
			Event:     timeline.NewEventTs(closeUs),
			Available: timeline.NewAvailableTs(closeUs),
			Received:  timeline.NewReceivedTs(closeUs),
		},
		Seq:    seq,
		Symbol: sym,
		Kind:   timeline.FactBar,
		Payload: intpit.MarketBar{
			Date:        bar.Date,
			Symbol:      sym,
			Market:      bar.Market,
			RawOpen:     prices[0],
			RawHigh:     prices[1],
			RawLow:      prices[2],
			RawClose:    prices[3],
			PrevClose:   prices[4],
			Volume:      vol,
			IsHalted:    vol.IsZero(),
			VerifiedRaw: bar.VerifiedRaw,
		},
	}, nil
}

func parseBarVolume(v float64) (fixed.Qty, error) {
	if v == 0 {
		return fixed.Qty{}, nil
	}
	return QtyFromFloat(v)
}

func parseBarPrices(bar Bar) ([5]fixed.Price, error) {
	var out [5]fixed.Price
	untraded := bar.Open == 0 && bar.High == 0 && bar.Low == 0 && bar.Volume == 0
	raws := [5]float64{bar.Open, bar.High, bar.Low, bar.Close, bar.PrevClose}
	mayBeZero := [5]bool{untraded, untraded, untraded, false, true}
	for i, v := range raws {
		if v == 0 && mayBeZero[i] {
			continue
		}
		p, err := PriceFromFloat(v)
		if err != nil {
			return out, err
		}
		out[i] = p
	}
	open, high, low, last := out[0].Ticks(), out[1].Ticks(), out[2].Ticks(), out[3].Ticks()
	if !untraded && (low > min(open, last) || high < max(open, last)) {
		return out, fmt.Errorf("%w: open %v and close %v must lie within low %v and high %v",
			ErrInvalidOrderInput, bar.Open, bar.Close, bar.Low, bar.High)
	}
	return out, nil
}

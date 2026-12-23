package strategy

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
)

const rebalanceReserveFactor = 1.015

func floatToPositiveTicks(v float64) (int64, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0, fmt.Errorf("%w: non-finite or non-positive value %v", ErrInvalidOrderInput, v)
	}
	scaled := math.Round(v * float64(fixed.Scale))
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) || scaled < 1 || scaled >= float64(math.MaxInt64) {
		return 0, fmt.Errorf("%w: value %v out of fixed-point range", ErrInvalidOrderInput, v)
	}
	return int64(scaled), nil
}

// PriceFromFloat converts a positive finite float64 price into fixed.Price ticks.
func PriceFromFloat(v float64) (fixed.Price, error) {
	ticks, err := floatToPositiveTicks(v)
	if err != nil {
		return fixed.Price{}, err
	}
	p, err := fixed.NewPrice(ticks)
	if err != nil {
		return fixed.Price{}, fmt.Errorf("%w: %w", ErrInvalidOrderInput, err)
	}
	return p, nil
}

// QtyFromFloat converts a positive finite float64 quantity into fixed.Qty ticks.
func QtyFromFloat(v float64) (fixed.Qty, error) {
	ticks, err := floatToPositiveTicks(v)
	if err != nil {
		return fixed.Qty{}, err
	}
	q, err := fixed.NewQty(ticks)
	if err != nil {
		return fixed.Qty{}, fmt.Errorf("%w: %w", ErrInvalidOrderInput, err)
	}
	return q, nil
}

func validateOrderSymbol(symbol string) (string, error) {
	sym := strings.TrimSpace(symbol)
	if sym == "" {
		return "", fmt.Errorf("%w: empty symbol", ErrInvalidOrderInput)
	}
	return sym, nil
}

// MarketBuy constructs a day market buy Order for qty units of symbol.
func MarketBuy(symbol string, qty float64) (Order, error) {
	sym, err := validateOrderSymbol(symbol)
	if err != nil {
		return Order{}, err
	}
	q, err := QtyFromFloat(qty)
	if err != nil {
		return Order{}, err
	}
	return Order{Symbol: sym, Side: SideBuy, Type: OrderMarket, TIF: TIFDay, Qty: q}, nil
}

// MarketSell constructs a day market sell Order for qty units of symbol.
func MarketSell(symbol string, qty float64) (Order, error) {
	sym, err := validateOrderSymbol(symbol)
	if err != nil {
		return Order{}, err
	}
	q, err := QtyFromFloat(qty)
	if err != nil {
		return Order{}, err
	}
	return Order{Symbol: sym, Side: SideSell, Type: OrderMarket, TIF: TIFDay, Qty: q}, nil
}

// LimitBuy constructs a day limit buy Order for qty units at limitPrice.
func LimitBuy(symbol string, qty, limitPrice float64) (Order, error) {
	sym, err := validateOrderSymbol(symbol)
	if err != nil {
		return Order{}, err
	}
	q, err := QtyFromFloat(qty)
	if err != nil {
		return Order{}, err
	}
	lp, err := PriceFromFloat(limitPrice)
	if err != nil {
		return Order{}, err
	}
	return Order{Symbol: sym, Side: SideBuy, Type: OrderLimit, TIF: TIFDay, Qty: q, LimitPrice: lp}, nil
}

// LimitSell constructs a day limit sell Order for qty units at limitPrice.
func LimitSell(symbol string, qty, limitPrice float64) (Order, error) {
	sym, err := validateOrderSymbol(symbol)
	if err != nil {
		return Order{}, err
	}
	q, err := QtyFromFloat(qty)
	if err != nil {
		return Order{}, err
	}
	lp, err := PriceFromFloat(limitPrice)
	if err != nil {
		return Order{}, err
	}
	return Order{Symbol: sym, Side: SideSell, Type: OrderLimit, TIF: TIFDay, Qty: q, LimitPrice: lp}, nil
}

// TargetShares emits the delta market order needed to reach target units of symbol.
// KRX targets are rounded down to whole shares once any fact of symbol is visible.
// It emits nothing while symbol has any pending order, including a resting GTC limit or stop, so a changed
// target takes effect only after that order fills or expires. For an immediate exit use MarketSell. The resting
// order stays active after that exit, so set ReduceOnly on it if the engine allows shorts.
func TargetShares(ctx *Context, symbol string, target float64) (Order, bool, error) {
	if ctx == nil || ctx.b.PositionQty == nil || ctx.b.HasPendingOrder == nil || ctx.b.LatestBar == nil {
		return Order{}, false, fmt.Errorf("%w: nil context", ErrInvalidOrderInput)
	}
	if math.IsNaN(target) || math.IsInf(target, 0) || target < 0 {
		return Order{}, false, fmt.Errorf("%w: invalid target shares %v", ErrInvalidOrderInput, target)
	}
	if ctx.HasPendingOrder(symbol) {
		return Order{}, false, nil
	}
	if isKRXSymbol(ctx, symbol) {
		target = math.Floor(target)
	}
	diff := target - ctx.PositionQty(symbol)
	if math.Abs(diff)*float64(fixed.Scale) < 1 {
		return Order{}, false, nil
	}
	if diff > 0 {
		ord, err := MarketBuy(symbol, diff)
		return ord, err == nil, err
	}
	return sellDownTo(ctx, symbol, target)
}

func sellDownTo(ctx *Context, symbol string, target float64) (Order, bool, error) {
	sym, err := validateOrderSymbol(symbol)
	if err != nil {
		return Order{}, false, err
	}
	sell := ctx.b.PositionQty(symbol).Ticks() - int64(math.Round(target*float64(fixed.Scale)))
	if isKRXSymbol(ctx, symbol) {
		sell -= sell % fixed.Scale
	}
	if sell <= 0 {
		return Order{}, false, nil
	}
	qty, err := fixed.NewQty(sell)
	if err != nil {
		return Order{}, false, fmt.Errorf("%w: %w", ErrInvalidOrderInput, err)
	}
	return Order{Symbol: sym, Side: SideSell, Type: OrderMarket, TIF: TIFDay, Qty: qty, ReduceOnly: true}, true, nil
}

// RebalanceWeights computes deterministic sell-first orders to match target portfolio weights.
// A positive weight on a symbol without a visible price is an error, so callers that mix listing dates
// should weight only the symbols for which ctx.Mark reports a price.
func RebalanceWeights(ctx *Context, weights map[string]float64) ([]Order, error) {
	if ctx == nil || ctx.b.Equity == nil {
		return nil, fmt.Errorf("%w: nil context", ErrInvalidOrderInput)
	}
	if err := validateTargetWeights(weights); err != nil {
		return nil, err
	}
	eq, err := ctx.Equity()
	if err != nil {
		return nil, err
	}
	if eq <= 0 {
		return nil, nil
	}
	syms := collectRebalanceSymbols(ctx, weights)
	return buildRebalanceOrders(ctx, syms, weights, eq)
}

func validateTargetWeights(weights map[string]float64) error {
	sum := 0.0
	for sym, w := range weights {
		if strings.TrimSpace(sym) == "" {
			return fmt.Errorf("%w: empty symbol in weights", ErrInvalidOrderInput)
		}
		if math.IsNaN(w) || math.IsInf(w, 0) || w < 0 {
			return fmt.Errorf("%w: invalid weight %v for %s", ErrInvalidOrderInput, w, sym)
		}
		sum += w
	}
	if sum > 1.0+1e-9 {
		return fmt.Errorf("%w: total weight %.6f exceeds 1.0", ErrInvalidOrderInput, sum)
	}
	return nil
}

func collectRebalanceSymbols(ctx *Context, weights map[string]float64) []string {
	held := ctx.b.HeldSymbols()
	syms := slices.Clone(held)
	for sym := range weights {
		if !slices.Contains(syms, sym) {
			syms = append(syms, sym)
		}
	}
	sort.Strings(syms)
	return syms
}

type rebalancePlan struct {
	order    Order
	isBuy    bool
	reserved float64
	ok       bool
}

type rebalanceStep struct {
	ctx     *Context
	sym     string
	weight  float64
	eq      float64
	remCash float64
}

func buildRebalanceOrders(ctx *Context, syms []string, weights map[string]float64, eq float64) ([]Order, error) {
	var sells []Order
	var buys []Order
	remCash := ctx.Cash()
	for _, sym := range syms {
		plan, err := planSymbolRebalance(rebalanceStep{
			ctx:     ctx,
			sym:     sym,
			weight:  weights[sym],
			eq:      eq,
			remCash: remCash,
		})
		if err != nil {
			return nil, err
		}
		if !plan.ok {
			continue
		}
		if plan.isBuy {
			buys = append(buys, plan.order)
			remCash -= plan.reserved
			continue
		}
		sells = append(sells, plan.order)
	}
	return append(sells, buys...), nil
}

func planSymbolRebalance(st rebalanceStep) (rebalancePlan, error) {
	if st.ctx.HasPendingOrder(st.sym) {
		return rebalancePlan{}, nil
	}
	curQty := st.ctx.PositionQty(st.sym)
	mark, hasMark := st.ctx.Mark(st.sym)
	if !hasMark || mark <= 0 {
		if st.weight > 0 {
			return rebalancePlan{}, fmt.Errorf("%w: missing mark price for %s", ErrInvalidOrderInput, st.sym)
		}
		return rebalancePlan{}, nil
	}
	targetShares := (st.eq * st.weight) / mark
	if isKRXSymbol(st.ctx, st.sym) {
		targetShares = math.Floor(targetShares)
	}
	diff := targetShares - curQty
	if diff*float64(fixed.Scale) <= -1 {
		ord, ok, err := sellDownTo(st.ctx, st.sym, targetShares)
		return rebalancePlan{order: ord, ok: ok}, err
	}
	if diff*float64(fixed.Scale) >= 1 {
		return buildRebalanceBuy(st, diff, mark)
	}
	return rebalancePlan{}, nil
}

func isKRXSymbol(ctx *Context, sym string) bool {
	return instrument.IsKRXExchangeMarket(visibleMarket(ctx, sym))
}

func visibleMarket(ctx *Context, sym string) instrument.Market {
	if bar, ok := ctx.Bar(sym); ok {
		return bar.Market
	}
	if book, ok := ctx.OrderBook(sym); ok {
		return book.Market
	}
	if quote, ok := ctx.LatestQuoteL1(sym); ok {
		return quote.Market
	}
	tick, _ := ctx.LatestTradeTick(sym)
	return tick.Market
}

func buildRebalanceBuy(st rebalanceStep, diff, mark float64) (rebalancePlan, error) {
	unitCost := mark * rebalanceReserveFactor
	if unitCost <= 0 || st.remCash < unitCost/float64(fixed.Scale) {
		return rebalancePlan{}, nil
	}
	maxAffordable := st.remCash / unitCost
	qty := math.Min(diff, maxAffordable)
	if isKRXSymbol(st.ctx, st.sym) {
		qty = math.Floor(qty)
	}
	if qty*float64(fixed.Scale) < 1 {
		return rebalancePlan{}, nil
	}
	ord, err := MarketBuy(st.sym, qty)
	if err != nil {
		return rebalancePlan{}, err
	}
	return rebalancePlan{order: ord, isBuy: true, reserved: qty * unitCost, ok: true}, nil
}

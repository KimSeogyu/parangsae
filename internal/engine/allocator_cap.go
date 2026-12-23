package engine

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func referencePriceForOrder(ctx *CausalContext, ord execution.OrderRequest) fixed.Price {
	var best int64
	if m, ok := ctx.Mark(ord.Symbol); ok && m.Ticks() > best {
		best = m.Ticks()
	}
	if ord.ExpectedPrice.Ticks() > best {
		best = ord.ExpectedPrice.Ticks()
	}
	if ord.LimitPrice.Ticks() > best {
		best = ord.LimitPrice.Ticks()
	}
	if ord.StopPrice.Ticks() > best {
		best = ord.StopPrice.Ticks()
	}
	if best <= 0 {
		return fixed.Price{}
	}
	px, err := fixed.NewPrice(best)
	if err != nil {
		return fixed.Price{}
	}
	return px
}

func effectiveOrderMarket(ctx *CausalContext, ord execution.OrderRequest) instrument.Market {
	if ord.Market != 0 {
		return ord.Market
	}
	if bar, ok := ctx.LatestBar(ord.Symbol); ok {
		return bar.Market
	}
	return 0
}

func clampNotionalQty(refPx fixed.Price, capTicks, budgetTicks int64, isKRX bool) (fixed.Qty, int64, bool) {
	if isKRX {
		capTicks = (capTicks / fixed.Scale) * fixed.Scale
	}
	if capTicks <= 0 {
		return fixed.Qty{}, 0, false
	}
	q, err := fixed.NewQty(capTicks)
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	capped, err := fixed.CalcNotionalCeil(refPx, q)
	if err != nil || capped.Ticks() <= 0 {
		return fixed.Qty{}, 0, false
	}
	if capped.Ticks() <= budgetTicks {
		return q, capped.Ticks(), true
	}
	if isKRX || capTicks <= 1 {
		return fixed.Qty{}, 0, false
	}
	q, err = fixed.NewQty(capTicks - 1)
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	capped, err = fixed.CalcNotionalCeil(refPx, q)
	if err != nil || capped.Ticks() <= 0 || capped.Ticks() > budgetTicks {
		return fixed.Qty{}, 0, false
	}
	return q, capped.Ticks(), true
}

func capOpeningOrderQty(ctx *CausalContext, ord execution.OrderRequest, budgetTicks int64) (fixed.Qty, int64, bool) {
	if budgetTicks <= 0 || ord.Qty.Ticks() <= 0 {
		return fixed.Qty{}, 0, false
	}
	refPx := referencePriceForOrder(ctx, ord)
	if refPx.Ticks() <= 0 {
		return fixed.Qty{}, 0, false
	}
	est, err := fixed.CalcNotionalCeil(refPx, ord.Qty)
	if err != nil || est.Ticks() <= 0 {
		return fixed.Qty{}, 0, false
	}
	if est.Ticks() <= budgetTicks {
		return ord.Qty, est.Ticks(), true
	}
	capTicks, err := fixed.MulDivFloor(budgetTicks, fixed.Scale, refPx.Ticks())
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	isKRX := instrument.IsKRXExchangeMarket(effectiveOrderMarket(ctx, ord))
	return clampNotionalQty(refPx, capTicks, budgetTicks, isKRX)
}

type allocatorStep struct {
	alloc          *MultiStrategyAllocator
	ctx            *CausalContext
	eq             int64
	remLong        map[string]int64
	remShort       map[string]int64
	claimedOpenSym map[string]string
	out            []execution.OrderRequest
}

func (st *allocatorStep) getRemLong(sym string) int64 {
	if v, ok := st.remLong[sym]; ok {
		return v
	}
	v := st.ctx.PositionQty(sym).Ticks()
	st.remLong[sym] = v
	return v
}

func (st *allocatorStep) getRemShort(sym string) int64 {
	if v, ok := st.remShort[sym]; ok {
		return v
	}
	v := st.ctx.ShortPositionQty(sym).Ticks()
	st.remShort[sym] = v
	return v
}

func (a *MultiStrategyAllocator) updateDrawdown(eq int64) error {
	if eq > a.peakEquity {
		a.peakEquity = eq
	}
	if a.halted || a.maxDrawdownBps.Int64() <= 0 || a.peakEquity <= 0 || eq >= a.peakEquity {
		return nil
	}
	ddTicks, err := fixed.CheckedSub(a.peakEquity, eq)
	if err != nil {
		return err
	}
	ddBps, err := fixed.MulDivFloor(ddTicks, fixed.BpsDenom, a.peakEquity)
	if err != nil {
		return err
	}
	if ddBps >= a.maxDrawdownBps.Int64() {
		a.halted = true
	}
	return nil
}

func (a *MultiStrategyAllocator) OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error) {
	eqCash, err := ctx.Equity()
	if err != nil {
		return nil, err
	}
	eq := eqCash.Ticks()
	if err := a.updateDrawdown(eq); err != nil {
		return nil, err
	}
	st := &allocatorStep{
		alloc:          a,
		ctx:            ctx,
		eq:             eq,
		remLong:        make(map[string]int64),
		remShort:       make(map[string]int64),
		claimedOpenSym: make(map[string]string),
	}
	for _, sl := range a.sleeves {
		if err := st.processSleeve(sl); err != nil {
			return nil, err
		}
	}
	return st.out, nil
}

func (st *allocatorStep) processSleeve(sl allocatorSleeve) error {
	rawOrders, err := sl.strategy.OnDecision(st.ctx)
	if err != nil {
		return fmt.Errorf("sleeve %s: %w", sl.name, err)
	}
	if len(rawOrders) == 0 {
		return nil
	}
	ords := sortOrdersCanonical(rawOrders)
	var budgetTicks int64
	if st.eq > 0 {
		budgetTicks, err = fixed.MulDivFloor(st.eq, sl.weightBps.Int64(), fixed.BpsDenom)
		if err != nil {
			return err
		}
	}
	for _, ord := range ords {
		budgetTicks = st.processOrder(sl.name, ord, budgetTicks)
	}
	return nil
}

func (st *allocatorStep) processOrder(sleeveName string, ord execution.OrderRequest, budgetTicks int64) int64 {
	if ord.Qty.Ticks() <= 0 {
		return budgetTicks
	}
	if ord.ReduceOnly {
		st.processReduceOnlyOrder(sleeveName, ord)
		return budgetTicks
	}
	availClose := st.availableCloseQty(ord)
	closing := availClose > 0 && ord.Qty.Ticks() <= availClose
	if !closing {
		used, ok := st.tryClaimOpeningOrder(sleeveName, &ord, budgetTicks)
		if !ok {
			return budgetTicks
		}
		budgetTicks -= used
	}
	st.consumeRemaining(ord)
	ord.ClientOrderID = sleeveName + ":" + ord.ClientOrderID
	st.out = append(st.out, ord)
	return budgetTicks
}

func (st *allocatorStep) availableCloseQty(ord execution.OrderRequest) int64 {
	switch ord.Side {
	case ledger.SideSell:
		if ord.LocateID == "" {
			return st.getRemLong(ord.Symbol)
		}
	case ledger.SideBuy:
		return st.getRemShort(ord.Symbol)
	}
	return 0
}

func (st *allocatorStep) processReduceOnlyOrder(sleeveName string, ord execution.OrderRequest) {
	avail := st.availableCloseQty(ord)
	if avail <= 0 {
		return
	}
	if ord.Qty.Ticks() > avail {
		q, err := fixed.NewQty(avail)
		if err != nil || q.Ticks() <= 0 {
			return
		}
		ord.Qty = q
	}
	switch ord.Side {
	case ledger.SideSell:
		st.remLong[ord.Symbol] = avail - ord.Qty.Ticks()
	case ledger.SideBuy:
		st.remShort[ord.Symbol] = avail - ord.Qty.Ticks()
	default:
		return
	}
	ord.ClientOrderID = sleeveName + ":" + ord.ClientOrderID
	st.out = append(st.out, ord)
}

func (st *allocatorStep) tryClaimOpeningOrder(sleeveName string, ord *execution.OrderRequest, budgetTicks int64) (int64, bool) {
	if st.alloc.halted {
		return 0, false
	}
	if prev, taken := st.claimedOpenSym[ord.Symbol]; taken && prev != sleeveName {
		return 0, false
	}
	cappedQty, usedTicks, ok := capOpeningOrderQty(st.ctx, *ord, budgetTicks)
	if !ok {
		return 0, false
	}
	ord.Qty = cappedQty
	st.claimedOpenSym[ord.Symbol] = sleeveName
	return usedTicks, true
}

func (st *allocatorStep) consumeRemaining(ord execution.OrderRequest) {
	switch ord.Side {
	case ledger.SideSell:
		avail := st.getRemLong(ord.Symbol)
		st.remLong[ord.Symbol] = max(int64(0), avail-ord.Qty.Ticks())
	case ledger.SideBuy:
		avail := st.getRemShort(ord.Symbol)
		st.remShort[ord.Symbol] = max(int64(0), avail-ord.Qty.Ticks())
	}
}

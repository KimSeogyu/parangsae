package main

import (
	"fmt"
	"sort"

	"parangsae/internal/engine"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
)

type rebalanceOrderCtx struct {
	ctx          *engine.CausalContext
	cfg          rebalanceConfig
	sym          string
	mkt          instrument.Market
	bar          pit.MarketBar
	remCashTicks int64
}

func collectRebalanceSymbols(ctx *engine.CausalContext, targetsBps map[string]int64) []string {
	symSet := make(map[string]bool)
	for _, sym := range ctx.HeldSymbols() {
		symSet[sym] = true
	}
	for sym := range targetsBps {
		symSet[sym] = true
	}
	syms := make([]string, 0, len(symSet))
	for sym := range symSet {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	return syms
}

func makeRebalanceSell(rc rebalanceOrderCtx, qty fixed.Qty) execution.OrderRequest {
	return execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("reb-sell:%s:%d", rc.sym, rc.ctx.DecisionTime().Micros()),
		Symbol:        rc.sym,
		Market:        rc.mkt,
		Side:          ledger.SideSell,
		Type:          execution.OrderMarket,
		TIF:           rc.cfg.tif,
		Qty:           qty,
		Date:          rc.ctx.Date(),
		ReduceOnly:    true,
	}
}

func tryRebalanceBuy(rc rebalanceOrderCtx, wantShares int64) (execution.OrderRequest, int64, bool) {
	unitCostTicks, err := fixed.MulDivCeil(rc.bar.RawClose.Ticks(), fixed.BpsDenom+rebalanceReserveBps, fixed.BpsDenom)
	if err != nil || unitCostTicks <= 0 {
		return execution.OrderRequest{}, 0, false
	}
	maxAffordable := rc.remCashTicks / unitCostTicks
	wantShares = min(wantShares, maxAffordable)
	if wantShares <= 0 {
		return execution.OrderRequest{}, 0, false
	}
	buyQty, err := fixed.QtyFromInt(wantShares)
	if err != nil || buyQty.IsZero() {
		return execution.OrderRequest{}, 0, false
	}
	reserved, err := fixed.CheckedMul(wantShares, unitCostTicks)
	if err != nil || reserved <= 0 || reserved > rc.remCashTicks {
		return execution.OrderRequest{}, 0, false
	}
	return execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("reb-buy:%s:%d", rc.sym, rc.ctx.DecisionTime().Micros()),
		Symbol:        rc.sym,
		Market:        rc.mkt,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           rc.cfg.tif,
		Qty:           buyQty,
		ExpectedPrice: rc.bar.RawClose,
		Date:          rc.ctx.Date(),
	}, reserved, true
}

type rebalanceBatch struct {
	sells        []execution.OrderRequest
	buys         []execution.OrderRequest
	remCashTicks int64
}

func (b *rebalanceBatch) add(sell, buy *execution.OrderRequest, reservedTicks int64) {
	if sell != nil {
		b.sells = append(b.sells, *sell)
	}
	if buy != nil {
		b.buys = append(b.buys, *buy)
		b.remCashTicks -= reservedTicks
	}
}

func (b *rebalanceBatch) orders() []execution.OrderRequest {
	return append(b.sells, b.buys...)
}

func rebalanceTargetOrders(ctx *engine.CausalContext, cfg rebalanceConfig) ([]execution.OrderRequest, error) {
	equityTicks, err := estimateEquityTicks(ctx)
	if err != nil {
		return nil, err
	}
	if equityTicks <= 0 {
		return nil, nil
	}
	batch := rebalanceBatch{remCashTicks: ctx.Cash().Ticks()}
	for _, sym := range collectRebalanceSymbols(ctx, cfg.targetsBps) {
		batch.add(evalRebalanceSymbol(rebalanceOrderCtx{ctx: ctx, cfg: cfg, sym: sym, remCashTicks: batch.remCashTicks}, equityTicks))
	}
	return batch.orders(), nil
}

func evalRebalanceSymbol(rc rebalanceOrderCtx, equityTicks int64) (*execution.OrderRequest, *execution.OrderRequest, int64) {
	if rc.ctx.HasPendingOrder(rc.sym) {
		return nil, nil, 0
	}
	bar, ok := rc.ctx.LatestBar(rc.sym)
	if !ok || !bar.VerifiedRaw || bar.IsHalted || bar.IsDelisted || bar.RawClose.Ticks() <= 0 {
		return nil, nil, 0
	}
	rc.bar, rc.mkt = bar, rc.cfg.markets[rc.sym]
	if rc.mkt == 0 {
		rc.mkt = resolveBarMarket(bar)
	}
	curQty := rc.ctx.PositionQty(rc.sym)
	curShares := curQty.WholeInt()
	targetBps := rc.cfg.targetsBps[rc.sym]
	if targetBps <= 0 {
		if curShares <= 0 {
			return nil, nil, 0
		}
		ord := makeRebalanceSell(rc, curQty)
		return &ord, nil, 0
	}
	targetShares, skip := computeRebalanceTargetShares(rebalanceCalc{equityTicks: equityTicks, targetBps: targetBps, rawClose: bar.RawClose, curQty: curQty, driftBps: rc.cfg.driftBps})
	if skip {
		return nil, nil, 0
	}
	return buildRebalanceDelta(rc, targetShares, curShares)
}

func buildRebalanceDelta(rc rebalanceOrderCtx, targetShares, curShares int64) (*execution.OrderRequest, *execution.OrderRequest, int64) {
	if targetShares < curShares {
		sellQty, err := fixed.QtyFromInt(curShares - targetShares)
		if err != nil || sellQty.IsZero() {
			return nil, nil, 0
		}
		ord := makeRebalanceSell(rc, sellQty)
		return &ord, nil, 0
	}
	if targetShares > curShares {
		if ord, reserved, ok := tryRebalanceBuy(rc, targetShares-curShares); ok {
			return nil, &ord, reserved
		}
	}
	return nil, nil, 0
}

type rebalanceCalc struct {
	equityTicks int64
	targetBps   int64
	rawClose    fixed.Price
	curQty      fixed.Qty
	driftBps    int64
}

func computeRebalanceTargetShares(c rebalanceCalc) (int64, bool) {
	targetValTicks, err := fixed.MulDivFloor(c.equityTicks, c.targetBps, fixed.BpsDenom)
	if err != nil || targetValTicks <= 0 {
		return 0, true
	}
	curValTicks, err := fixed.CalcNotional(c.rawClose, c.curQty)
	if err != nil {
		return 0, true
	}
	curBps, err := fixed.MulDivFloor(curValTicks.Ticks(), fixed.BpsDenom, c.equityTicks)
	if err != nil {
		return 0, true
	}
	diffBps := c.targetBps - curBps
	if diffBps < 0 {
		diffBps = -diffBps
	}
	if c.curQty.WholeInt() > 0 && diffBps < c.driftBps {
		return 0, true
	}
	return targetValTicks / c.rawClose.Ticks(), false
}

package main

import (
	"slices"
	"sort"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
)

type rebalanceScratch struct {
	symbols    []string
	eligible   []string
	weightsBps map[string]int64
	orders     []execution.OrderRequest
}

func (s *rebalanceScratch) inverseVolWeightsBps(vols map[string]int64, eligible []string) map[string]int64 {
	s.eligible = eligible
	clear(s.weightsBps)
	addInverseVolWeightsBps(s.weightsBps, vols, eligible)
	return s.weightsBps
}

type rebalanceOrderCtx struct {
	ctx          *engine.CausalContext
	cfg          rebalanceConfig
	sym          string
	mkt          instrument.Market
	bar          pit.MarketBar
	remCashTicks int64
}

func (s *rebalanceScratch) collectSymbols(ctx *engine.CausalContext, targetsBps map[string]int64) []string {
	held := ctx.AppendHeldSymbols(s.symbols[:0])
	syms := held
	for sym := range targetsBps {
		if !slices.Contains(held, sym) {
			syms = append(syms, sym)
		}
	}
	sort.Strings(syms)
	s.symbols = syms
	return syms
}

func rebalanceOrderID(prefix string, rc rebalanceOrderCtx) string {
	return prefix + rc.sym + ":" + strconv.FormatInt(int64(rc.ctx.DecisionTime().Micros()), 10)
}

func makeRebalanceSell(rc rebalanceOrderCtx, qty fixed.Qty) execution.OrderRequest {
	return execution.OrderRequest{
		ClientOrderID: rebalanceOrderID("reb-sell:", rc),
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

type rebalanceLeg struct {
	order         execution.OrderRequest
	reservedTicks int64
}

func tryRebalanceBuy(rc rebalanceOrderCtx, wantShares int64) (rebalanceLeg, bool) {
	unitCostTicks, err := fixed.MulDivCeil(rc.bar.RawClose.Ticks(), fixed.BpsDenom+rebalanceReserveBps, fixed.BpsDenom)
	if err != nil || unitCostTicks <= 0 {
		return rebalanceLeg{}, false
	}
	maxAffordable := rc.remCashTicks / unitCostTicks
	wantShares = min(wantShares, maxAffordable)
	if wantShares <= 0 {
		return rebalanceLeg{}, false
	}
	buyQty, err := fixed.QtyFromInt(wantShares)
	if err != nil || buyQty.IsZero() {
		return rebalanceLeg{}, false
	}
	reserved, err := fixed.CheckedMul(wantShares, unitCostTicks)
	if err != nil || reserved <= 0 || reserved > rc.remCashTicks {
		return rebalanceLeg{}, false
	}
	return rebalanceLeg{reservedTicks: reserved, order: execution.OrderRequest{
		ClientOrderID: rebalanceOrderID("reb-buy:", rc),
		Symbol:        rc.sym,
		Market:        rc.mkt,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           rc.cfg.tif,
		Qty:           buyQty,
		ExpectedPrice: rc.bar.RawClose,
		Date:          rc.ctx.Date(),
	}}, true
}

type rebalanceBatch struct {
	orders       []execution.OrderRequest
	sells        int
	remCashTicks int64
}

func (b *rebalanceBatch) add(leg rebalanceLeg, ok bool) {
	switch {
	case !ok:
		return
	case leg.order.Side == ledger.SideSell:
		b.orders = slices.Insert(b.orders, b.sells, leg.order)
		b.sells++
	default:
		b.orders = append(b.orders, leg.order)
		b.remCashTicks -= leg.reservedTicks
	}
}

func rebalanceTargetOrders(ctx *engine.CausalContext, cfg rebalanceConfig) ([]execution.OrderRequest, error) {
	equityTicks, err := estimateEquityTicks(ctx)
	if err != nil {
		return nil, err
	}
	if equityTicks <= 0 {
		return nil, nil
	}
	batch := rebalanceBatch{orders: cfg.scratch.orders[:0], remCashTicks: ctx.Cash().Ticks()}
	for _, sym := range cfg.scratch.collectSymbols(ctx, cfg.targetsBps) {
		batch.add(evalRebalanceSymbol(rebalanceOrderCtx{ctx: ctx, cfg: cfg, sym: sym, remCashTicks: batch.remCashTicks}, equityTicks))
	}
	cfg.scratch.orders = batch.orders
	return batch.orders, nil
}

func evalRebalanceSymbol(rc rebalanceOrderCtx, equityTicks int64) (rebalanceLeg, bool) {
	if rc.ctx.HasPendingOrder(rc.sym) {
		return rebalanceLeg{}, false
	}
	bar, ok := rc.ctx.LatestBar(rc.sym)
	if !ok || !bar.VerifiedRaw || bar.IsHalted || bar.IsDelisted || bar.RawClose.Ticks() <= 0 {
		return rebalanceLeg{}, false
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
			return rebalanceLeg{}, false
		}
		return rebalanceLeg{order: makeRebalanceSell(rc, curQty)}, true
	}
	targetShares, skip := computeRebalanceTargetShares(rebalanceCalc{equityTicks: equityTicks, targetBps: targetBps, rawClose: bar.RawClose, curQty: curQty, driftBps: rc.cfg.driftBps})
	if skip {
		return rebalanceLeg{}, false
	}
	return buildRebalanceDelta(rc, targetShares, curShares)
}

func buildRebalanceDelta(rc rebalanceOrderCtx, targetShares, curShares int64) (rebalanceLeg, bool) {
	if targetShares < curShares {
		sellQty, err := fixed.QtyFromInt(curShares - targetShares)
		if err != nil || sellQty.IsZero() {
			return rebalanceLeg{}, false
		}
		return rebalanceLeg{order: makeRebalanceSell(rc, sellQty)}, true
	}
	if targetShares > curShares {
		return tryRebalanceBuy(rc, targetShares-curShares)
	}
	return rebalanceLeg{}, false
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

package main

import (
	"fmt"
	"slices"
	"sort"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type rebalanceConfig struct {
	targetsBps map[string]int64
	ids        map[string]spec.InstrumentID
	driftBps   int64
	tif        spec.TimeInForce
	scratch    *rebalanceScratch
	feed       *stratFeedState
}

type rebalanceScratch struct {
	symbols    []string
	eligible   []string
	weightsBps map[string]int64
	intents    []runtime.Intent
}

func (s *rebalanceScratch) inverseVolWeightsBps(vols map[string]int64, eligible []string) map[string]int64 {
	s.eligible = eligible
	clear(s.weightsBps)
	addInverseVolWeightsBps(s.weightsBps, vols, eligible)
	return s.weightsBps
}

type rebalanceOrderCtx struct {
	view    runtime.PortfolioView
	availUs int64
	cfg     rebalanceConfig
	sym     string
	id      spec.InstrumentID
	realm   spec.Realm
	bar     stratBar
	remCash fixed.Int128
}

func (s *rebalanceScratch) collectSymbols(view runtime.PortfolioView, targetsBps map[string]int64) []string {
	syms := s.symbols[:0]
	for _, r := range view.Realms() {
		for _, id := range view.HeldInstruments(r) {
			if !slices.Contains(syms, id.NativeSymbol) {
				syms = append(syms, id.NativeSymbol)
			}
		}
	}
	for sym := range targetsBps {
		if !slices.Contains(syms, sym) {
			syms = append(syms, sym)
		}
	}
	sort.Strings(syms)
	s.symbols = syms
	return syms
}

func rebalanceIntentID(prefix string, rc rebalanceOrderCtx) string {
	return prefix + rc.sym + ":" + strconv.FormatInt(rc.availUs, 10)
}

func makeRebalanceSell(rc rebalanceOrderCtx, qty fixed.Int128) runtime.Intent {
	return buildIntent(intentBuildReq{
		id: rc.id, realm: rc.realm, side: spec.SideSell,
		orderType: spec.OrderMarket, tif: rc.cfg.tif, qty: qty,
		reduce: true, intentID: rebalanceIntentID("reb-sell:", rc),
	})
}

type rebalanceLeg struct {
	intent   runtime.Intent
	reserved fixed.Int128
}

func tryRebalanceBuy(rc rebalanceOrderCtx, wantShares int64) (rebalanceLeg, bool) {
	if rc.remCash.Sign() <= 0 || rc.bar.Close.Sign() <= 0 {
		return rebalanceLeg{}, false
	}
	resNum := fixed.Int128FromRaw(fixed.BpsDenom + rebalanceReserveBps)
	resDen := fixed.Int128FromRaw(fixed.BpsDenom)
	unitCost, err := rc.bar.Close.MulDivCeil(resNum, resDen)
	if err != nil || unitCost.Sign() <= 0 {
		return rebalanceLeg{}, false
	}
	maxAffRaw, err := rc.remCash.MulDivFloor(fixed.Int128FromRaw(1), unitCost)
	if err != nil {
		return rebalanceLeg{}, false
	}
	maxShares, err := maxAffRaw.RawToInt64()
	if err != nil {
		return rebalanceLeg{}, false
	}
	wantShares = min(wantShares, maxShares)
	if wantShares <= 0 {
		return rebalanceLeg{}, false
	}
	buyQty, err := fixed.Int128FromInt(wantShares)
	if err != nil || buyQty.IsZero() {
		return rebalanceLeg{}, false
	}
	reserved, err := buyQty.MulDivCeil(unitCost, fixed.ScaleInt128)
	if err != nil || reserved.Sign() <= 0 || reserved.Cmp(rc.remCash) > 0 {
		return rebalanceLeg{}, false
	}
	return rebalanceLeg{
		reserved: reserved,
		intent: buildIntent(intentBuildReq{
			id: rc.id, realm: rc.realm, side: spec.SideBuy,
			orderType: spec.OrderMarket, tif: rc.cfg.tif, qty: buyQty,
			intentID: rebalanceIntentID("reb-buy:", rc),
		}),
	}, true
}

type rebalanceBatch struct {
	intents []runtime.Intent
	sells   int
	remCash fixed.Int128
}

func (b *rebalanceBatch) add(leg rebalanceLeg, ok bool) {
	switch {
	case !ok:
		return
	case leg.intent.Side == spec.SideSell:
		b.intents = slices.Insert(b.intents, b.sells, leg.intent)
		b.sells++
	default:
		b.intents = append(b.intents, leg.intent)
		b.remCash, _ = b.remCash.Sub(leg.reserved)
	}
}

func totalKRWEquityAndCash(view runtime.PortfolioView) (fixed.Int128, fixed.Int128, error) {
	realm := view.DefaultRealm()
	eq, err := view.Equity(realm, spec.AssetKRW)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, fmt.Errorf("rebalance equity: %w", err)
	}
	return eq, view.Cash(realm, spec.AssetKRW), nil
}

func rebalanceTargetOrders(availUs int64, view runtime.PortfolioView, cfg rebalanceConfig) ([]runtime.Intent, error) {
	equity, cash, err := totalKRWEquityAndCash(view)
	if err != nil {
		return nil, err
	}
	if equity.Sign() <= 0 {
		return nil, nil
	}
	batch := rebalanceBatch{intents: cfg.scratch.intents[:0], remCash: cash}
	for _, sym := range cfg.scratch.collectSymbols(view, cfg.targetsBps) {
		rc := rebalanceOrderCtx{
			view: view, availUs: availUs, cfg: cfg, sym: sym, remCash: batch.remCash,
		}
		batch.add(evalRebalanceSymbol(rc, equity))
	}
	cfg.scratch.intents = batch.intents
	return batch.intents, nil
}

func resolveRebalanceTarget(rc *rebalanceOrderCtx) bool {
	id, ok := rc.cfg.ids[rc.sym]
	if !ok {
		id, ok = rc.cfg.feed.idForSymbol(rc.sym, rc.view)
	}
	if !ok || id.IsZero() {
		return false
	}
	rc.id = id
	rc.realm = realmForInstrument(rc.view, id)
	if len(rc.view.WorkingOrders(rc.realm, id)) > 0 {
		return false
	}
	bar, hasBar := rc.cfg.feed.LatestBars[id]
	if !hasBar || !isVerifiedTradedBar(bar) {
		return false
	}
	rc.bar = bar
	return true
}

func evalRebalanceSymbol(rc rebalanceOrderCtx, equity fixed.Int128) (rebalanceLeg, bool) {
	if !resolveRebalanceTarget(&rc) {
		return rebalanceLeg{}, false
	}
	curQty := longPositionQty(rc.view, rc.id)
	curShares, err := curQty.WholeInt64()
	if err != nil {
		return rebalanceLeg{}, false
	}
	targetBps := rc.cfg.targetsBps[rc.sym]
	if targetBps <= 0 {
		if curShares <= 0 {
			return rebalanceLeg{}, false
		}
		return rebalanceLeg{intent: makeRebalanceSell(rc, curQty)}, true
	}
	targetShares, skip := computeRebalanceTargetShares(rebalanceCalc{
		equity: equity, targetBps: targetBps, rawClose: rc.bar.Close, curQty: curQty, driftBps: rc.cfg.driftBps,
	})
	if skip {
		return rebalanceLeg{}, false
	}
	return buildRebalanceDelta(rc, targetShares, curShares)
}

func buildRebalanceDelta(rc rebalanceOrderCtx, targetShares, curShares int64) (rebalanceLeg, bool) {
	if targetShares < curShares {
		sellQty, err := fixed.Int128FromInt(curShares - targetShares)
		if err != nil || sellQty.IsZero() {
			return rebalanceLeg{}, false
		}
		return rebalanceLeg{intent: makeRebalanceSell(rc, sellQty)}, true
	}
	if targetShares > curShares {
		return tryRebalanceBuy(rc, targetShares-curShares)
	}
	return rebalanceLeg{}, false
}

type rebalanceCalc struct {
	equity    fixed.Int128
	targetBps int64
	rawClose  fixed.Int128
	curQty    fixed.Int128
	driftBps  int64
}

func computeRebalanceTargetShares(c rebalanceCalc) (int64, bool) {
	targetVal, err := c.equity.MulDivFloor(fixed.Int128FromRaw(c.targetBps), fixed.Int128FromRaw(fixed.BpsDenom))
	if err != nil || targetVal.Sign() <= 0 {
		return 0, true
	}
	curVal, err := c.curQty.MulDivFloor(c.rawClose, fixed.ScaleInt128)
	if err != nil {
		return 0, true
	}
	curBps128, err := curVal.MulDivFloor(fixed.Int128FromRaw(fixed.BpsDenom), c.equity)
	if err != nil {
		return 0, true
	}
	curBps, err := curBps128.RawToInt64()
	if err != nil {
		return 0, true
	}
	diffBps := c.targetBps - curBps
	if diffBps < 0 {
		diffBps = -diffBps
	}
	curShares, err := c.curQty.WholeInt64()
	if err == nil && curShares > 0 && diffBps < c.driftBps {
		return 0, true
	}
	sharesRaw, err := targetVal.MulDivFloor(fixed.Int128FromRaw(1), c.rawClose)
	if err != nil {
		return 0, true
	}
	shares, err := sharesRaw.RawToInt64()
	return shares, err != nil
}

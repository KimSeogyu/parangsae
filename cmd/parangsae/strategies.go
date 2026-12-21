package main

import (
	"fmt"
	"math"
	"math/big"
	"sort"

	"parangsae/internal/engine"
	"parangsae/internal/event/buyback"
	"parangsae/internal/event/governance"
	"parangsae/internal/event/mezzanine"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

const (
	maxAbsReturnBps        int64 = 1_000_000
	rebalanceReserveBps    int64 = 150
	defaultRebalanceDriftB int64 = 500
)

func resolveStrategyFactory(name string) (func() engine.Strategy, error) {
	switch name {
	case "tender":
		return func() engine.Strategy { return &tenderExchangeStrat{minDiscountBps: 100} }, nil
	case "rights":
		return func() engine.Strategy { return &rightsExchangeStrat{} }, nil
	case "etf_cta":
		return func() engine.Strategy { return &etfCTAStrat{shortWin: 5, longWin: 20, volWin: 20, trailBps: 800} }, nil
	case "etf_risk_parity":
		return func() engine.Strategy { return &etfRiskParityStrat{volWin: 20, driftBps: defaultRebalanceDriftB} }, nil
	case "regime_switch":
		return func() engine.Strategy {
			return &regimeSwitchStrat{trendWin: 20, volWin: 20, driftBps: defaultRebalanceDriftB}
		}, nil
	case "residual_mom":
		return func() engine.Strategy { return &residualMomStrat{lookback: 20, skip: 2, topK: 3} }, nil
	case "buyback_cliff":
		return func() engine.Strategy { return &buybackCliffStrat{holdDays: 20} }, nil
	case "dividend_carry":
		return func() engine.Strategy { return &dividendCarryStrat{minYieldBps: 400, entryLeadDays: 10} }, nil
	case "cb_refix":
		return func() engine.Strategy { return &cbRefixStrat{holdDays: 20} }, nil
	case "flow_smart_money":
		return func() engine.Strategy { return &flowSmartMoneyStrat{streakDays: 3, exitSellDays: 2, holdDays: 10} }, nil
	case "nxt_post_disclosure":
		return func() engine.Strategy { return &nxtPostDisclosureStrat{maxGapBps: 600, holdDays: 5} }, nil
	case "long_short_pair":
		return func() engine.Strategy {
			return &longShortPairStrat{lookback: 20, holdDays: 5, locateID: "NSDS-PAIR"}
		}, nil
	default:
		return nil, fmt.Errorf("unknown strategy %q", name)
	}
}

func isqrtBig(n *big.Int) int64 {
	if n == nil || n.Sign() <= 0 {
		return 0
	}
	var r big.Int
	r.Sqrt(n)
	if !r.IsInt64() {
		return math.MaxInt64
	}
	return r.Int64()
}

func clampedReturnBps(cur, prev fixed.Price) (int64, bool) {
	if cur.Ticks() <= 0 || prev.Ticks() <= 0 {
		return 0, false
	}
	diff, err := fixed.CheckedSub(cur.Ticks(), prev.Ticks())
	if err != nil {
		if cur.Ticks() > prev.Ticks() {
			return maxAbsReturnBps, true
		}
		return -maxAbsReturnBps, true
	}
	bps, err := fixed.MulDivTrunc(diff, fixed.BpsDenom, prev.Ticks())
	if err != nil {
		if diff > 0 {
			return maxAbsReturnBps, true
		}
		return -maxAbsReturnBps, true
	}
	if bps > maxAbsReturnBps {
		bps = maxAbsReturnBps
	} else if bps < -maxAbsReturnBps {
		bps = -maxAbsReturnBps
	}
	return bps, true
}

func rescaleMetricToExp(val int64, fromExp, targetExp int8) (int64, bool) {
	if fromExp == targetExp {
		return val, true
	}
	if fromExp > targetExp {
		diff := int(fromExp - targetExp)
		cur := val
		for i := 0; i < diff; i++ {
			next, err := fixed.CheckedMul(cur, 10)
			if err != nil {
				return 0, false
			}
			cur = next
		}
		return cur, true
	}
	diff := int(targetExp - fromExp)
	cur := val
	for i := 0; i < diff; i++ {
		cur /= 10
	}
	return cur, true
}

func latestSeriesScaled(ctx *engine.CausalContext, series, symbol string, wantUnit pit.MetricUnit, targetExp int8) (int64, bool) {
	rec, ok := ctx.LatestSeries(series, symbol)
	if !ok || rec.Unit != wantUnit {
		return 0, false
	}
	return rescaleMetricToExp(rec.Value, rec.ScaleExp, targetExp)
}

type barHistory struct {
	closes  map[string][]fixed.Price
	lastDt  map[string]timeline.Date
	markets map[string]instrument.Market
	maxKeep int
}

func newBarHistory(maxKeep int) *barHistory {
	if maxKeep < 2 {
		maxKeep = 2
	}
	return &barHistory{
		closes:  make(map[string][]fixed.Price),
		lastDt:  make(map[string]timeline.Date),
		markets: make(map[string]instrument.Market),
		maxKeep: maxKeep,
	}
}

func (h *barHistory) ingest(ctx *engine.CausalContext, etfOnly bool) {
	today := ctx.Date()
	for _, cf := range ctx.StepFacts() {
		f := cf.Value()
		if f.Kind != timeline.FactBar {
			continue
		}
		bar, ok := f.Payload.(pit.MarketBar)
		if !ok || bar.Date != today || !bar.VerifiedRaw || bar.IsHalted || bar.IsDelisted || bar.Volume.IsZero() || bar.RawClose.Ticks() <= 0 {
			continue
		}
		mkt := resolveBarMarket(bar)
		if etfOnly && mkt != instrument.MarketKRXETF {
			continue
		}
		if prevDt, seen := h.lastDt[bar.Symbol]; seen && !bar.Date.After(prevDt) {
			continue
		}
		h.lastDt[bar.Symbol] = bar.Date
		h.markets[bar.Symbol] = mkt
		seq := append(h.closes[bar.Symbol], bar.RawClose)
		if len(seq) > h.maxKeep {
			seq = append([]fixed.Price(nil), seq[len(seq)-h.maxKeep:]...)
		}
		h.closes[bar.Symbol] = seq
	}
}

func (h *barHistory) symbols() []string {
	if len(h.closes) == 0 {
		return nil
	}
	out := make([]string, 0, len(h.closes))
	for sym := range h.closes {
		out = append(out, sym)
	}
	sort.Strings(out)
	return out
}

func (h *barHistory) windowReturnBps(sym string, lookback, skip int) (int64, bool) {
	seq := h.closes[sym]
	need := lookback + skip + 1
	if len(seq) < need {
		return 0, false
	}
	endIdx := len(seq) - 1 - skip
	startIdx := endIdx - lookback
	if startIdx < 0 || endIdx <= startIdx {
		return 0, false
	}
	return clampedReturnBps(seq[endIdx], seq[startIdx])
}

func (h *barHistory) realizedVolBps(sym string, window int) (int64, bool) {
	seq := h.closes[sym]
	if window < 2 || len(seq) < window+1 {
		return 0, false
	}
	start := len(seq) - window - 1
	sumSq := new(big.Int)
	var sq big.Int
	var rb big.Int
	count := int64(0)
	for i := start + 1; i < len(seq); i++ {
		ret, ok := clampedReturnBps(seq[i], seq[i-1])
		if !ok {
			continue
		}
		rb.SetInt64(ret)
		sq.Mul(&rb, &rb)
		sumSq.Add(sumSq, &sq)
		count++
	}
	if count == 0 {
		return 0, false
	}
	var mean big.Int
	mean.Quo(sumSq, big.NewInt(count))
	return isqrtBig(&mean), true
}

func inverseVolWeightsBps(vols map[string]int64, syms []string) map[string]int64 {
	type invEntry struct {
		sym string
		w   *big.Int
	}
	var items []invEntry
	total := new(big.Int)
	lcmScale := big.NewInt(1_000_000_000)
	for _, sym := range syms {
		v := vols[sym]
		if v <= 0 {
			continue
		}
		inv := new(big.Int).Quo(lcmScale, big.NewInt(v))
		if inv.Sign() <= 0 {
			continue
		}
		items = append(items, invEntry{sym: sym, w: inv})
		total.Add(total, inv)
	}
	out := make(map[string]int64, len(items))
	if total.Sign() <= 0 {
		return out
	}
	bpsBig := big.NewInt(fixed.BpsDenom)
	var num big.Int
	var q big.Int
	var allocated int64
	for _, it := range items {
		num.Mul(it.w, bpsBig)
		q.Quo(&num, total)
		w := q.Int64()
		if w > 0 && allocated+w <= fixed.BpsDenom {
			out[it.sym] = w
			allocated += w
		}
	}
	return out
}

func estimateEquityTicks(ctx *engine.CausalContext) int64 {
	if eq, err := ctx.Equity(); err == nil {
		return eq.Ticks()
	}
	return ctx.Cash().Ticks()
}

func rebalanceTargetOrders(ctx *engine.CausalContext, targetsBps map[string]int64, markets map[string]instrument.Market, driftBps int64, tif execution.TimeInForce) []execution.OrderRequest {
	equityTicks := estimateEquityTicks(ctx)
	if equityTicks <= 0 {
		return nil
	}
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

	var sells []execution.OrderRequest
	var buys []execution.OrderRequest
	remCashTicks := ctx.Cash().Ticks()
	today := ctx.Date()
	decUs := ctx.DecisionTime().Micros()

	for _, sym := range syms {
		if ctx.HasPendingOrder(sym) {
			continue
		}
		bar, ok := ctx.LatestBar(sym)
		if !ok || !bar.VerifiedRaw || bar.IsHalted || bar.IsDelisted || bar.RawClose.Ticks() <= 0 {
			continue
		}
		mkt := markets[sym]
		if mkt == 0 {
			mkt = resolveBarMarket(bar)
		}
		curQty := ctx.PositionQty(sym)
		curShares := curQty.WholeInt()
		targetBps := targetsBps[sym]
		if targetBps <= 0 {
			if curShares > 0 {
				sells = append(sells, execution.OrderRequest{
					ClientOrderID: fmt.Sprintf("reb-sell:%s:%d", sym, decUs),
					Symbol:        sym,
					Market:        mkt,
					Side:          ledger.SideSell,
					Type:          execution.OrderMarket,
					TIF:           tif,
					Qty:           curQty,
					Date:          today,
					ReduceOnly:    true,
				})
			}
			continue
		}
		targetValTicks, err := fixed.MulDivFloor(equityTicks, targetBps, fixed.BpsDenom)
		if err != nil || targetValTicks <= 0 {
			continue
		}
		targetShares := targetValTicks / bar.RawClose.Ticks()
		curValTicks, err := fixed.CalcNotional(bar.RawClose, curQty)
		if err != nil {
			continue
		}
		curBps, err := fixed.MulDivFloor(curValTicks.Ticks(), fixed.BpsDenom, equityTicks)
		if err != nil {
			continue
		}
		diffBps := targetBps - curBps
		if diffBps < 0 {
			diffBps = -diffBps
		}
		if curShares > 0 && diffBps < driftBps {
			continue
		}
		if targetShares < curShares {
			sellQty, err := fixed.QtyFromInt(curShares - targetShares)
			if err != nil || sellQty.IsZero() {
				continue
			}
			sells = append(sells, execution.OrderRequest{
				ClientOrderID: fmt.Sprintf("reb-sell:%s:%d", sym, decUs),
				Symbol:        sym,
				Market:        mkt,
				Side:          ledger.SideSell,
				Type:          execution.OrderMarket,
				TIF:           tif,
				Qty:           sellQty,
				Date:          today,
				ReduceOnly:    true,
			})
		} else if targetShares > curShares {
			wantShares := targetShares - curShares
			unitCostTicks, err := fixed.MulDivCeil(bar.RawClose.Ticks(), fixed.BpsDenom+rebalanceReserveBps, fixed.BpsDenom)
			if err != nil || unitCostTicks <= 0 {
				continue
			}
			maxAffordable := remCashTicks / unitCostTicks
			if wantShares > maxAffordable {
				wantShares = maxAffordable
			}
			if wantShares <= 0 {
				continue
			}
			buyQty, err := fixed.QtyFromInt(wantShares)
			if err != nil || buyQty.IsZero() {
				continue
			}
			reserved, err := fixed.CheckedMul(wantShares, unitCostTicks)
			if err != nil || reserved <= 0 || reserved > remCashTicks {
				continue
			}
			remCashTicks -= reserved
			buys = append(buys, execution.OrderRequest{
				ClientOrderID: fmt.Sprintf("reb-buy:%s:%d", sym, decUs),
				Symbol:        sym,
				Market:        mkt,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				TIF:           tif,
				Qty:           buyQty,
				ExpectedPrice: bar.RawClose,
				Date:          today,
			})
		}
	}
	return append(sells, buys...)
}

type etfCTAStrat struct {
	shortWin    int
	longWin     int
	volWin      int
	trailBps    int64
	hist        *barHistory
	peaks       map[string]fixed.Price
	stoppedPeak map[string]fixed.Price
}

func (s *etfCTAStrat) Name() string { return "kr_etf_cta_v1" }

func (s *etfCTAStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(max(s.longWin, s.volWin) + 2)
		s.peaks = make(map[string]fixed.Price)
		s.stoppedPeak = make(map[string]fixed.Price)
	}
	s.hist.ingest(ctx, true)
	syms := s.hist.symbols()
	active := make([]string, 0, len(syms))
	vols := make(map[string]int64, len(syms))
	for _, sym := range syms {
		held := !ctx.PositionQty(sym).IsZero()
		bar, ok := ctx.LatestBar(sym)
		if !ok || bar.RawClose.Ticks() <= 0 {
			continue
		}
		if held {
			if peak, seen := s.peaks[sym]; !seen || bar.RawClose.Ticks() > peak.Ticks() {
				s.peaks[sym] = bar.RawClose
			}
			if peak := s.peaks[sym]; peak.Ticks() > 0 {
				drawdownBps, ok := clampedReturnBps(bar.RawClose, peak)
				if ok && drawdownBps <= -s.trailBps {
					s.stoppedPeak[sym] = peak
					continue
				}
			}
		} else {
			delete(s.peaks, sym)
			if sp, stopped := s.stoppedPeak[sym]; stopped {
				if bar.RawClose.Ticks() < sp.Ticks() {
					continue
				}
				delete(s.stoppedPeak, sym)
			}
		}
		sr, okS := s.hist.windowReturnBps(sym, s.shortWin, 0)
		lr, okL := s.hist.windowReturnBps(sym, s.longWin, 0)
		vol, okV := s.hist.realizedVolBps(sym, s.volWin)
		if !okS || !okL || !okV || vol <= 0 {
			continue
		}
		if sr > 0 && lr > 0 {
			active = append(active, sym)
			vols[sym] = vol
		}
	}
	targets := inverseVolWeightsBps(vols, active)
	return rebalanceTargetOrders(ctx, targets, s.hist.markets, defaultRebalanceDriftB, execution.TIFMOC), nil
}

type etfRiskParityStrat struct {
	volWin   int
	driftBps int64
	hist     *barHistory
}

func (s *etfRiskParityStrat) Name() string { return "kr_etf_risk_parity_v1" }

func (s *etfRiskParityStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(s.volWin + 2)
	}
	s.hist.ingest(ctx, true)
	syms := s.hist.symbols()
	vols := make(map[string]int64, len(syms))
	var eligible []string
	for _, sym := range syms {
		vol, ok := s.hist.realizedVolBps(sym, s.volWin)
		if !ok || vol <= 0 {
			continue
		}
		vols[sym] = vol
		eligible = append(eligible, sym)
	}
	targets := inverseVolWeightsBps(vols, eligible)
	return rebalanceTargetOrders(ctx, targets, s.hist.markets, s.driftBps, execution.TIFMOC), nil
}

type regimeSwitchStrat struct {
	trendWin int
	volWin   int
	driftBps int64
	hist     *barHistory
}

func (s *regimeSwitchStrat) Name() string { return "kr_regime_switch_v1" }

func (s *regimeSwitchStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(max(s.trendWin, s.volWin) + 2)
	}
	s.hist.ingest(ctx, true)
	syms := s.hist.symbols()
	if len(syms) == 0 {
		return nil, nil
	}

	vkospi, hasV := latestSeriesScaled(ctx, "VKOSPI", "", pit.UnitIndex, -2)
	usdkrw, hasFX := latestSeriesScaled(ctx, "USDKRW", "", pit.UnitIndex, -2)
	y3, hasY3 := latestSeriesScaled(ctx, "KR_3Y_YIELD", "", pit.UnitBps, 0)

	stress := 0
	if hasV && vkospi >= 2500 {
		stress++
	}
	if hasFX && usdkrw >= 145000 {
		stress++
	}
	if hasY3 && y3 >= 400 {
		stress++
	}

	targets := make(map[string]int64)
	if stress >= 2 {
		lowSym := ""
		lowVol := int64(math.MaxInt64)
		for _, sym := range syms {
			vol, ok := s.hist.realizedVolBps(sym, s.volWin)
			if ok && vol > 0 && vol < lowVol {
				lowVol = vol
				lowSym = sym
			}
		}
		if lowSym != "" {
			targets[lowSym] = 9000
		}
	} else {
		var bull []string
		vols := make(map[string]int64)
		for _, sym := range syms {
			ret, okR := s.hist.windowReturnBps(sym, s.trendWin, 0)
			vol, okV := s.hist.realizedVolBps(sym, s.volWin)
			if okR && okV && vol > 0 && ret > 0 {
				bull = append(bull, sym)
				vols[sym] = vol
			}
		}
		weights := inverseVolWeightsBps(vols, bull)
		scale := int64(10000)
		if stress == 1 {
			scale = 5000
		}
		for _, sym := range bull {
			if w := (weights[sym] * scale) / fixed.BpsDenom; w > 0 {
				targets[sym] = w
			}
		}
	}
	return rebalanceTargetOrders(ctx, targets, s.hist.markets, s.driftBps, execution.TIFMOC), nil
}

type residualMomStrat struct {
	lookback int
	skip     int
	topK     int
	hist     *barHistory
}

func (s *residualMomStrat) Name() string { return "kr_residual_mom_v1" }

func (s *residualMomStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(s.lookback + s.skip + 2)
	}
	s.hist.ingest(ctx, false)
	syms := s.hist.symbols()
	type scored struct {
		sym   string
		score int64
	}
	raw := make([]scored, 0, len(syms))
	var sum int64
	for _, sym := range syms {
		ret, ok := s.hist.windowReturnBps(sym, s.lookback, s.skip)
		if !ok {
			continue
		}
		raw = append(raw, scored{sym: sym, score: ret})
		sum += ret
	}
	if len(raw) == 0 {
		return nil, nil
	}
	bench := sum / int64(len(raw))
	for i := range raw {
		raw[i].score -= bench
	}
	sort.Slice(raw, func(i, j int) bool {
		if raw[i].score != raw[j].score {
			return raw[i].score > raw[j].score
		}
		return raw[i].sym < raw[j].sym
	})
	k := s.topK
	if k > len(raw) {
		k = len(raw)
	}
	targets := make(map[string]int64, k)
	weight := fixed.BpsDenom / int64(k)
	for i := 0; i < k; i++ {
		if raw[i].score > 0 {
			targets[raw[i].sym] = weight
		}
	}
	return rebalanceTargetOrders(ctx, targets, s.hist.markets, defaultRebalanceDriftB, execution.TIFDay), nil
}

func updateDisclosureParents(ctx *engine.CausalContext, parents map[string]string) {
	for _, cf := range ctx.StepFacts() {
		f := cf.Value()
		if f.Kind != timeline.FactDisclosure {
			continue
		}
		if dr, ok := f.Payload.(pit.DisclosureRecord); ok && dr.RceptNo != "" && dr.Supersedes != "" {
			parents[dr.RceptNo] = dr.Supersedes
		}
	}
	for _, dr := range ctx.ActiveDisclosures() {
		if dr.RceptNo != "" && dr.Supersedes != "" {
			parents[dr.RceptNo] = dr.Supersedes
		}
	}
}

func disclosureLineageRoot(rceptNo string, parents map[string]string) string {
	cur := rceptNo
	for hops := 0; hops <= len(parents); hops++ {
		p := parents[cur]
		if p == "" {
			return cur
		}
		cur = p
	}
	return cur
}

type buybackCliffStrat struct {
	holdDays      int
	exitBySym     map[string]timeline.Date
	entryTime     map[string]timeline.UtcMicros
	seenRcepts    map[string]bool
	parentByRcept map[string]string
}

func (s *buybackCliffStrat) Name() string { return "kr_buyback_cliff_v1" }

func (s *buybackCliffStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
		s.entryTime = make(map[string]timeline.UtcMicros)
		s.seenRcepts = make(map[string]bool)
		s.parentByRcept = make(map[string]string)
	}
	today := ctx.Date()
	updateDisclosureParents(ctx, s.parentByRcept)
	discs := ctx.ActiveDisclosures()
	for sym := range s.exitBySym {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.exitBySym, sym)
			delete(s.entryTime, sym)
		}
	}
	for _, disc := range discs {
		root := disclosureLineageRoot(disc.RceptNo, s.parentByRcept)
		if s.seenRcepts[root] || (disc.Supersedes != "" && s.seenRcepts[disc.Supersedes]) {
			s.seenRcepts[disc.RceptNo] = true
			s.seenRcepts[root] = true
		}
	}
	var orders []execution.OrderRequest
	for _, disc := range discs {
		doc, ok := disc.Payload.(buyback.Doc)
		if !ok || doc.StockCode == "" {
			continue
		}
		if doc.IsThirdPartyOrEB && !ctx.PositionQty(doc.StockCode).IsZero() {
			if entryUs := s.entryTime[doc.StockCode]; entryUs == 0 || disc.AvailableTs.Micros() > entryUs {
				s.exitBySym[doc.StockCode] = today
			}
		}
	}
	for _, sym := range ctx.HeldSymbols() {
		ex, ok := s.exitBySym[sym]
		if !ok || today.Before(ex) || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		bar, hasBar := ctx.LatestBar(sym)
		if qty.IsZero() || !hasBar || !bar.VerifiedRaw {
			continue
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("bb-exit:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          today,
			ReduceOnly:    true,
		})
	}
	remCash := ctx.Cash().Ticks()
	for _, disc := range discs {
		doc, ok := disc.Payload.(buyback.Doc)
		if !ok || doc.StockCode == "" {
			continue
		}
		root := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
		if s.seenRcepts[doc.RceptNo] || s.seenRcepts[root] {
			continue
		}
		if doc.Action != buyback.ActionCancel && doc.Action != buyback.ActionAcquire {
			continue
		}
		if doc.Shares <= 0 && doc.AmountKRW <= 0 {
			continue
		}
		if !ctx.PositionQty(doc.StockCode).IsZero() || ctx.HasPendingOrder(doc.StockCode) {
			continue
		}
		bar, hasBar := ctx.LatestBar(doc.StockCode)
		if !hasBar || !bar.VerifiedRaw || bar.RawClose.Ticks() <= 0 {
			continue
		}
		qty, reserved, ok := sizeFiveSlotEntry(remCash, bar.RawClose)
		if !ok {
			continue
		}
		remCash -= reserved
		s.seenRcepts[doc.RceptNo] = true
		s.seenRcepts[root] = true
		s.entryTime[doc.StockCode] = ctx.DecisionTime().Micros()
		s.exitBySym[doc.StockCode] = instrument.AddKRXTradingDays(today, s.holdDays)
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("bb-buy:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
			Symbol:        doc.StockCode,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty,
			ExpectedPrice: bar.RawClose,
			Date:          today,
		})
	}
	return orders, nil
}

type dividendCarryStrat struct {
	minYieldBps   int64
	entryLeadDays int
	exitBySym     map[string]timeline.Date
	seenRcepts    map[string]bool
	parentByRcept map[string]string
}

func (s *dividendCarryStrat) Name() string { return "kr_dividend_carry_v1" }

func (s *dividendCarryStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
		s.seenRcepts = make(map[string]bool)
		s.parentByRcept = make(map[string]string)
	}
	today := ctx.Date()
	for sym := range s.exitBySym {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.exitBySym, sym)
		}
	}
	updateDisclosureParents(ctx, s.parentByRcept)
	activeDiscs := ctx.ActiveDisclosures()
	for _, disc := range activeDiscs {
		root := disclosureLineageRoot(disc.RceptNo, s.parentByRcept)
		if s.seenRcepts[root] || (disc.Supersedes != "" && s.seenRcepts[disc.Supersedes]) {
			s.seenRcepts[disc.RceptNo] = true
			s.seenRcepts[root] = true
		}
	}
	var orders []execution.OrderRequest
	for _, sym := range ctx.HeldSymbols() {
		ex, ok := s.exitBySym[sym]
		if !ok || today.Before(ex) || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		bar, hasBar := ctx.LatestBar(sym)
		if qty.IsZero() || !hasBar || !bar.VerifiedRaw {
			continue
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("div-exit:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          today,
			ReduceOnly:    true,
		})
	}
	remCash := ctx.Cash().Ticks()
	for _, disc := range activeDiscs {
		doc, ok := disc.Payload.(governance.Doc)
		if !ok || doc.Kind != governance.EventDividend || doc.StockCode == "" || doc.RecordDate.IsZero() || doc.DPS <= 0 {
			continue
		}
		root := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
		if s.seenRcepts[doc.RceptNo] || s.seenRcepts[root] {
			continue
		}
		cumDiv := instrument.AddKRXTradingDays(doc.RecordDate, -2)
		if !today.Before(cumDiv) {
			continue
		}
		entryStart := instrument.AddKRXTradingDays(cumDiv, -s.entryLeadDays)
		if today.Before(entryStart) {
			continue
		}
		if !ctx.PositionQty(doc.StockCode).IsZero() || ctx.HasPendingOrder(doc.StockCode) {
			continue
		}
		bar, hasBar := ctx.LatestBar(doc.StockCode)
		if !hasBar || !bar.VerifiedRaw || bar.RawClose.Ticks() <= 0 {
			continue
		}
		dpsTicks, err := fixed.CheckedMul(doc.DPS, fixed.Scale)
		if err != nil {
			continue
		}
		yieldBps, err := fixed.MulDivFloor(dpsTicks, fixed.BpsDenom, bar.RawClose.Ticks())
		if err != nil || yieldBps < s.minYieldBps {
			continue
		}
		qty, reserved, ok := sizeFiveSlotEntry(remCash, bar.RawClose)
		if !ok {
			continue
		}
		remCash -= reserved
		s.seenRcepts[doc.RceptNo] = true
		s.seenRcepts[root] = true
		s.exitBySym[doc.StockCode] = cumDiv
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("div-buy:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
			Symbol:        doc.StockCode,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty,
			ExpectedPrice: bar.RawClose,
			Date:          today,
		})
	}
	return orders, nil
}

type cbRefixStrat struct {
	holdDays      int
	exitBySym     map[string]timeline.Date
	seenRcepts    map[string]bool
	parentByRcept map[string]string
}

func (s *cbRefixStrat) Name() string { return "kr_cb_refix_v1" }

func (s *cbRefixStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
		s.seenRcepts = make(map[string]bool)
		s.parentByRcept = make(map[string]string)
	}
	today := ctx.Date()
	for sym := range s.exitBySym {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.exitBySym, sym)
		}
	}
	updateDisclosureParents(ctx, s.parentByRcept)
	activeDiscs := ctx.ActiveDisclosures()
	for _, disc := range activeDiscs {
		root := disclosureLineageRoot(disc.RceptNo, s.parentByRcept)
		if s.seenRcepts[root] || (disc.Supersedes != "" && s.seenRcepts[disc.Supersedes]) {
			s.seenRcepts[disc.RceptNo] = true
			s.seenRcepts[root] = true
		}
	}
	var orders []execution.OrderRequest
	for _, sym := range ctx.HeldSymbols() {
		ex, ok := s.exitBySym[sym]
		if !ok || today.Before(ex) || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		bar, hasBar := ctx.LatestBar(sym)
		if qty.IsZero() || !hasBar || !bar.VerifiedRaw {
			continue
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("cb-exit:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          today,
			ReduceOnly:    true,
		})
	}
	remCash := ctx.Cash().Ticks()
	for _, disc := range activeDiscs {
		doc, ok := disc.Payload.(mezzanine.Doc)
		if !ok || doc.StockCode == "" || doc.Kind != mezzanine.EventRefix {
			continue
		}
		root := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
		if s.seenRcepts[doc.RceptNo] || s.seenRcepts[root] {
			continue
		}
		if doc.IsUpwardRefix || doc.ConversionPrice <= 0 || doc.PrevPrice <= 0 || doc.ConversionPrice >= doc.PrevPrice || doc.FloorRefixBps.Int64() == 0 || doc.FloorRefixBps.Int64() > 7500 {
			continue
		}
		if !ctx.PositionQty(doc.StockCode).IsZero() || ctx.HasPendingOrder(doc.StockCode) {
			continue
		}
		bar, hasBar := ctx.LatestBar(doc.StockCode)
		if !hasBar || !bar.VerifiedRaw || bar.RawClose.Ticks() <= 0 {
			continue
		}
		qty, reserved, ok := sizeFiveSlotEntry(remCash, bar.RawClose)
		if !ok {
			continue
		}
		remCash -= reserved
		s.seenRcepts[doc.RceptNo] = true
		s.seenRcepts[root] = true
		s.exitBySym[doc.StockCode] = instrument.AddKRXTradingDays(today, s.holdDays)
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("cb-buy:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
			Symbol:        doc.StockCode,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty,
			ExpectedPrice: bar.RawClose,
			Date:          today,
		})
	}
	return orders, nil
}

type flowSmartMoneyStrat struct {
	streakDays          int
	exitSellDays        int
	holdDays            int
	hist                *barHistory
	exitBySym           map[string]timeline.Date
	lastEnteredFlowDate map[string]timeline.Date
}

func (s *flowSmartMoneyStrat) Name() string { return "kr_flow_smart_money_v1" }

func (s *flowSmartMoneyStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(4)
		s.exitBySym = make(map[string]timeline.Date)
		s.lastEnteredFlowDate = make(map[string]timeline.Date)
	}
	s.hist.ingest(ctx, false)
	today := ctx.Date()
	var orders []execution.OrderRequest
	for sym := range s.exitBySym {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.exitBySym, sym)
		}
	}
	for _, sym := range ctx.HeldSymbols() {
		if ctx.HasPendingOrder(sym) {
			continue
		}
		ex, hasEx := s.exitBySym[sym]
		sellDate, sellStreak := matchedFlowSignStreak(ctx, sym, s.exitSellDays, -1)
		if sellStreak && !sellDate.After(s.lastEnteredFlowDate[sym]) {
			sellStreak = false
		}
		if (hasEx && !today.Before(ex)) || sellStreak {
			qty := ctx.PositionQty(sym)
			bar, hasBar := ctx.LatestBar(sym)
			if qty.IsZero() || !hasBar || !bar.VerifiedRaw {
				continue
			}
			orders = append(orders, execution.OrderRequest{
				ClientOrderID: fmt.Sprintf("flow-exit:%s:%d", sym, ctx.DecisionTime().Micros()),
				Symbol:        sym,
				Market:        resolveBarMarket(bar),
				Side:          ledger.SideSell,
				Type:          execution.OrderMarket,
				Qty:           qty,
				Date:          today,
				ReduceOnly:    true,
			})
		}
	}
	remCash := ctx.Cash().Ticks()
	for _, sym := range s.hist.symbols() {
		if !ctx.PositionQty(sym).IsZero() || ctx.HasPendingOrder(sym) {
			continue
		}
		flowDate, okStreak := matchedFlowSignStreak(ctx, sym, s.streakDays, 1)
		if !okStreak || !flowDate.After(s.lastEnteredFlowDate[sym]) {
			continue
		}
		if flowDate.Before(instrument.AddKRXTradingDays(today, -1)) {
			continue
		}
		bar, hasBar := ctx.LatestBar(sym)
		if !hasBar || !bar.VerifiedRaw || bar.RawClose.Ticks() <= 0 {
			continue
		}
		qty, reserved, ok := sizeFiveSlotEntry(remCash, bar.RawClose)
		if !ok {
			continue
		}
		remCash -= reserved
		s.lastEnteredFlowDate[sym] = flowDate
		s.exitBySym[sym] = instrument.AddKRXTradingDays(today, s.holdDays)
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("flow-buy:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty,
			ExpectedPrice: bar.RawClose,
			Date:          today,
		})
	}
	return orders, nil
}

func matchedFlowSignStreak(ctx *engine.CausalContext, sym string, needDays int, sign int) (timeline.Date, bool) {
	if needDays <= 0 {
		return timeline.Date{}, false
	}
	fHist := ctx.SeriesHistory("FLOW_FOREIGN_NET_KRW", sym)
	pHist := ctx.SeriesHistory("FLOW_PENSION_NET_KRW", sym)
	if len(fHist) < needDays || len(pHist) < needDays {
		return timeline.Date{}, false
	}
	fTail := fHist[len(fHist)-needDays:]
	pTail := pHist[len(pHist)-needDays:]
	for i := 0; i < needDays; i++ {
		if fTail[i].Unit != pit.UnitKRW || pTail[i].Unit != pit.UnitKRW {
			return timeline.Date{}, false
		}
		if fTail[i].Date != pTail[i].Date {
			return timeline.Date{}, false
		}
		if i > 0 && !fTail[i].Date.After(fTail[i-1].Date) {
			return timeline.Date{}, false
		}
		if sign > 0 {
			if fTail[i].Value <= 0 || pTail[i].Value <= 0 {
				return timeline.Date{}, false
			}
		} else {
			if fTail[i].Value >= 0 || pTail[i].Value >= 0 {
				return timeline.Date{}, false
			}
		}
	}
	return fTail[needDays-1].Date, true
}

type nxtPostDisclosureStrat struct {
	maxGapBps     int64
	holdDays      int
	seenRcepts    map[string]bool
	parentByRcept map[string]string
	exitBySym     map[string]timeline.Date
}

func (s *nxtPostDisclosureStrat) Name() string { return "kr_nxt_post_disclosure_v1" }

func (s *nxtPostDisclosureStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.seenRcepts == nil {
		s.seenRcepts = make(map[string]bool)
	}
	if s.parentByRcept == nil {
		s.parentByRcept = make(map[string]string)
	}
	if s.exitBySym == nil {
		s.exitBySym = make(map[string]timeline.Date)
	}
	today := ctx.Date()
	updateDisclosureParents(ctx, s.parentByRcept)
	for sym := range s.exitBySym {
		if ctx.PositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.exitBySym, sym)
		}
	}
	remCash := ctx.Cash().Ticks()
	var orders []execution.OrderRequest
	for _, sym := range ctx.HeldSymbols() {
		ex, ok := s.exitBySym[sym]
		if !ok || today.Before(ex) || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		bar, hasBar := ctx.LatestBar(sym)
		if qty.IsZero() || !hasBar || !bar.VerifiedRaw {
			continue
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("nxt-exit:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          today,
			ReduceOnly:    true,
		})
	}
	for _, disc := range ctx.ActiveDisclosures() {
		doc, ok := disc.Payload.(buyback.Doc)
		if !ok || doc.StockCode == "" || doc.Action != buyback.ActionAcquire {
			continue
		}
		root := disclosureLineageRoot(doc.RceptNo, s.parentByRcept)
		if s.seenRcepts[root] || (disc.Supersedes != "" && s.seenRcepts[disc.Supersedes]) {
			s.seenRcepts[doc.RceptNo] = true
			s.seenRcepts[root] = true
		}
		if s.seenRcepts[doc.RceptNo] || s.seenRcepts[root] {
			continue
		}
		bar, hasBar := ctx.LatestBar(doc.StockCode)
		if !hasBar || !bar.VerifiedRaw || bar.IsVITriggered || bar.RawClose.Ticks() <= 0 {
			continue
		}
		if bar.Session != instrument.SessionNXTPre && bar.Session != instrument.SessionNXTAfter {
			continue
		}
		if bar.PrevClose.Ticks() <= 0 {
			continue
		}
		gap, okGap := clampedReturnBps(bar.RawClose, bar.PrevClose)
		if !okGap || gap >= s.maxGapBps {
			continue
		}
		if !ctx.PositionQty(doc.StockCode).IsZero() || ctx.HasPendingOrder(doc.StockCode) {
			continue
		}
		qty, reserved, ok := sizeFiveSlotEntry(remCash, bar.RawClose)
		if !ok {
			continue
		}
		remCash -= reserved
		s.seenRcepts[doc.RceptNo] = true
		s.seenRcepts[root] = true
		hold := s.holdDays
		if hold <= 0 {
			hold = 5
		}
		s.exitBySym[doc.StockCode] = instrument.AddKRXTradingDays(today, hold)
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("nxt-buy:%s:%s:%d", doc.StockCode, doc.RceptNo, ctx.DecisionTime().Micros()),
			Symbol:        doc.StockCode,
			Market:        resolveBarMarket(bar),
			Side:          ledger.SideBuy,
			Type:          execution.OrderLimit,
			TIF:           execution.TIFGTC,
			LimitPrice:    bar.RawClose,
			Qty:           qty,
			ExpectedPrice: bar.RawClose,
			Date:          today,
		})
	}
	return orders, nil
}

type longShortPairStrat struct {
	lookback int
	holdDays int
	locateID string
	hist     *barHistory
	exitDate map[string]timeline.Date
}

func (s *longShortPairStrat) Name() string { return "kr_long_short_pair_v1" }

func (s *longShortPairStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(s.lookback + 2)
	}
	if s.exitDate == nil {
		s.exitDate = make(map[string]timeline.Date)
	}
	s.hist.ingest(ctx, false)
	today := ctx.Date()
	var orders []execution.OrderRequest
	for sym := range s.exitDate {
		if ctx.PositionQty(sym).IsZero() && ctx.ShortPositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.exitDate, sym)
		}
	}
	for _, sym := range ctx.HeldSymbols() {
		exp, ok := s.exitDate[sym]
		if !ok || today.Before(exp) || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.PositionQty(sym)
		if qty.IsZero() {
			continue
		}
		mkt := instrument.MarketKRXKOSPI
		if bar, has := ctx.LatestBar(sym); has {
			mkt = resolveBarMarket(bar)
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("lsp-exit-long:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        mkt,
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          today,
			ReduceOnly:    true,
		})
	}
	for _, sym := range ctx.ShortHeldSymbols() {
		exp, ok := s.exitDate[sym]
		if !ok || today.Before(exp) || ctx.HasPendingOrder(sym) {
			continue
		}
		qty := ctx.ShortPositionQty(sym)
		if qty.IsZero() {
			continue
		}
		mkt := instrument.MarketKRXKOSPI
		if bar, has := ctx.LatestBar(sym); has {
			mkt = resolveBarMarket(bar)
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("lsp-cover-short:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym,
			Market:        mkt,
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty,
			Date:          today,
			ReduceOnly:    true,
		})
	}
	if len(ctx.HeldSymbols()) > 0 || len(ctx.ShortHeldSymbols()) > 0 {
		return orders, nil
	}
	type ranked struct {
		sym string
		ret int64
	}
	var cands []ranked
	for _, sym := range s.hist.symbols() {
		ret, ok := s.hist.windowReturnBps(sym, s.lookback, 0)
		if !ok {
			continue
		}
		cands = append(cands, ranked{sym: sym, ret: ret})
	}
	if len(cands) < 2 {
		return orders, nil
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].ret != cands[j].ret {
			return cands[i].ret > cands[j].ret
		}
		return cands[i].sym < cands[j].sym
	})
	if cands[0].ret <= cands[len(cands)-1].ret {
		return orders, nil
	}
	longSym := cands[0].sym
	shortSym := cands[len(cands)-1].sym
	if longSym == shortSym || ctx.HasPendingOrder(longSym) || ctx.HasPendingOrder(shortSym) {
		return orders, nil
	}
	remCash := ctx.Cash().Ticks()
	if longBar, ok := ctx.LatestBar(longSym); ok && longBar.VerifiedRaw && longBar.RawClose.Ticks() > 0 {
		if qty, reserved, okSz := sizeFiveSlotEntry(remCash, longBar.RawClose); okSz {
			remCash -= reserved
			s.exitDate[longSym] = instrument.AddKRXTradingDays(today, s.holdDays)
			orders = append(orders, execution.OrderRequest{
				ClientOrderID: fmt.Sprintf("lsp-long:%s:%d", longSym, ctx.DecisionTime().Micros()),
				Symbol:        longSym,
				Market:        resolveBarMarket(longBar),
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				Qty:           qty,
				ExpectedPrice: longBar.RawClose,
				Date:          today,
			})
		}
	}
	if shortBar, ok := ctx.LatestBar(shortSym); ok && shortBar.VerifiedRaw && shortBar.RawClose.Ticks() > 0 {
		if qty, reserved, okSz := sizeFiveSlotEntry(remCash, shortBar.RawClose); okSz {
			_ = reserved
			s.exitDate[shortSym] = instrument.AddKRXTradingDays(today, s.holdDays)
			orders = append(orders, execution.OrderRequest{
				ClientOrderID: fmt.Sprintf("lsp-short:%s:%d", shortSym, ctx.DecisionTime().Micros()),
				Symbol:        shortSym,
				Market:        resolveBarMarket(shortBar),
				Side:          ledger.SideSell,
				Type:          execution.OrderMarket,
				Qty:           qty,
				ExpectedPrice: shortBar.RawClose,
				Date:          today,
				LocateID:      s.locateID,
			})
		}
	}
	return orders, nil
}

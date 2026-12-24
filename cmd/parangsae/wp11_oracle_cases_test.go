package main

import (
	"fmt"
	"hash/fnv"
	"math/big"
	"sort"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const wp11IntradayProbeSeries = "wp11_intraday_probe"

type wp11OracleProbeStrategy struct {
	held     map[string]int
	forced   map[string][][2]string
	forceQty map[string]int64
	forceTIF map[string]execution.TimeInForce
	notional int64
}

func wp11NewOracleProbe(forced map[string][][2]string, forceQty map[string]int64) *wp11OracleProbeStrategy {
	return &wp11OracleProbeStrategy{held: map[string]int{}, forced: forced, forceQty: forceQty, notional: 1_500_000}
}

func (s *wp11OracleProbeStrategy) Name() string { return "oracle_probe" }

func wp11OracleProbeHash(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}

func wp11OracleProbeTIF(h uint32) execution.TimeInForce {
	switch {
	case h%7 == 3:
		return execution.TIFGTC
	case h%2 == 0:
		return execution.TIFMOC
	}
	return execution.TIFDay
}

func (s *wp11OracleProbeStrategy) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	var bars []pit.MarketBar
	var triggers []string
	for cf := range ctx.StepFacts() {
		f := cf.Value()
		switch f.Kind {
		case timeline.FactBar:
			if b, ok := f.Payload.(pit.MarketBar); ok {
				bars = append(bars, b)
			}
		case timeline.FactSeries:
			if r, ok := f.Payload.(pit.SeriesRecord); ok && r.Series == wp11IntradayProbeSeries {
				triggers = append(triggers, r.Symbol)
			}
		}
	}
	sort.Slice(bars, func(i, j int) bool { return bars[i].Symbol < bars[j].Symbol })
	sort.Strings(triggers)
	today := ctx.Date()
	iso := today.ISO()
	us := ctx.DecisionTime().Micros()
	var out []execution.OrderRequest
	for _, sym := range triggers {
		if ctx.HasPendingOrder(sym) || !ctx.PositionQty(sym).IsZero() {
			continue
		}
		last, ok := ctx.LatestBar(sym)
		if !ok || last.RawClose.Ticks() <= 0 {
			return nil, fmt.Errorf("intraday probe trigger for %s at %d has no earlier bar to size the order", sym, us)
		}
		q, err := fixed.QtyFromInt(max(s.notional*fixed.Scale/last.RawClose.Ticks(), 1))
		if err != nil {
			return nil, err
		}
		out = append(out, execution.OrderRequest{ClientOrderID: fmt.Sprintf("pi:%s:%d", sym, us), Symbol: sym, Market: last.Market, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: wp11OracleProbeTIF(wp11OracleProbeHash(sym + iso)), Qty: q, Date: today})
	}
	for _, b := range bars {
		sym := b.Symbol
		if ctx.HasPendingOrder(sym) {
			continue
		}
		pos := ctx.PositionQty(sym)
		h := wp11OracleProbeHash(sym + iso)
		windows, forced := s.forced[sym]
		inWindow := false
		for _, w := range windows {
			if iso >= w[0] && iso < w[1] {
				inWindow = true
			}
		}
		tif := wp11OracleProbeTIF(h)
		if ft, ok := s.forceTIF[sym]; ok {
			tif = ft
		}
		if pos.IsZero() {
			want := h%5 == 0
			if forced {
				want = inWindow
			}
			if !want || b.RawClose.Ticks() <= 0 {
				continue
			}
			shares := s.notional * fixed.Scale / b.RawClose.Ticks()
			if fq, ok := s.forceQty[sym]; ok {
				shares = fq
			}
			q, err := fixed.QtyFromInt(max(shares, 1))
			if err != nil {
				return nil, err
			}
			out = append(out, execution.OrderRequest{ClientOrderID: fmt.Sprintf("pb:%s:%d", sym, us), Symbol: sym, Market: b.Market, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: tif, Qty: q, Date: today})
			continue
		}
		s.held[sym]++
		sell := s.held[sym] >= 2+int(h%6)
		if forced {
			sell = !inWindow
		}
		if !sell {
			continue
		}
		q := pos
		if !forced && h%4 == 1 && pos.WholeInt() >= 2 {
			half, err := fixed.QtyFromInt(pos.WholeInt() / 2)
			if err != nil {
				return nil, err
			}
			q = half
		}
		out = append(out, execution.OrderRequest{ClientOrderID: fmt.Sprintf("ps:%s:%d", sym, us), Symbol: sym, Market: b.Market, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: tif, Qty: q, Date: today, ReduceOnly: true})
	}
	return out, nil
}

type wp11DecisionRecordingStrategy struct {
	inner     engine.Strategy
	decisions []engine.DecisionRecord
}

func (r *wp11DecisionRecordingStrategy) Name() string { return r.inner.Name() }

func (r *wp11DecisionRecordingStrategy) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	orders, err := r.inner.OnDecision(ctx)
	if err != nil || len(orders) == 0 {
		return orders, err
	}
	canonical := append([]execution.OrderRequest(nil), orders...)
	sort.SliceStable(canonical, func(i, j int) bool { return engine.CompareOrderRequests(canonical[i], canonical[j]) < 0 })
	r.decisions = append(r.decisions, engine.DecisionRecord{DecisionTime: ctx.DecisionTime(), Orders: canonical})
	return orders, nil
}

type wp11OracleCase struct {
	name       string
	factory    func() engine.Strategy
	costMarket instrument.Market
	initialKRW int64
	delay      int
	partBps    int64
	cost2x     bool
	liquidity  instrument.LiquidityPolicy
}

type wp11OracleOutcome struct {
	diffs                   []string
	oracleFailed            bool
	filledSymbols           map[string]bool
	abort                   string
	fills                   int
	rejectReasons           map[string]int
	maxParticipationBps     int64
	maxProviderFillToBarBps int64
	capLimited              int
}

func wp11OracleCaseConfig(t *testing.T, holdout timeline.Date, c wp11OracleCase) (engine.RunConfig, wp11OracleParams) {
	t.Helper()
	initialKRW := c.initialKRW
	if initialKRW == 0 {
		initialKRW = 100_000_000
	}
	initCash, err := fixed.CashFromInt(initialKRW)
	if err != nil {
		t.Fatal(err)
	}
	cfg := engine.RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(c.costMarket),
		IdleCashRateBps:     fixed.NewBps(300),
		FillDelayBars:       c.delay,
		MaxParticipationBps: fixed.NewBps(c.partBps),
		LiquidityPolicy:     c.liquidity,
		HoldoutStart:        holdout,
	}
	hd, err := wp11ParseOracleDate(holdout.ISO())
	if err != nil {
		t.Fatal(err)
	}
	p := wp11OracleParams{initialKRW: initialKRW, buyFeeBps: 2, sellFeeBps: 2, slipBps: 10, rateBps: 300, delay: c.delay, holdout: hd, maxPartBps: c.partBps, etfLiquidityProvider: c.liquidity == instrument.LiquidityETFLP}
	if c.cost2x {
		scaled, err := cfg.Costs.Scaled(2)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Costs = scaled
		p.buyFeeBps, p.sellFeeBps, p.slipBps = 4, 4, 20
	}
	return cfg, p
}

func wp11RunOracleCase(t *testing.T, stream *timeline.Stream, recs []wp11OracleRecord, cal wp11OracleCalendar, holdout timeline.Date, c wp11OracleCase, mutate func(*wp11OracleParams)) wp11OracleOutcome {
	t.Helper()
	cfg, p := wp11OracleCaseConfig(t, holdout, c)
	if mutate != nil {
		mutate(&p)
	}
	rec := &wp11DecisionRecordingStrategy{inner: c.factory()}
	res, runErr := engine.Run(stream, rec, cfg)
	or, err := wp11OracleRun(recs, rec.decisions, cal, p)
	if err != nil {
		return wp11OracleOutcome{oracleFailed: true, diffs: []string{fmt.Sprintf("oracle failed: %v", err)}}
	}
	switch {
	case or.abort == "" && runErr != nil:
		return wp11OracleOutcome{diffs: []string{fmt.Sprintf("engine run failed but the oracle completed: %v", runErr)}}
	case or.abort != "" && runErr == nil:
		return wp11OracleOutcome{diffs: []string{fmt.Sprintf("oracle expects an abort (%s) but the engine completed", or.abort)}}
	case or.abort != "" && !strings.Contains(runErr.Error(), "corporate action"):
		return wp11OracleOutcome{diffs: []string{fmt.Sprintf("oracle expects a corporate-action abort (%s), engine error: %v", or.abort, runErr)}}
	case or.abort != "":
		return wp11OracleOutcome{abort: fmt.Sprintf("oracle: %s; engine: %v", or.abort, runErr)}
	}
	reasons := map[string]int{}
	for _, r := range or.rejects {
		reasons[r.reason]++
	}
	maxBps, maxProviderBps, err := wp11EngineMaxParticipationBps(res.Fills, recs, c.liquidity)
	if err != nil {
		return wp11OracleOutcome{diffs: []string{err.Error()}}
	}
	filled := map[string]bool{}
	for _, f := range res.Fills {
		filled[f.Symbol] = true
	}
	return wp11OracleOutcome{diffs: wp11CompareEngineWithOracle(res, or), fills: len(res.Fills), filledSymbols: filled, rejectReasons: reasons, maxParticipationBps: maxBps, maxProviderFillToBarBps: maxProviderBps, capLimited: or.capLimited}
}

func wp11EngineMaxParticipationBps(fills []ledger.FillEvent, recs []wp11OracleRecord, liquidity instrument.LiquidityPolicy) (int64, int64, error) {
	volume := map[string]*big.Int{}
	market := map[string]string{}
	duplicate := map[string]bool{}
	for _, r := range recs {
		if r.kind != "bar" {
			continue
		}
		k := r.symbol + "|" + r.date.iso()
		if _, seen := volume[k]; seen {
			duplicate[k] = true
		}
		volume[k], market[k] = r.bar.volume, r.market
	}
	maxBps, maxProviderBps := int64(0), int64(0)
	for i, f := range fills {
		k := f.Symbol + "|" + f.Date.ISO()
		vol, ok := volume[k]
		switch {
		case !ok:
			return 0, 0, fmt.Errorf("engine fill #%d %s has no bar in the stream", i, k)
		case duplicate[k]:
			return 0, 0, fmt.Errorf("engine fill #%d %s matches several bars; participation is ambiguous", i, k)
		case vol.Sign() <= 0:
			return 0, 0, fmt.Errorf("engine fill #%d %s filled on a zero-volume bar", i, k)
		}
		fillBps := new(big.Int).Quo(wp11Mul(wp11Int(f.Qty.Ticks()), wp11Int(10000)), vol).Int64()
		if liquidity == instrument.LiquidityETFLP && market[k] == "KRX_ETF" {
			maxProviderBps = max(maxProviderBps, fillBps)
			continue
		}
		maxBps = max(maxBps, fillBps)
	}
	return maxBps, maxProviderBps, nil
}

func wp11AssertFillsWithinParticipationCap(t *testing.T, name string, capBps int64, out wp11OracleOutcome) {
	t.Helper()
	limit := capBps
	if limit == 0 {
		limit = 10000
	}
	if out.maxParticipationBps > limit {
		t.Errorf("%s: %s: an engine fill takes %d bps of its bar's volume, above the %d bps limit (participation cap %d bps; fills never exceed bar volume even at cap 0)", causeEngine, name, out.maxParticipationBps, limit, capBps)
	}
}

func wp11AssertCapBinds(t *testing.T, name string, capBps int64, out wp11OracleOutcome) {
	t.Helper()
	if out.rejectReasons["partial_fill_participation_cap"]+out.rejectReasons["participation_cap_exceeded"] == 0 {
		t.Errorf("%s: %s: the %d bps participation cap never cut an order (cap-limited fills=%d, rejects %v); the case is the uncapped run again", causeInput, name, capBps, out.capLimited, out.rejectReasons)
	}
}

func wp11ReportOracleDiffs(t *testing.T, name string, out wp11OracleOutcome) {
	t.Helper()
	if len(out.diffs) == 0 {
		return
	}
	shown := out.diffs
	if len(shown) > 40 {
		shown = append(shown[:40:40], fmt.Sprintf("... %d more", len(out.diffs)-40))
	}
	if out.oracleFailed {
		t.Errorf("%s: %s: the oracle cannot replay this input: %s", causeInput, name, strings.Join(shown, "\n"))
		return
	}
	t.Errorf("%s: %s: engine and math/big oracle disagree (%d diffs):\n%s", causeEngine, name, len(out.diffs), strings.Join(shown, "\n"))
}

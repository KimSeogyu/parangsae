package main

import (
	"context"
	"fmt"
	"hash/fnv"
	"math/big"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const wp11IntradayProbeSeries = "wp11_intraday_probe"

type wp11OracleProbeStrategy struct {
	held         map[string]int
	forced       map[string][][2]string
	forceQty     map[string]int64
	forceTIF     map[string]spec.TimeInForce
	notional     int64
	latestClose  map[string]fixed.Int128
	stepBars     []wp11ProbeBar
	stepTriggers []string
	seq          int
}

type wp11ProbeBar struct {
	id  spec.InstrumentID
	bar timeline.BarPayload
}

func wp11NewOracleProbe(forced map[string][][2]string, forceQty map[string]int64) *wp11OracleProbeStrategy {
	return &wp11OracleProbeStrategy{
		held: map[string]int{}, forced: forced, forceQty: forceQty,
		notional: 1_500_000, latestClose: map[string]fixed.Int128{},
	}
}

func (s *wp11OracleProbeStrategy) Ready() bool               { return true }
func (s *wp11OracleProbeStrategy) CanonicalSpec() string     { return "oracle_probe_v1" }
func (s *wp11OracleProbeStrategy) Snapshot() ([]byte, error) { return []byte("{}"), nil }
func (s *wp11OracleProbeStrategy) Restore(_ []byte) error    { return nil }

func (s *wp11OracleProbeStrategy) OnWarmupFact(_ timeline.Causal[timeline.Fact], _ runtime.PortfolioView) error {
	return nil
}

func (s *wp11OracleProbeStrategy) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	f := ev.Value()
	switch f.Kind {
	case timeline.FactBar:
		id, okID := view.InstrumentByKey(f.InstrumentKey)
		if b, ok := f.Bar(); ok && okID {
			if b.Close.Sign() > 0 {
				s.latestClose[id.NativeSymbol] = b.Close
			}
			s.stepBars = append(s.stepBars, wp11ProbeBar{id: id, bar: b})
		}
	case timeline.FactSeries:
		if r, ok := f.SeriesMeta(); ok && r.Series == wp11IntradayProbeSeries && r.Symbol != "" {
			s.stepTriggers = append(s.stepTriggers, r.Symbol)
		}
	}
	return nil
}

func wp11OracleProbeHash(s string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return h.Sum32()
}

func wp11OracleProbeTIF(h uint32) spec.TimeInForce {
	if h%2 == 0 {
		return spec.TIFMOC
	}
	return spec.TIFDay
}

func (s *wp11OracleProbeStrategy) probeQtyForClose(px fixed.Int128) (fixed.Int128, error) {
	n, err := fixed.Int128FromInt(s.notional)
	if err != nil {
		return fixed.Int128{}, err
	}
	shares, err := n.MulDivFloor(fixed.ScaleInt128, px)
	if err != nil {
		return fixed.Int128{}, err
	}
	w, err := shares.WholeInt64()
	if err != nil {
		return fixed.Int128{}, err
	}
	return fixed.Int128FromInt(max(w, 1))
}

func (s *wp11OracleProbeStrategy) findInstrumentID(view runtime.PortfolioView, sym string) (spec.InstrumentID, bool) {
	for _, mkt := range []spec.MarketType{spec.MarketEquity, spec.MarketETF} {
		id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: mkt, NativeSymbol: sym}
		if _, ok := view.KeyFor(id); ok {
			return id, true
		}
	}
	return spec.InstrumentID{}, false
}

func (s *wp11OracleProbeStrategy) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	bars := slices.Clone(s.stepBars)
	triggers := slices.Clone(s.stepTriggers)
	s.stepBars, s.stepTriggers = nil, nil
	sort.Slice(bars, func(i, j int) bool { return bars[i].id.NativeSymbol < bars[j].id.NativeSymbol })
	sort.Strings(triggers)
	iso := wp9KRXCal().TradingDateAt(availUs).ISO()
	realm := view.DefaultRealm()
	var out []runtime.Intent
	for _, sym := range triggers {
		id, okID := s.findInstrumentID(view, sym)
		if !okID || len(view.WorkingOrders(realm, id)) > 0 || !view.Position(realm, id).NetQty.IsZero() {
			continue
		}
		lastClose := s.latestClose[sym]
		if lastClose.Sign() <= 0 {
			return nil, fmt.Errorf("intraday probe trigger for %s at %d has no earlier bar to size the order", sym, availUs)
		}
		q, err := s.probeQtyForClose(lastClose)
		if err != nil {
			return nil, err
		}
		s.seq++
		out = append(out, runtime.Intent{
			IntentID: fmt.Sprintf("pi:%s:%d:%d", sym, availUs, s.seq), Realm: realm, SleeveID: "default",
			InstrumentID: id, Action: runtime.IntentSubmit, Side: spec.SideBuy, OrderType: spec.OrderMarket,
			TIF: wp11OracleProbeTIF(wp11OracleProbeHash(sym + iso)), Qty: q,
		})
	}
	for _, pb := range bars {
		in, ok, err := s.probeBarIntent(availUs, iso, view, pb)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, in)
		}
	}
	return out, nil
}

func (s *wp11OracleProbeStrategy) probeBarIntent(availUs int64, iso string, view runtime.PortfolioView, pb wp11ProbeBar) (runtime.Intent, bool, error) {
	realm := view.DefaultRealm()
	sym := pb.id.NativeSymbol
	if len(view.WorkingOrders(realm, pb.id)) > 0 {
		return runtime.Intent{}, false, nil
	}
	pos := view.Position(realm, pb.id).NetQty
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
		return s.probeBuyIntent(availUs, realm, pb, tif, h, forced, inWindow)
	}
	return s.probeSellIntent(availUs, realm, pb, pos, tif, h, forced, inWindow)
}

func (s *wp11OracleProbeStrategy) probeBuyIntent(availUs int64, realm spec.Realm, pb wp11ProbeBar, tif spec.TimeInForce, h uint32, forced, inWindow bool) (runtime.Intent, bool, error) {
	sym := pb.id.NativeSymbol
	want := h%5 == 0
	if forced {
		want = inWindow
	}
	if !want || pb.bar.Close.Sign() <= 0 {
		return runtime.Intent{}, false, nil
	}
	q, err := s.probeQtyForClose(pb.bar.Close)
	if err != nil {
		return runtime.Intent{}, false, err
	}
	if fq, ok := s.forceQty[sym]; ok {
		q, err = fixed.Int128FromInt(max(fq, 1))
		if err != nil {
			return runtime.Intent{}, false, err
		}
	}
	s.seq++
	return runtime.Intent{
		IntentID: fmt.Sprintf("pb:%s:%d:%d", sym, availUs, s.seq), Realm: realm, SleeveID: "default",
		InstrumentID: pb.id, Action: runtime.IntentSubmit, Side: spec.SideBuy, OrderType: spec.OrderMarket,
		TIF: tif, Qty: q,
	}, true, nil
}

func (s *wp11OracleProbeStrategy) probeSellIntent(availUs int64, realm spec.Realm, pb wp11ProbeBar, pos fixed.Int128, tif spec.TimeInForce, h uint32, forced, inWindow bool) (runtime.Intent, bool, error) {
	sym := pb.id.NativeSymbol
	s.held[sym]++
	sell := s.held[sym] >= 2+int(h%6)
	if forced {
		sell = !inWindow
	}
	if !sell {
		return runtime.Intent{}, false, nil
	}
	q := pos
	whole, _ := pos.WholeInt64()
	if !forced && h%4 == 1 && whole >= 2 {
		half, err := fixed.Int128FromInt(whole / 2)
		if err != nil {
			return runtime.Intent{}, false, err
		}
		q = half
	}
	s.seq++
	return runtime.Intent{
		IntentID: fmt.Sprintf("ps:%s:%d:%d", sym, availUs, s.seq), Realm: realm, SleeveID: "default",
		InstrumentID: pb.id, Action: runtime.IntentSubmit, Side: spec.SideSell, OrderType: spec.OrderMarket,
		TIF: tif, Qty: q, ReduceOnly: true,
	}, true, nil
}

type wp11DecisionRecordingStrategy struct {
	inner     runtime.Strategy
	decSeq    uint64
	decisions []wp11DecisionRecord
}

func (r *wp11DecisionRecordingStrategy) Ready() bool               { return r.inner.Ready() }
func (r *wp11DecisionRecordingStrategy) CanonicalSpec() string     { return r.inner.CanonicalSpec() }
func (r *wp11DecisionRecordingStrategy) Snapshot() ([]byte, error) { return r.inner.Snapshot() }
func (r *wp11DecisionRecordingStrategy) Restore(d []byte) error    { return r.inner.Restore(d) }
func (r *wp11DecisionRecordingStrategy) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	return r.inner.OnFact(ev, view)
}
func (r *wp11DecisionRecordingStrategy) OnWarmupFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	return r.inner.OnWarmupFact(ev, view)
}
func (r *wp11DecisionRecordingStrategy) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	r.decSeq++
	intents, err := r.inner.OnDecision(availUs, view)
	if err != nil || len(intents) == 0 {
		return intents, err
	}
	r.decisions = append(r.decisions, wp11DecisionRecord{AvailUs: availUs, DecisionSeq: r.decSeq, Intents: slices.Clone(intents)})
	return intents, nil
}

type wp11OracleCase struct {
	name       string
	factory    func() runtime.Strategy
	initialKRW int64
	delay      int
	partBps    int64
	cost2x     bool
	liquidity  spec.LiquidityPolicy
}

type wp11OracleOutcome struct {
	diffs                   []string
	oracleFailed            bool
	filledSymbols           map[string]bool
	fills                   int
	cancelReasons           map[string]int
	closingAuctionLocks     map[string]int
	maxParticipationBps     int64
	maxProviderFillToBarBps int64
	capLimited              int
}

func wp11OracleCaseConfig(t *testing.T, interner spec.InstrumentInterner, sink runtime.TelemetrySink, holdout timeline.Date, c wp11OracleCase) (runtime.RunConfig, wp11OracleParams) {
	t.Helper()
	initialKRW := c.initialKRW
	if initialKRW == 0 {
		initialKRW = 100_000_000
	}
	cash, err := fixed.Int128FromInt(initialKRW)
	if err != nil {
		t.Fatal(err)
	}
	partBps := c.partBps
	if partBps == 0 {
		partBps = 10000
	}
	lp := c.liquidity
	if lp == "" {
		lp = spec.LiquidityVolumeCap
	}
	stress := 1
	if c.cost2x {
		stress = 2
	}
	realm := wp9KRXRealm()
	cfg := runtime.RunConfig{
		Mode:                 runtime.RunModeSimulatedBacktest,
		Registry:             wp9Registry(t),
		Interner:             interner,
		DefaultRealm:         realm,
		DefaultSleeveID:      "default",
		InitialCapital:       map[spec.Realm]map[spec.AssetID]fixed.Int128{realm: {spec.AssetKRW: cash}},
		ReportingCurrency:    spec.AssetKRW,
		BarInterval:          "1d",
		EvalReturnInterval:   spec.ReturnInterval1D,
		FillDelayBars:        c.delay,
		CostStressMultiplier: stress,
		LiquidityPolicy:      lp,
		MaxParticipationBps:  fixed.MustBps(partBps),
		TelemetrySink:        sink,
	}
	hd := wp11OracleDateFromTimeline(holdout)
	p := wp11OracleParams{
		initialKRW: initialKRW, buyFeeBps: int64(2 * stress), sellFeeBps: int64(2 * stress),
		slipBps: int64(10 * stress), rateBps: 300, delay: c.delay, holdout: hd, maxPartBps: partBps,
		etfLiquidityProvider: lp == spec.LiquidityETFLP,
	}
	return cfg, p
}

func wp11RunOracleCase(t *testing.T, fac forward.FactIteratorFactory, manifestPath string, recs []wp11OracleRecord, holdout timeline.Date, c wp11OracleCase, mutate func(*wp11OracleParams)) wp11OracleOutcome {
	t.Helper()
	var rf forward.RangeFilter
	if !holdout.IsZero() {
		rf.MaxAvailUs = wp9KRXCal().SessionOpenMicros(holdout) - 1
	}
	src, meta, err := fac.Open(manifestPath, rf)
	if err != nil {
		t.Fatal(err)
	}
	tel := newWP11Telemetry()
	cfg, p := wp11OracleCaseConfig(t, meta.Interner, tel, holdout, c)
	if mutate != nil {
		mutate(&p)
	}
	rec := &wp11DecisionRecordingStrategy{inner: c.factory()}
	res, runErr := runtime.Run(context.Background(), cfg, src, rec)
	if runErr != nil {
		return wp11OracleOutcome{diffs: []string{fmt.Sprintf("runtime run failed: %v", runErr)}}
	}
	or, err := wp11OracleRun(recs, rec.decisions, p)
	if err != nil {
		diffs := append([]string{fmt.Sprintf("oracle failed: %v", err)}, wp11CompareEngineWithOracle(res, tel, or)...)
		return wp11OracleOutcome{oracleFailed: true, diffs: diffs}
	}
	maxBps, maxProviderBps, err := wp11EngineMaxParticipationBps(tel.fills, recs, cfg.LiquidityPolicy)
	if err != nil {
		return wp11OracleOutcome{diffs: []string{err.Error()}}
	}
	filled := map[string]bool{}
	for _, f := range tel.fills {
		filled[f.sym] = true
	}
	return wp11OracleOutcome{
		diffs:                   wp11CompareEngineWithOracle(res, tel, or),
		fills:                   len(tel.fills),
		filledSymbols:           filled,
		cancelReasons:           or.cancels,
		closingAuctionLocks:     or.closingAuctionLocks,
		maxParticipationBps:     maxBps,
		maxProviderFillToBarBps: maxProviderBps,
		capLimited:              or.capLimited,
	}
}

func wp11EngineMaxParticipationBps(fills []wp11OracleFill, recs []wp11OracleRecord, liquidity spec.LiquidityPolicy) (int64, int64, error) {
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
		k := f.sym + "|" + f.date
		vol, ok := volume[k]
		switch {
		case !ok:
			return 0, 0, fmt.Errorf("engine fill #%d %s has no bar in stream", i, k)
		case duplicate[k]:
			return 0, 0, fmt.Errorf("engine fill #%d %s matches several bars", i, k)
		case vol.Sign() <= 0:
			return 0, 0, fmt.Errorf("engine fill #%d %s filled on zero-volume bar", i, k)
		}
		fillBps := new(big.Int).Quo(wp11Mul(f.qty, wp11Int(10000)), vol).Int64()
		if liquidity == spec.LiquidityETFLP && market[k] == "KRX_ETF" {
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
		t.Errorf("%s: %s: engine fill takes %d bps of bar volume, above %d bps limit", causeEngine, name, out.maxParticipationBps, limit)
	}
}

func wp11AssertCapBinds(t *testing.T, name string, capBps int64, out wp11OracleOutcome) {
	t.Helper()
	if out.capLimited == 0 {
		t.Errorf("%s: %s: the %d bps participation cap never cut an order (capLimited=%d)", causeInput, name, capBps, out.capLimited)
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
		t.Errorf("%s: %s: oracle cannot replay input: %s", causeInput, name, strings.Join(shown, "\n"))
		return
	}
	t.Errorf("%s: %s: engine and math/big oracle disagree (%d diffs):\n%s", causeEngine, name, len(out.diffs), strings.Join(shown, "\n"))
}

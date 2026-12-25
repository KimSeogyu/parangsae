package main

import (
	"math/big"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp11SynthRNG struct{ state uint64 }

func (r *wp11SynthRNG) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *wp11SynthRNG) between(lo, hi int64) int64 {
	return lo + int64(r.next()%uint64(hi-lo+1))
}

type wp11SynthBarKind int

const (
	wp11SynthNormal wp11SynthBarKind = iota
	wp11SynthHalted
	wp11SynthVI
	wp11SynthUnverified
	wp11SynthOffGrid
	wp11SynthLimitUpLock
	wp11SynthLimitDownLock
	wp11SynthZeroVolume
	wp11SynthMissing
	wp11SynthDelistedBar
	wp11SynthLimitUpClose
	wp11SynthLimitDownClose
	wp11SynthThinVolume
)

type wp11SynthSymbol struct {
	code    string
	market  string
	basePx  int64
	special map[string]wp11SynthBarKind
	lastBar string
}

type wp11SynthCorpAction struct {
	symbol, date, kind string
	num, den           int64
	zeroCash           bool
}

type wp11SynthIntradayTrigger struct {
	symbol, date string
	hour, minute int
}

type wp11SynthSpec struct {
	sessions []wp11OracleDate
	symbols  []wp11SynthSymbol
	actions  []wp11SynthCorpAction
	intraday []wp11SynthIntradayTrigger
	seed     uint64
	minVol   int64
	maxVol   int64
	driftBps int64
	noiseBps int64
}

func wp11SynthWeekdays(from, to wp11OracleDate, closed map[int]bool) []wp11OracleDate {
	var out []wp11OracleDate
	for d := from; d.key() <= to.key(); d = d.addDays(1) {
		wd := d.utc().Weekday()
		if wd == time.Saturday || wd == time.Sunday || closed[d.key()] {
			continue
		}
		out = append(out, d)
	}
	return out
}

func wp11MustOracleDate(t testing.TB, s string) wp11OracleDate {
	t.Helper()
	d, err := wp11ParseOracleDate(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func wp11SynthSnapDown(px int64, market string, d wp11OracleDate) int64 {
	if px < 1 {
		return 1
	}
	return px - px%wp11OracleTickWon(px, market, d)
}

func wp11SynthSnapUp(px int64, market string, d wp11OracleDate) int64 {
	for !wp11OracleOnGrid(wp11Mul(wp11Int(px), wp11Int(wp11Scale)), market, d) {
		px++
	}
	return px
}

func wp11SynthBuildSymbolFacts(t testing.TB, rng *wp11SynthRNG, sp wp11SynthSpec, sym wp11SynthSymbol, splitOn map[int]wp11SynthCorpAction) ([]timeline.Fact, []timeline.BarPayload, spec.InstrumentID) {
	t.Helper()
	board, ok := wp11BoardFromOracleMarket(sym.market)
	if !ok {
		t.Fatalf("unsupported oracle market %q", sym.market)
	}
	mkt := spec.MarketEquity
	if board == spec.BoardETF {
		mkt = spec.MarketETF
	}
	id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: mkt, NativeSymbol: sym.code}
	px := sym.basePx
	prev := int64(0)
	var splitKeys []int
	for k := range splitOn {
		splitKeys = append(splitKeys, k)
	}
	sort.Ints(splitKeys)
	var facts []timeline.Fact
	var bars []timeline.BarPayload
	for _, d := range sp.sessions {
		if sym.lastBar != "" && d.key() > wp11MustOracleDate(t, sym.lastBar).key() {
			break
		}
		for len(splitKeys) > 0 && splitKeys[0] <= d.key() {
			a := splitOn[splitKeys[0]]
			splitKeys = splitKeys[1:]
			px = px * a.den / a.num
			if prev > 0 {
				prev = wp11SynthSnapDown(prev*a.den/a.num, sym.market, d)
			}
		}
		if sym.special[d.iso()] == wp11SynthMissing {
			continue
		}
		b, _ := wp11SynthOneBar(rng, sp, sym, d, &px, &prev)
		us := d.closeUs()
		ts := timeline.Timestamps{SourceEvent: us, SourceAvailable: us, LocalReceived: us}
		facts = append(facts, timeline.NewBarFact(ts, 0, b))
		bars = append(bars, b)
	}
	return facts, bars, id
}

func wp11SynthOneBar(rng *wp11SynthRNG, sp wp11SynthSpec, sym wp11SynthSymbol, d wp11OracleDate, px, prev *int64) (timeline.BarPayload, uint16) {
	drift := sp.driftBps + rng.between(-sp.noiseBps, sp.noiseBps)
	gap := rng.between(-60, 60)
	vol := rng.between(sp.minVol, sp.maxVol)
	wick := rng.between(0, 3)
	o := wp11SynthSnapDown((*px)*(10000+gap)/10000, sym.market, d)
	c := wp11SynthSnapDown((*px)*(10000+drift)/10000, sym.market, d)
	hi := wp11SynthSnapUp(max(o, c)+wick*wp11OracleTickWon(max(o, c), sym.market, d), sym.market, d)
	lo := wp11SynthSnapDown(min(o, c)-wick*wp11OracleTickWon(min(o, c), sym.market, d), sym.market, d)
	if *prev == 0 {
		*prev = o
	}
	flags := uint16(timeline.FactFlagBarVerifiedRaw)
	switch sym.special[d.iso()] {
	case wp11SynthHalted:
		o, hi, lo, c, vol = *prev, *prev, *prev, *prev, 0
		flags = timeline.FactFlagBarHalted
	case wp11SynthVI:
		flags |= timeline.FactFlagBarVITriggered
	case wp11SynthUnverified:
		flags = 0
	case wp11SynthOffGrid:
		c++
		hi = max(hi, c)
	case wp11SynthLimitUpLock:
		c = wp11SynthSnapDown((*prev)*13000/10000, sym.market, d)
		o, hi, lo = c, c, c
	case wp11SynthLimitDownLock:
		c = wp11SynthSnapUp((*prev)*7000/10000+1, sym.market, d)
		o, hi, lo = c, c, c
	case wp11SynthLimitUpClose:
		c = wp11SynthSnapDown((*prev)*13000/10000, sym.market, d)
		o = wp11SynthSnapDown((*prev)*10100/10000, sym.market, d)
		hi, lo = c, o
	case wp11SynthLimitDownClose:
		tick := wp11OracleTickWon(*prev, sym.market, d)
		c = *prev - (*prev)*3000/10000/tick*tick
		o = wp11SynthSnapDown((*prev)*9900/10000, sym.market, d)
		hi, lo = o, c
	case wp11SynthThinVolume:
		vol = 40
	case wp11SynthZeroVolume:
		vol = 0
	case wp11SynthDelistedBar:
		flags = timeline.FactFlagBarDelisted
	}
	bar := timeline.BarPayload{
		Symbol: sym.code, Date: d.timeline(),
		Open: wp9Px(o), High: wp9Px(hi), Low: wp9Px(lo), Close: wp9Px(c),
		PrevClose: wp9Px(*prev), Volume: wp9Px(vol), Flags: flags,
	}
	*px, *prev = c, c
	return bar, flags
}

func wp11SynthActionCashAmount(barsBySym map[string][]timeline.BarPayload, a wp11SynthCorpAction) int64 {
	var last int64
	d := wp9Date(a.date)
	for _, b := range barsBySym[a.symbol] {
		if !b.Date.Before(d) {
			break
		}
		if w, err := b.Close.WholeInt64(); err == nil {
			last = w
		}
	}
	switch a.kind {
	case "SPLIT":
		return last * a.den / a.num
	case "CASH_DIVIDEND":
		return max(last/60, 1)
	}
	return last
}

func wp11BuildSynthFacts(t testing.TB, sp wp11SynthSpec, assetClass spec.AssetClass) ([]timeline.Fact, forward.ManifestMeta, []wp11OracleRecord) {
	t.Helper()
	rng := &wp11SynthRNG{state: sp.seed}
	splitOn := map[string]map[int]wp11SynthCorpAction{}
	for _, a := range sp.actions {
		if a.kind == "SPLIT" {
			if splitOn[a.symbol] == nil {
				splitOn[a.symbol] = map[int]wp11SynthCorpAction{}
			}
			splitOn[a.symbol][wp11MustOracleDate(t, a.date).key()] = a
		}
	}
	w := newWP9Facts(t)
	idBySym := map[string]spec.InstrumentID{}
	barsBySym := map[string][]timeline.BarPayload{}
	var rawFacts []timeline.Fact
	for _, sym := range sp.symbols {
		board, _ := wp11BoardFromOracleMarket(sym.market)
		id := w.register(sym.code, board)
		idBySym[sym.code] = id
		key, _ := w.interner.KeyFor(id)
		facts, bars, _ := wp11SynthBuildSymbolFacts(t, rng, sp, sym, splitOn[sym.code])
		for i := range facts {
			facts[i].InstrumentKey = key
		}
		rawFacts = append(rawFacts, facts...)
		barsBySym[sym.code] = bars
	}
	for _, a := range sp.actions {
		rawFacts = append(rawFacts, wp11BuildSynthCAFact(t, w.interner, idBySym[a.symbol], a, barsBySym))
	}
	for _, tr := range sp.intraday {
		d := wp11MustOracleDate(t, tr.date)
		us := time.Date(d.y, time.Month(d.m), d.d, tr.hour, tr.minute, 0, 0, wp11KST).UnixMicro()
		if us <= d.openUs() || us >= d.closeUs() {
			t.Fatalf("intraday trigger %s %02d:%02d outside KRX session", tr.date, tr.hour, tr.minute)
		}
		key, _ := w.interner.KeyFor(idBySym[tr.symbol])
		ts := timeline.Timestamps{SourceEvent: us, SourceAvailable: us, LocalReceived: us}
		rawFacts = append(rawFacts, timeline.NewSeriesFact(ts, key, timeline.SeriesPayload{
			Date: d.timeline(), Series: wp11IntradayProbeSeries, Symbol: tr.symbol,
			Unit: timeline.UnitCOUNT, Value: wp9Px(1), AvailableTs: us,
		}))
	}
	w.facts = append(w.facts, rawFacts...)
	facts, meta := w.build(assetClass, "dev")
	return facts, meta, wp11OracleRecordsFromFacts(facts, meta.Interner)
}

func wp11BuildSynthCAFact(t testing.TB, interner spec.MutableInterner, id spec.InstrumentID, a wp11SynthCorpAction, barsBySym map[string][]timeline.BarPayload) timeline.Fact {
	t.Helper()
	d := wp11MustOracleDate(t, a.date)
	us := d.openUs()
	key, _ := interner.KeyFor(id)
	ts := timeline.Timestamps{SourceEvent: us, SourceAvailable: us, LocalReceived: us}
	var cash fixed.Int128
	if !a.zeroCash {
		cash = wp9Px(wp11SynthActionCashAmount(barsBySym, a))
	}
	var kind timeline.CorpActionKind
	switch a.kind {
	case "SPLIT":
		kind = timeline.CorpActionSplit
	case "CASH_DIVIDEND":
		kind = timeline.CorpActionCashDividend
	case "DELIST":
		kind = timeline.CorpActionDelist
	}
	return timeline.NewCorpActionFact(ts, key, timeline.CorpActionPayload{
		Kind: kind, Num: a.num, Den: a.den, CashPerShare: cash,
	})
}

func wp11SynthFactoryAndRecords(t testing.TB, sp wp11SynthSpec, assetClass spec.AssetClass) (forward.FactIteratorFactory, string, []wp11OracleRecord) {
	t.Helper()
	facts, meta, recs := wp11BuildSynthFacts(t, sp, assetClass)
	return forward.NewMemoryFactIteratorFactory(facts, meta), "dev", recs
}

func wp11WriteSynthParquet(t testing.TB, dir, manifestPath string, sp wp11SynthSpec, assetClass spec.AssetClass) string {
	t.Helper()
	facts, meta, _ := wp11BuildSynthFacts(t, sp, assetClass)
	mem := forward.NewMemoryFactIteratorFactory(facts, meta)
	it, _, err := mem.Open("dev", forward.RangeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = it.Close() }()
	wm := parquet.WriteMeta{
		Split: "dev", AssetClass: assetClass, BarInterval: "1d", Interner: meta.Interner,
	}
	if _, err := parquet.WriteDatasetStream(dir, manifestPath, wm, it); err != nil {
		t.Fatalf("write parquet synth dataset: %v", err)
	}
	return manifestPath
}

var wp11SynthOracleClosures = map[int]bool{20221230: true, 20230123: true, 20230124: true, 20230301: true}

const wp11SynthOracleHoldout = "2023-03-13"

func wp11SynthOracleSpec(t testing.TB, zeroCashFractionalSplit bool) wp11SynthSpec {
	t.Helper()
	return wp11SynthSpec{
		sessions: wp11SynthWeekdays(wp11MustOracleDate(t, "2022-12-01"), wp11MustOracleDate(t, "2023-03-17"), wp11SynthOracleClosures),
		seed:     20221201,
		minVol:   500,
		maxVol:   50_000,
		noiseBps: 250,
		symbols: []wp11SynthSymbol{
			{code: "100010", market: "KRX_KOSPI", basePx: 4_900, special: map[string]wp11SynthBarKind{"2022-12-12": wp11SynthHalted, "2022-12-20": wp11SynthVI, "2023-02-07": wp11SynthOffGrid}},
			{code: "100020", market: "KRX_KOSPI", basePx: 49_500, special: map[string]wp11SynthBarKind{"2022-12-14": wp11SynthUnverified, "2023-01-10": wp11SynthLimitUpLock}},
			{code: "100030", market: "KRX_KOSDAQ", basePx: 52_000, special: map[string]wp11SynthBarKind{"2023-01-02": wp11SynthMissing, "2023-01-03": wp11SynthMissing, "2023-01-04": wp11SynthMissing, "2023-01-05": wp11SynthMissing, "2023-01-06": wp11SynthMissing, "2023-01-09": wp11SynthMissing, "2023-01-10": wp11SynthMissing, "2023-01-11": wp11SynthMissing, "2023-01-12": wp11SynthMissing}},
			{code: "100040", market: "KRX_ETF", basePx: 2_010},
			{code: "100050", market: "KRX_KOSPI", basePx: 19_800, special: map[string]wp11SynthBarKind{"2022-12-22": wp11SynthZeroVolume}},
			{code: "100060", market: "KRX_KOSDAQ", basePx: 8_000, special: map[string]wp11SynthBarKind{"2023-02-02": wp11SynthLimitDownLock, "2023-03-06": wp11SynthDelistedBar}, lastBar: "2023-03-06"},
			{code: "100070", market: "KRX_KOSPI", basePx: 150_000},
			{code: "100080", market: "KRX_KOSPI", basePx: 30_000},
			{code: "100090", market: "KRX_KOSPI", basePx: 12_000},
			{code: "100100", market: "KRX_KOSPI", basePx: 10_000, special: map[string]wp11SynthBarKind{"2023-01-26": wp11SynthLimitUpClose}},
			{code: "100110", market: "KRX_KOSDAQ", basePx: 20_000, special: map[string]wp11SynthBarKind{"2023-02-16": wp11SynthLimitDownClose}},
			{code: "100120", market: "KRX_KOSPI", basePx: 5_000, special: map[string]wp11SynthBarKind{"2023-03-02": wp11SynthThinVolume}},
		},
		intraday: []wp11SynthIntradayTrigger{
			{symbol: "100090", date: "2022-12-15", hour: 10},
			{symbol: "100090", date: "2023-01-20", hour: 11, minute: 15},
			{symbol: "100090", date: "2023-02-09", hour: 13, minute: 30},
		},
		actions: []wp11SynthCorpAction{
			{symbol: "100040", date: "2023-01-27", kind: "CASH_DIVIDEND"},
			{symbol: "100020", date: "2023-02-14", kind: "SPLIT", num: 3, den: 7, zeroCash: zeroCashFractionalSplit},
			{symbol: "100050", date: "2023-02-18", kind: "SPLIT", num: 5, den: 1},
			{symbol: "100060", date: "2023-03-07", kind: "DELIST"},
		},
	}
}

func wp11SynthOracleProbeWindows() map[string][][2]string {
	return map[string][][2]string{
		"100010": {{"2022-12-09", "2022-12-12"}, {"2022-12-19", "2022-12-20"}, {"2023-01-02", "2023-02-06"}},
		"100020": {{"2022-12-13", "2022-12-14"}, {"2023-01-09", "2023-01-10"}, {"2023-02-01", "2023-02-24"}},
		"100030": {{"2022-12-29", "2023-01-16"}},
		"100040": {{"2023-01-16", "2023-02-03"}},
		"100050": {{"2022-12-21", "2022-12-22"}, {"2023-02-13", "2023-03-03"}},
		"100060": {{"2023-01-26", "2023-02-01"}, {"2023-02-20", "2099-01-01"}},
		"100080": {{"2022-12-20", "2022-12-27"}},
		"100090": nil,
		"100100": {{"2023-01-25", "2023-01-27"}},
		"100110": {{"2023-02-08", "2023-02-15"}},
		"100120": {{"2023-02-28", "2023-03-03"}},
	}
}

func wp11SynthOracleProbeTIFs() map[string]spec.TimeInForce {
	return map[string]spec.TimeInForce{"100100": spec.TIFMOC, "100110": spec.TIFMOC, "100120": spec.TIFDay}
}

func wp11SynthOracleFixture(t *testing.T, zeroCashFractionalSplit bool) (forward.FactIteratorFactory, string, []wp11OracleRecord, timeline.Date) {
	t.Helper()
	fac, path, recs := wp11SynthFactoryAndRecords(t, wp11SynthOracleSpec(t, zeroCashFractionalSplit), spec.AssetKRXEquity)
	return fac, path, recs, wp9Date(wp11SynthOracleHoldout)
}

func wp11SynthProbeFactory() func() runtime.Strategy {
	return func() runtime.Strategy {
		p := wp11NewOracleProbe(wp11SynthOracleProbeWindows(), nil)
		p.forceTIF = wp11SynthOracleProbeTIFs()
		return p
	}
}

func wp11StrategyFactoryForTest(t *testing.T, name string) func() runtime.Strategy {
	t.Helper()
	desc, ok := lookupStrategyByCLIKey(name)
	if !ok || desc.Factory == nil {
		t.Fatalf("unknown strategy %q", name)
	}
	return desc.Factory
}

func TestWP11EngineMatchesOracleOnSyntheticStream(t *testing.T) {
	t.Parallel()
	fac, path, recs, holdout := wp11SynthOracleFixture(t, false)
	cases := []struct {
		wp11OracleCase
		mustCancel []string
	}{
		{wp11OracleCase{name: "probe_delay1", factory: wp11SynthProbeFactory(), delay: 1}, []string{"expired", "insufficient_cash"}},
		{wp11OracleCase{name: "probe_delay2", factory: wp11SynthProbeFactory(), delay: 2}, nil},
		{wp11OracleCase{name: "probe_cap300bps", factory: wp11SynthProbeFactory(), delay: 1, partBps: 300}, []string{"insufficient_cash"}},
		{wp11OracleCase{name: "probe_cap1bps", factory: wp11SynthProbeFactory(), delay: 1, partBps: 1}, []string{"expired"}},
		{wp11OracleCase{name: "probe_cap300bps_etf_lp", factory: wp11SynthProbeFactory(), delay: 1, partBps: 300, liquidity: spec.LiquidityETFLP}, []string{"insufficient_cash"}},
		{wp11OracleCase{name: "probe_cost2x", factory: wp11SynthProbeFactory(), delay: 1, cost2x: true}, nil},
		{wp11OracleCase{name: "probe_small_cash", factory: wp11SynthProbeFactory(), delay: 1, initialKRW: 3_000_000}, nil},
		{wp11OracleCase{name: "etf_cta_cap_at_volume", factory: wp11StrategyFactoryForTest(t, "etf_cta"), delay: 1, partBps: 10000}, []string{"insufficient_cash"}},
		{wp11OracleCase{name: "etf_risk_parity_cap_at_volume", factory: wp11StrategyFactoryForTest(t, "etf_risk_parity"), delay: 1, partBps: 10000}, []string{"insufficient_cash"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := wp11RunOracleCase(t, fac, path, recs, holdout, c.wp11OracleCase, nil)
			wp11ReportOracleDiffs(t, c.name, out)
			if out.fills == 0 {
				t.Fatalf("%s: synthetic run executed zero fills", c.name)
			}
			wp11AssertFillsWithinParticipationCap(t, c.name, c.partBps, out)
			if c.partBps > 0 {
				wp11AssertCapBinds(t, c.name, c.partBps, out)
			}
			for _, want := range c.mustCancel {
				if out.cancelReasons[want] == 0 {
					t.Errorf("%s: missing expected cancel path %q (seen %v)", c.name, want, out.cancelReasons)
				}
			}
			t.Logf("%s: fills=%d cancels=%v", c.name, out.fills, out.cancelReasons)
		})
	}
}

func TestWP11SyntheticOracleStreamCoversRiskPaths(t *testing.T) {
	t.Parallel()
	fac, path, recs, holdout := wp11SynthOracleFixture(t, false)
	rf := forward.RangeFilter{MaxAvailUs: wp9KRXCal().SessionOpenMicros(holdout) - 1}
	src, meta, err := fac.Open(path, rf)
	if err != nil {
		t.Fatal(err)
	}
	tel := newWP11Telemetry()
	cfg, p := wp11OracleCaseConfig(t, meta.Interner, tel, holdout, wp11OracleCase{name: "probe", factory: wp11SynthProbeFactory(), delay: 1})
	rec := &wp11DecisionRecordingStrategy{inner: wp11SynthProbeFactory()()}
	if _, err := runtime.Run(t.Context(), cfg, src, rec); err != nil {
		t.Fatal(err)
	}
	or, err := wp11OracleRun(recs, rec.decisions, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"limit_up_lock", "limit_down_lock"} {
		if or.closingAuctionLocks[want] == 0 {
			t.Errorf("no MOC order met %s close (%v)", want, or.closingAuctionLocks)
		}
	}
	if or.dividends.Sign() <= 0 {
		t.Errorf("synthetic stream no longer pays a dividend on a held position")
	}
	if or.positions["100060"] != nil {
		t.Errorf("DELIST on held 100060 did not liquidate oracle position")
	}
	nextSessionFills := 0
	for _, f := range or.fills {
		submitDay := wp11OracleKSTDate(f.submitUs)
		if f.submitUs > submitDay.openUs() && f.submitUs < submitDay.closeUs() && f.date >= submitDay.iso() {
			nextSessionFills++
		}
	}
	if nextSessionFills == 0 {
		t.Errorf("no order decided intraday filled on bar stream")
	}
	_ = filepath.Join("", "")
}

func TestWP11OracleDetectsPerturbedCostModel(t *testing.T) {
	t.Parallel()
	fac, path, recs, holdout := wp11SynthOracleFixture(t, false)
	base := wp11OracleCase{name: "probe", factory: wp11SynthProbeFactory(), delay: 1}
	for name, mutate := range map[string]func(*wp11OracleParams){
		"slippage+1bps":      func(p *wp11OracleParams) { p.slipBps++ },
		"sellfee+1bps":       func(p *wp11OracleParams) { p.sellFeeBps++ },
		"idle_rate+1bp":      func(p *wp11OracleParams) { p.rateBps++ },
		"delay+1":            func(p *wp11OracleParams) { p.delay++ },
		"moc_fills_at_limit": func(p *wp11OracleParams) { p.skipClosingAuctionLock = true },
		"cap0_above_volume":  func(p *wp11OracleParams) { p.zeroCapUnbounded = true },
	} {
		out := wp11RunOracleCase(t, fac, path, recs, holdout, base, mutate)
		if len(out.diffs) == 0 {
			t.Errorf("oracle perturbed by %s still reports zero diffs", name)
		}
	}
}

func TestWP11EngineAndOracleAgreeOnZeroCashFractionalSplit(t *testing.T) {
	t.Parallel()
	fac, path, recs, holdout := wp11SynthOracleFixture(t, true)
	out := wp11RunOracleCase(t, fac, path, recs, holdout, wp11OracleCase{name: "probe_zero_cil", factory: wp11SynthProbeFactory(), delay: 1}, nil)
	wp11ReportOracleDiffs(t, "probe_zero_cil", out)
	if out.fills == 0 {
		t.Fatalf("expected non-zero fills for probe_zero_cil")
	}
}

func TestWP11OracleClosingAuctionLockFollowsKRXPriceLimits(t *testing.T) {
	t.Parallel()
	won := func(v int64) *big.Int { return wp11Mul(wp11Int(v), wp11Int(wp11Scale)) }
	d := wp11MustOracleDate(t, "2024-06-13")
	for _, c := range []struct {
		name                string
		market              string
		prev, high, low, cl int64
		buy                 bool
		want                string
	}{
		{"buy at limit-up 36050*1.3 floored to 50", "KRX_KOSPI", 36050, 46850, 40000, 46850, true, "limit_up_lock"},
		{"buy one tick below limit-up", "KRX_KOSPI", 36050, 46850, 40000, 46800, true, ""},
		{"sell at limit-down 5760-1720", "KRX_KOSPI", 5760, 5000, 4040, 4040, false, "limit_down_lock"},
		{"sell one tick above limit-down", "KRX_KOSPI", 5760, 5000, 4040, 4045, false, ""},
		{"sell at limit-down 2010-600", "KRX_KOSDAQ", 2010, 1500, 1410, 1410, false, "limit_down_lock"},
		{"ETF buy at limit-up", "KRX_ETF", 10000, 13000, 12000, 13000, true, "limit_up_lock"},
		{"buy at high without previous close", "KRX_KOSPI", 0, 13000, 12000, 13000, true, "missing_prev_close"},
		{"buy below high without previous close", "KRX_KOSPI", 0, 13000, 12000, 12500, true, ""},
		{"sell at low without previous close", "KRX_KOSPI", 0, 13000, 12000, 12000, false, "missing_prev_close"},
		{"non-KRX market", "US", 10000, 13000, 12000, 13000, true, ""},
	} {
		br := &wp11OracleBar{prevClose: won(c.prev), high: won(c.high), low: won(c.low), close: won(c.cl)}
		if got := wp11OracleClosingAuctionLock(br, c.market, d, c.buy); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestWP11OracleCalendarSearchIsBounded(t *testing.T) {
	t.Parallel()
	cal := wp9KRXCal()
	if got := cal.AddTradingDays(wp9Date("2022-12-29"), 1); got.ISO() != "2023-01-02" {
		t.Fatalf("T+1 from 2022-12-29 = %s, want 2023-01-02", got.ISO())
	}
	_ = strings.TrimSpace("")
}

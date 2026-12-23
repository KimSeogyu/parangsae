package main

import (
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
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

func wp11SynthWonString(v int64) string { return strconv.FormatInt(v, 10) }

func wp11SynthBarRecord(sym wp11SynthSymbol, d wp11OracleDate, o, h, l, c, prev, vol int64, halted, delisted, verified, vi bool) wp11JSONRecord {
	us := d.closeUs()
	return wp11JSONRecord{
		Kind: "bar", Date: d.iso(), EventTs: us, AvailableTs: us, ReceivedTs: us, Symbol: sym.code, Market: sym.market,
		Bar: &wp11JSONBar{
			RawOpen: wp11SynthWonString(o), RawHigh: wp11SynthWonString(h), RawLow: wp11SynthWonString(l), RawClose: wp11SynthWonString(c),
			PrevClose: wp11SynthWonString(prev), Volume: wp11SynthWonString(vol),
			IsHalted: halted, IsDelisted: delisted, VerifiedRaw: verified, IsVITriggered: vi,
		},
	}
}

func wp11BuildSynthRecords(t testing.TB, spec wp11SynthSpec) []wp11JSONRecord {
	t.Helper()
	rng := &wp11SynthRNG{state: spec.seed}
	splitOn := map[string]map[int]wp11SynthCorpAction{}
	for _, a := range spec.actions {
		if a.kind != "SPLIT" {
			continue
		}
		if splitOn[a.symbol] == nil {
			splitOn[a.symbol] = map[int]wp11SynthCorpAction{}
		}
		splitOn[a.symbol][wp11MustOracleDate(t, a.date).key()] = a
	}
	var recs []wp11JSONRecord
	for _, sym := range spec.symbols {
		px := sym.basePx
		prev := int64(0)
		var pendingSplit *wp11SynthCorpAction
		var splitKeys []int
		for k := range splitOn[sym.code] {
			splitKeys = append(splitKeys, k)
		}
		sort.Ints(splitKeys)
		for _, d := range spec.sessions {
			if sym.lastBar != "" && d.key() > wp11MustOracleDate(t, sym.lastBar).key() {
				break
			}
			for len(splitKeys) > 0 && splitKeys[0] <= d.key() {
				a := splitOn[sym.code][splitKeys[0]]
				pendingSplit = &a
				splitKeys = splitKeys[1:]
			}
			if pendingSplit != nil {
				px = px * pendingSplit.den / pendingSplit.num
				if prev > 0 {
					prev = wp11SynthSnapDown(prev*pendingSplit.den/pendingSplit.num, sym.market, d)
				}
				pendingSplit = nil
			}
			kind := sym.special[d.iso()]
			if kind == wp11SynthMissing {
				continue
			}
			drift := spec.driftBps + rng.between(-spec.noiseBps, spec.noiseBps)
			gap := rng.between(-60, 60)
			vol := rng.between(spec.minVol, spec.maxVol)
			wick := rng.between(0, 3)
			o := wp11SynthSnapDown(px*(10000+gap)/10000, sym.market, d)
			c := wp11SynthSnapDown(px*(10000+drift)/10000, sym.market, d)
			hi := wp11SynthSnapUp(max(o, c)+wick*wp11OracleTickWon(max(o, c), sym.market, d), sym.market, d)
			lo := wp11SynthSnapDown(min(o, c)-wick*wp11OracleTickWon(min(o, c), sym.market, d), sym.market, d)
			if prev == 0 {
				prev = o
			}
			halted, delisted, verified, vi := false, false, true, false
			switch kind {
			case wp11SynthHalted:
				o, hi, lo, c, vol, halted, verified = prev, prev, prev, prev, 0, true, false
			case wp11SynthVI:
				vi = true
			case wp11SynthUnverified:
				verified = false
			case wp11SynthOffGrid:
				c++
				hi = max(hi, c)
			case wp11SynthLimitUpLock:
				c = wp11SynthSnapDown(prev*13000/10000, sym.market, d)
				o, hi, lo = c, c, c
			case wp11SynthLimitDownLock:
				c = wp11SynthSnapUp(prev*7000/10000+1, sym.market, d)
				o, hi, lo = c, c, c
			case wp11SynthLimitUpClose:
				c = wp11SynthSnapDown(prev*13000/10000, sym.market, d)
				o = wp11SynthSnapDown(prev*10100/10000, sym.market, d)
				hi, lo = c, o
			case wp11SynthLimitDownClose:
				tick := wp11OracleTickWon(prev, sym.market, d)
				c = prev - prev*3000/10000/tick*tick
				o = wp11SynthSnapDown(prev*9900/10000, sym.market, d)
				hi, lo = o, c
			case wp11SynthThinVolume:
				vol = 40
			case wp11SynthZeroVolume:
				vol = 0
			case wp11SynthDelistedBar:
				delisted, verified = true, false
			}
			recs = append(recs, wp11SynthBarRecord(sym, d, o, hi, lo, c, prev, vol, halted, delisted, verified, vi))
			px, prev = c, c
		}
	}
	for _, a := range spec.actions {
		d := wp11MustOracleDate(t, a.date)
		us := d.openUs()
		ca := &wp11JSONCorpAction{ActionKind: a.kind, Num: a.num, Den: a.den}
		market := ""
		cash := int64(0)
		for _, sym := range spec.symbols {
			if sym.code != a.symbol {
				continue
			}
			market = sym.market
			cash = wp11SynthActionCash(recs, a)
		}
		if !a.zeroCash {
			ca.CashPerShare = wp11SynthWonString(cash)
		}
		recs = append(recs, wp11JSONRecord{Kind: "corp_action", Date: d.iso(), EventTs: us, AvailableTs: us, ReceivedTs: us, Symbol: a.symbol, Market: market, CorpAction: ca})
	}
	for _, tr := range spec.intraday {
		d := wp11MustOracleDate(t, tr.date)
		us := time.Date(d.y, time.Month(d.m), d.d, tr.hour, tr.minute, 0, 0, wp11KST).UnixMicro()
		if us <= d.openUs() || us >= d.closeUs() {
			t.Fatalf("intraday trigger %s %02d:%02d is outside the KRX session", tr.date, tr.hour, tr.minute)
		}
		market := ""
		for _, sym := range spec.symbols {
			if sym.code == tr.symbol {
				market = sym.market
			}
		}
		recs = append(recs, wp11JSONRecord{Kind: "series", Date: d.iso(), EventTs: us, AvailableTs: us, ReceivedTs: us, Symbol: tr.symbol, Market: market, Series: &wp11JSONSeries{Series: wp11IntradayProbeSeries, Unit: "COUNT", Value: 1}})
	}
	sort.SliceStable(recs, func(i, j int) bool {
		if recs[i].AvailableTs != recs[j].AvailableTs {
			return recs[i].AvailableTs < recs[j].AvailableTs
		}
		if recs[i].Kind != recs[j].Kind {
			return recs[i].Kind == "corp_action"
		}
		return recs[i].Symbol < recs[j].Symbol
	})
	return recs
}

func wp11SynthActionCash(recs []wp11JSONRecord, a wp11SynthCorpAction) int64 {
	last := int64(0)
	for _, r := range recs {
		if r.Kind != "bar" || r.Symbol != a.symbol || r.Date >= a.date {
			continue
		}
		v, err := strconv.ParseInt(r.Bar.RawClose, 10, 64)
		if err == nil {
			last = v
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

func wp11WriteSynthStream(t testing.TB, dir, name string, recs []wp11JSONRecord) string {
	t.Helper()
	var buf []byte
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		buf = append(append(buf, line...), '\n')
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func wp11LoadEngineStream(t testing.TB, path string) *timeline.Stream {
	t.Helper()
	s, _, err := LoadStreamJSONL(path)
	if err != nil {
		t.Fatalf("load stream %s: %v", path, err)
	}
	return s
}

func wp11LoadOracleRecords(t testing.TB, path string) []wp11OracleRecord {
	t.Helper()
	recs, err := wp11ReadOracleRecords(path)
	if err != nil {
		t.Fatalf("read oracle records %s: %v", path, err)
	}
	return recs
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

func wp11SynthOracleProbeTIFs() map[string]execution.TimeInForce {
	return map[string]execution.TimeInForce{"100100": execution.TIFMOC, "100110": execution.TIFMOC, "100120": execution.TIFDay}
}

func wp11SynthOracleFixture(t *testing.T, zeroCashFractionalSplit bool) (*timeline.Stream, []wp11OracleRecord, wp11OracleCalendar, timeline.Date) {
	t.Helper()
	recs := wp11BuildSynthRecords(t, wp11SynthOracleSpec(t, zeroCashFractionalSplit))
	path := wp11WriteSynthStream(t, t.TempDir(), "synthetic.jsonl", recs)
	oracleRecs := wp11LoadOracleRecords(t, path)
	holdout, err := timeline.ParseDate(wp11SynthOracleHoldout)
	if err != nil {
		t.Fatal(err)
	}
	return wp11LoadEngineStream(t, path), oracleRecs, wp11NewOracleCalendar(nil, oracleRecs), holdout
}

func wp11SynthProbeFactory() func() engine.Strategy {
	return func() engine.Strategy {
		p := wp11NewOracleProbe(wp11SynthOracleProbeWindows(), nil)
		p.forceTIF = wp11SynthOracleProbeTIFs()
		return p
	}
}

func wp11StrategyFactoryForTest(t *testing.T, name string) func() engine.Strategy {
	t.Helper()
	f, err := resolveStrategyFactory(name)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestWP11EngineMatchesOracleOnSyntheticStream(t *testing.T) {
	t.Parallel()
	stream, recs, cal, holdout := wp11SynthOracleFixture(t, false)
	cases := []struct {
		wp11OracleCase
		mustReject []string
	}{
		{wp11OracleCase{name: "probe_delay1", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1}, []string{"halted", "limit_up_lock", "partial_fill_participation_cap"}},
		{wp11OracleCase{name: "probe_delay2", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 2}, nil},
		{wp11OracleCase{name: "probe_cap300bps", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1, partBps: 300}, []string{"partial_fill_participation_cap"}},
		{wp11OracleCase{name: "probe_cap1bps", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1, partBps: 1}, []string{"participation_cap_exceeded", "expired_gtc_ttl"}},
		{wp11OracleCase{name: "probe_cap300bps_etf_lp", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1, partBps: 300, liquidity: instrument.LiquidityETFLP}, []string{"partial_fill_participation_cap"}},
		{wp11OracleCase{name: "probe_cost2x", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1, cost2x: true}, nil},
		{wp11OracleCase{name: "probe_small_cash", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1, initialKRW: 3_000_000}, []string{"insufficient_cash"}},
		{wp11OracleCase{name: "etf_cta_cap_at_volume", factory: wp11StrategyFactoryForTest(t, "etf_cta"), costMarket: instrument.MarketKRXETF, delay: 1, partBps: 10000}, []string{"partial_fill_participation_cap"}},
		{wp11OracleCase{name: "etf_risk_parity_cap_at_volume", factory: wp11StrategyFactoryForTest(t, "etf_risk_parity"), costMarket: instrument.MarketKRXETF, delay: 1, partBps: 10000}, []string{"partial_fill_participation_cap"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := wp11RunOracleCase(t, stream, recs, cal, holdout, c.wp11OracleCase, nil)
			wp11ReportOracleDiffs(t, c.name, out)
			if out.abort != "" {
				t.Fatalf("%s: unexpected abort: %s", c.name, out.abort)
			}
			if out.fills == 0 {
				t.Fatalf("%s: synthetic run executed zero fills; the differential would be vacuous", c.name)
			}
			wp11AssertFillsWithinParticipationCap(t, c.name, c.partBps, out)
			if c.partBps > 0 {
				wp11AssertCapBinds(t, c.name, c.partBps, out)
			}
			for _, want := range c.mustReject {
				if out.rejectReasons[want] == 0 {
					t.Errorf("%s: synthetic run no longer exercises reject path %q (seen %v)", c.name, want, out.rejectReasons)
				}
			}
			t.Logf("%s: fills=%d rejects=%v", c.name, out.fills, out.rejectReasons)
		})
	}
}

func TestWP11SyntheticOracleStreamCoversRiskPaths(t *testing.T) {
	t.Parallel()
	stream, recs, cal, holdout := wp11SynthOracleFixture(t, false)
	cfg, p := wp11OracleCaseConfig(t, holdout, wp11OracleCase{name: "probe", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1})
	rec := &wp11DecisionRecordingStrategy{inner: wp11SynthProbeFactory()()}
	if _, err := engine.Run(stream, rec, cfg); err != nil {
		t.Fatal(err)
	}
	or, err := wp11OracleRun(recs, rec.decisions, cal, p)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range or.rejects {
		seen[r.reason] = true
	}
	for _, want := range []string{"halted", "vi_halt", "unverified_raw_price", "tick_grid_distorted", "limit_up_lock", "limit_down_lock", "expired_missing_bar"} {
		if !seen[want] {
			t.Errorf("synthetic stream no longer exercises reject path %q (seen %v)", want, seen)
		}
	}
	for _, want := range []string{"limit_up_lock", "limit_down_lock"} {
		if or.closingAuctionLocks[want] == 0 {
			t.Errorf("no MOC order met a %s close on a bar that still traded below or above the limit (closing-auction locks %v); decision 6 is only tested on fully locked bars", want, or.closingAuctionLocks)
		}
	}
	if or.dividends.Sign() <= 0 {
		t.Errorf("synthetic stream no longer pays a dividend on a held position")
	}
	crossYearSettle := false
	for _, f := range or.fills {
		if !f.buy && f.date < "2023-01-01" && f.settle >= "2023-01-01" {
			crossYearSettle = true
		}
	}
	if !crossYearSettle {
		t.Errorf("synthetic stream no longer settles a 2022 sell in 2023")
	}
	if or.positions["100060"] != nil {
		t.Errorf("DELIST on held 100060 did not liquidate the oracle position")
	}
	if len(or.sameSessionBarSkips) == 0 {
		t.Errorf("no queued order ever skipped a bar whose session opened before the order was submitted; the fill-bar causality rule is untested")
	}
	nextSessionFills := 0
	for _, f := range or.fills {
		submitDay := wp11OracleKSTDate(f.submitUs)
		if f.submitUs > submitDay.openUs() && f.submitUs < submitDay.closeUs() && f.date > submitDay.iso() {
			nextSessionFills++
		}
	}
	if nextSessionFills == 0 {
		t.Errorf("no order decided during a KRX session filled on a later session; the intraday decision path is untested")
	}
}

func TestWP11OracleDetectsPerturbedCostModel(t *testing.T) {
	t.Parallel()
	stream, recs, cal, holdout := wp11SynthOracleFixture(t, false)
	base := wp11OracleCase{name: "probe", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1}
	for name, mutate := range map[string]func(*wp11OracleParams){
		"slippage+1bps":       func(p *wp11OracleParams) { p.slipBps++ },
		"sellfee+1bps":        func(p *wp11OracleParams) { p.sellFeeBps++ },
		"idle_rate+1bp":       func(p *wp11OracleParams) { p.rateBps++ },
		"delay+1":             func(p *wp11OracleParams) { p.delay++ },
		"submit_session_fill": func(p *wp11OracleParams) { p.allowSubmitSessionFill = true },
		"moc_fills_at_limit":  func(p *wp11OracleParams) { p.skipClosingAuctionLock = true },
		"cap0_above_volume":   func(p *wp11OracleParams) { p.zeroCapUnbounded = true },
	} {
		out := wp11RunOracleCase(t, stream, recs, cal, holdout, base, mutate)
		if len(out.diffs) == 0 {
			t.Errorf("oracle perturbed by %s still reports zero diffs; the differential has no teeth", name)
		}
	}
}

func TestWP11EngineAndOracleAgreeOnZeroCashFractionalSplitAbort(t *testing.T) {
	t.Parallel()
	stream, recs, cal, holdout := wp11SynthOracleFixture(t, true)
	out := wp11RunOracleCase(t, stream, recs, cal, holdout, wp11OracleCase{name: "probe_zero_cil", factory: wp11SynthProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1}, nil)
	wp11ReportOracleDiffs(t, "probe_zero_cil", out)
	if out.abort == "" {
		t.Fatalf("a fractional SPLIT with zero cash_per_share on a held position must abort both the engine and the oracle")
	}
	if want := "fractional SPLIT 3:7 of held 100020"; !strings.Contains(out.abort, want) {
		t.Errorf("abort reason %q does not name %q", out.abort, want)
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
	cal := wp11OracleCalendar{20230102: true}
	if _, ok := cal.addTradingDays(wp11MustOracleDate(t, "2023-01-02"), 2); ok {
		t.Fatal("T+2 past the end of the calendar must fail instead of looping")
	}
	d, ok := cal.addTradingDays(wp11MustOracleDate(t, "2022-12-29"), 1)
	if !ok || d.iso() != "2023-01-02" {
		t.Fatalf("T+1 from 2022-12-29 = %v/%v, want 2023-01-02", d.iso(), ok)
	}
}

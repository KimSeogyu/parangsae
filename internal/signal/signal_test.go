package signal

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type mockFloatOp struct {
	ready   bool
	specStr string
	entries []floatEntry
	availUs int64
	err     error
}

func (m *mockFloatOp) Step(ev timeline.Causal[timeline.Fact], _ spec.InstrumentInterner) error {
	m.availUs = ev.AvailableTs()
	return nil
}

func (m *mockFloatOp) Ready() bool { return m.ready }

func (m *mockFloatOp) QuantizedValue(availUs int64, mode fixed.RoundMode) (timeline.Causal[QuantizedVector], error) {
	if !m.ready {
		return timeline.Causal[QuantizedVector]{}, ErrNotReady
	}
	if m.err != nil {
		return timeline.Causal[QuantizedVector]{}, fmtError(m.err)
	}
	return sealQuantized(availUs, m.entries, mode)
}

func (m *mockFloatOp) CanonicalSpec() string { return m.specStr }
func (m *mockFloatOp) Snapshot() ([]byte, error) {
	return []byte(`{"mock":true}`), nil
}
func (m *mockFloatOp) Restore([]byte) error { return nil }

func fmtError(err error) error { return err }

type mockNonFloatOp struct {
	ready bool
	val   fixed.Int128
	id    spec.InstrumentID
	key   uint32
}

func (m *mockNonFloatOp) Step(timeline.Causal[timeline.Fact], spec.InstrumentInterner) error {
	return nil
}
func (m *mockNonFloatOp) Ready() bool { return m.ready }
func (m *mockNonFloatOp) QuantizedValue(availUs int64, _ fixed.RoundMode) (timeline.Causal[QuantizedVector], error) {
	if !m.ready {
		return timeline.Causal[QuantizedVector]{}, ErrNotReady
	}
	return timeline.SealDerived(availUs, newQuantizedVector([]quantizedEntry{{m.key, m.id, m.val}})), nil
}
func (m *mockNonFloatOp) CanonicalSpec() string     { return "bad-non-json" }
func (m *mockNonFloatOp) Snapshot() ([]byte, error) { return []byte("ok"), nil }
func (m *mockNonFloatOp) Restore([]byte) error      { return nil }

func mustInt128(t *testing.T, s string) fixed.Int128 {
	t.Helper()
	v, err := fixed.ParseInt128(s)
	if err != nil {
		t.Fatalf("ParseInt128(%q): %v", s, err)
	}
	return v
}

func makeBarCausal(availUs int64, key uint32, closeStr string, flags uint16) timeline.Causal[timeline.Fact] {
	c, _ := fixed.ParseInt128(closeStr)
	ts := timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: availUs, IngestSeq: 1}
	f := timeline.NewBarFact(ts, key, timeline.BarPayload{Open: c, High: c, Low: c, Close: c, Volume: fixed.ScaleInt128, Flags: flags})
	return timeline.SealFact(availUs, f)
}

func makeFundingCausal(availUs int64, key uint32, rateStr string, settled bool) timeline.Causal[timeline.Fact] {
	r, _ := fixed.ParseInt128(rateStr)
	ts := timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: availUs, IngestSeq: 1}
	var f timeline.Fact
	if settled {
		f = timeline.NewSettledFundingRateFact(ts, key, r, timeline.ControlMeta{})
	} else {
		f = timeline.NewFundingRateFact(ts, key, r, fixed.Int128{})
	}
	return timeline.SealFact(availUs, f)
}

func makeStatusCausal(availUs int64, key uint32, st uint8) timeline.Causal[timeline.Fact] {
	ts := timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: availUs, IngestSeq: 1}
	return timeline.SealFact(availUs, timeline.NewUniverseStatusFact(ts, key, st))
}

func makeSeriesCausal(availUs int64, name, valStr string) timeline.Causal[timeline.Fact] {
	v, _ := fixed.ParseInt128(valStr)
	ts := timeline.Timestamps{SourceEvent: availUs, SourceAvailable: availUs, LocalReceived: availUs, IngestSeq: 1}
	p := timeline.SeriesPayload{
		Date: timeline.MakeDate(2026, 1, 2), Series: name, Unit: timeline.UnitINDEX,
		Value: v, AvailableTs: availUs,
	}
	return timeline.SealFact(availUs, timeline.NewSeriesFact(ts, 0, p))
}

func baseRegimeCfg(eq spec.InstrumentID) Regime4AxisConfig {
	return Regime4AxisConfig{
		MinDwellDays:             3,
		HamiltonP00Bps:           fixed.MustBps(9850),
		HamiltonP11Bps:           fixed.MustBps(9400),
		HamiltonLowSigmaMultBps:  fixed.NewSignedBps(8000),
		HamiltonHighSigmaMultBps: fixed.NewSignedBps(24000),
		HamiltonInitialSigmaBps:  fixed.MustBps(85),
		HamiltonSigmaFloorBps:    fixed.MustBps(60),
		HamiltonSigmaCeilingBps:  fixed.MustBps(140),
		HamiltonBaselineWindow:   252,
		RVShortWindow:            5,
		RVLongWindow:             20,
		ERShortWindow:            5,
		ERLongWindow:             10,
		DrawdownWindow:           20,
		CorrWindow:               10,
		InflationCorrBps:         fixed.NewSignedBps(2000),
		RiskOffBTCStockBps:       fixed.NewSignedBps(4500),
		CarryRichAPRBps:          fixed.NewSignedBps(1200),
		CarryNeutralFloorAPRBps:  fixed.NewSignedBps(500),
		EquityID:                 eq,
	}
}

func TestConfigValidationErrors(t *testing.T) {
	sma, err := NewSMA(3)
	if err != nil {
		t.Fatalf("NewSMA: %v", err)
	}
	if _, err := NewSMA(0); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for SMA(0), got %v", err)
	}
	if _, err := NewEMA(-1); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for EMA(-1), got %v", err)
	}
	if _, err := NewVol(0, 252); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for Vol(0,252), got %v", err)
	}
	if _, err := NewVol(5, 0); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for Vol(5,0), got %v", err)
	}
	if _, err := NewFundingCarry(3, 1095, 0); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for zero maxAge, got %v", err)
	}
	if _, err := NewCSRank(nil, time.Hour); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for nil src, got %v", err)
	}
	if _, err := NewCSZScore(sma, 0); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for zero maxAge, got %v", err)
	}
	if _, err := NewWinsorize(sma, fixed.MustBps(5000), time.Hour); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for limitBps 5000, got %v", err)
	}
	vtCfg := VolTargetConfig{TargetVolBps: fixed.NewSignedBps(1000), MaxWeightBps: fixed.NewSignedBps(2500), MaxGrossBps: fixed.NewSignedBps(20000), MaxAge: time.Hour}
	if _, err := NewVolTargetWeights(sma, sma, vtCfg); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for src == volOp, got %v", err)
	}
	vtBad := vtCfg
	vtBad.TargetVolBps = fixed.NewSignedBps(0)
	if _, err := NewVolTargetWeights(sma, &mockFloatOp{}, vtBad); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for zero TargetVolBps, got %v", err)
	}
	if _, err := NewVolTargetWeights(sma, nil, vtCfg); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for nil volOp, got %v", err)
	}
	vtBadMax := vtCfg
	vtBadMax.MaxWeightBps = fixed.NewSignedBps(-1)
	if _, err := NewVolTargetWeights(sma, &mockFloatOp{}, vtBadMax); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for negative MaxWeightBps, got %v", err)
	}
	vtBadGross := vtCfg
	vtBadGross.MaxGrossBps = fixed.NewSignedBps(-1)
	if _, err := NewVolTargetWeights(sma, &mockFloatOp{}, vtBadGross); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for negative MaxGrossBps, got %v", err)
	}

	eq := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "SPY"}
	bad := baseRegimeCfg(spec.InstrumentID{})
	if _, err := NewRegime4Axis(bad); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for zero EquityID, got %v", err)
	}
	bad = baseRegimeCfg(eq)
	bad.MinDwellDays = -1
	if _, err := NewRegime4Axis(bad); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for MinDwellDays < 0, got %v", err)
	}
	bad = baseRegimeCfg(eq)
	bad.HamiltonP00Bps, bad.HamiltonP11Bps = fixed.BpsFull, fixed.BpsFull
	if _, err := NewRegime4Axis(bad); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for p00==1&&p11==1, got %v", err)
	}
	bad = baseRegimeCfg(eq)
	bad.FundingIDs = []spec.InstrumentID{{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}}
	if _, err := NewRegime4Axis(bad); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for FundingPeriodsPerYear <= 0, got %v", err)
	}
	bad = baseRegimeCfg(eq)
	bad.HamiltonSigmaFloorBps, bad.HamiltonSigmaCeilingBps = fixed.MustBps(200), fixed.MustBps(100)
	if _, err := NewRegime4Axis(bad); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig for floor > ceiling, got %v", err)
	}
}

func TestSMATimeSeriesAndIdempotentDedup(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	aapl := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "AAPL"}
	msft := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "MSFT"}
	kAAPL := interner.Intern(aapl, spec.BoardUS)
	kMSFT := interner.Intern(msft, spec.BoardUS)

	op, err := NewSMA(3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := op.QuantizedValue(100, fixed.RoundTrunc); !errors.Is(err, ErrNotReady) {
		t.Fatalf("want ErrNotReady, got %v", err)
	}

	bar := makeBarCausal(1000, kAAPL, "10", 0)
	if err := op.Step(bar, interner); err != nil {
		t.Fatal(err)
	}
	if err := op.Step(bar, interner); err != nil {
		t.Fatal(err)
	}
	if op.Ready() {
		t.Fatal("expected not ready after 1 unique bar (duplicate skipped)")
	}
	if err := op.Step(makeBarCausal(2000, kAAPL, "20", 0), interner); err != nil {
		t.Fatal(err)
	}
	if err := op.Step(makeBarCausal(3000, kAAPL, "31", 0), interner); err != nil {
		t.Fatal(err)
	}
	if err := op.Step(makeBarCausal(3000, kMSFT, "100", 0), interner); err != nil {
		t.Fatal(err)
	}

	if !op.Ready() {
		t.Fatal("expected Ready after 3 bars on AAPL")
	}
	if _, err := op.QuantizedValue(3000, fixed.RoundMode(99)); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig on invalid RoundMode, got %v", err)
	}

	cFloor, err := op.QuantizedValue(3000, fixed.RoundFloor)
	if err != nil {
		t.Fatal(err)
	}
	cCeil, err := op.QuantizedValue(3000, fixed.RoundCeil)
	if err != nil {
		t.Fatal(err)
	}
	vFloor, ok := cFloor.Value().Get(aapl)
	if !ok {
		t.Fatal("missing AAPL in QuantizedVector")
	}
	vCeil, _ := cCeil.Value().Get(aapl)
	if vFloor.Cmp(mustInt128(t, "20.333333333333")) != 0 {
		t.Fatalf("SMA floor got %s, want 20.333333333333", vFloor)
	}
	if vCeil.Cmp(mustInt128(t, "20.333333333334")) != 0 {
		t.Fatalf("SMA ceil got %s, want 20.333333333334", vCeil)
	}
	if _, ok := cFloor.Value().Get(msft); ok {
		t.Fatal("MSFT should not be emitted with only 1 bar")
	}
	if keys := cFloor.Value().Keys(); len(keys) != 1 || keys[0] != aapl {
		t.Fatalf("unexpected Keys: %v", keys)
	}
	var count int
	cFloor.Value().Range(func(k uint32, id spec.InstrumentID, _ fixed.Int128) bool {
		if k != kAAPL || id != aapl {
			t.Fatalf("unexpected entry (%d, %s)", k, id)
		}
		count++
		return false
	})
	if count != 1 {
		t.Fatalf("Range count = %d, want 1", count)
	}
}

func TestEMATimeSeries(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	id := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "SPY"}
	k := interner.Intern(id, spec.BoardUS)

	op, err := NewEMA(3)
	if err != nil {
		t.Fatal(err)
	}
	for i, px := range []string{"10", "20", "30", "40"} {
		if err := op.Step(makeBarCausal(int64((i+1)*1000), k, px, 0), interner); err != nil {
			t.Fatal(err)
		}
	}
	c, err := op.QuantizedValue(4000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := c.Value().Get(id)
	if got.Cmp(mustInt128(t, "30")) != 0 {
		t.Fatalf("EMA(3) on [10,20,30,40] got %s, want 30", got)
	}
}

func TestVolTimeSeriesAndErrors(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	id := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "SPY"}
	k := interner.Intern(id, spec.BoardUS)

	op, err := NewVol(2, 252)
	if err != nil {
		t.Fatal(err)
	}
	if err := op.Step(makeBarCausal(1000, k, "100", 0), interner); err != nil {
		t.Fatal(err)
	}
	if err := op.Step(makeBarCausal(2000, k, "110", 0), interner); err != nil {
		t.Fatal(err)
	}
	if op.Ready() {
		t.Fatal("Vol(2) should not be ready after 2 bars (only 1 return)")
	}
	if err := op.Step(makeBarCausal(3000, k, "99", 0), interner); err != nil {
		t.Fatal(err)
	}
	if !op.Ready() {
		t.Fatal("Vol(2) should be ready after 3 bars")
	}
	c, err := op.QuantizedValue(3000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := c.Value().Get(id)
	fGot, err := int128ToFloat64(got)
	if err != nil {
		t.Fatal(err)
	}
	want := math.Sqrt(0.02) * math.Sqrt(252.0)
	if math.Abs(fGot-want) > 1e-9 {
		t.Fatalf("Vol got %v, want %v", fGot, want)
	}

	if err := op.Step(makeBarCausal(4000, k, "0", 0), interner); err != nil {
		t.Fatal(err)
	}
	if err := op.Step(makeBarCausal(5000, k, "100", 0), interner); !errors.Is(err, ErrNonFiniteInput) {
		t.Fatalf("want ErrNonFiniteInput on zero prevClose, got %v", err)
	}
}

func TestFundingCarryAndMaxAge(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	btc := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	k := interner.Intern(btc, spec.BoardPERP)

	op, err := NewFundingCarry(2, 1095, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := op.Step(makeFundingCausal(1_000_000, k, "0.0001", false), interner); err != nil {
		t.Fatal(err)
	}
	if err := op.Step(makeFundingCausal(1_500_000, k, "-5000", true), interner); err != nil {
		t.Fatal(err)
	}
	if err := op.Step(makeFundingCausal(2_000_000, k, "0.0003", false), interner); err != nil {
		t.Fatal(err)
	}
	ts := timeline.Timestamps{SourceEvent: 20_000_000, SourceAvailable: 20_000_000, LocalReceived: 20_000_000, IngestSeq: 9}
	tick := timeline.NewTradeTickFact(ts, k, timeline.TradeTickPayload{Price: fixed.ScaleInt128, Qty: fixed.ScaleInt128})
	if err := op.Step(timeline.SealFact(20_000_000, tick), interner); err != nil {
		t.Fatal(err)
	}

	cFresh, err := op.QuantizedValue(5_000_000, fixed.RoundCeil)
	if err != nil {
		t.Fatal(err)
	}
	v, ok := cFresh.Value().Get(btc)
	if !ok || v.Cmp(mustInt128(t, "0.219")) != 0 {
		t.Fatalf("FundingCarry got (%s, %v), want 0.219", v, ok)
	}
	cStale, err := op.QuantizedValue(20_000_000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	if len(cStale.Value().Keys()) != 0 {
		t.Fatalf("expected stale FundingCarry masked out despite TradeTick, got %v", cStale.Value().Keys())
	}
}

func TestCSRankMidrankAndEpsilon(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	idA := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "A"}
	idB := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "B"}
	idC := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "C"}
	kA := interner.Intern(idA, spec.BoardUS)
	kB := interner.Intern(idB, spec.BoardUS)
	kC := interner.Intern(idC, spec.BoardUS)

	mockSrc := &mockFloatOp{
		ready:   true,
		specStr: `{"op":"mock"}`,
		entries: []floatEntry{
			{kA, idA, 1.0, 1000},
			{kB, idB, 1.0 + 5e-13, 1000},
			{kC, idC, 2.0, 1000},
		},
	}
	rankOp, err := NewCSRank(mockSrc, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := rankOp.Step(makeBarCausal(1000, kA, "1", 0), interner); err != nil {
		t.Fatal(err)
	}
	c, err := rankOp.QuantizedValue(1000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	va, _ := c.Value().Get(idA)
	vb, _ := c.Value().Get(idB)
	vc, _ := c.Value().Get(idC)
	if va.Cmp(mustInt128(t, "0.25")) != 0 || vb.Cmp(mustInt128(t, "0.25")) != 0 || vc.Cmp(mustInt128(t, "1")) != 0 {
		t.Fatalf("unexpected CSRank midranks: A=%s B=%s C=%s", va, vb, vc)
	}

	if err := rankOp.Step(makeStatusCausal(2000, kB, timeline.UniverseHalted), interner); err != nil {
		t.Fatal(err)
	}
	c2, err := rankOp.QuantizedValue(2000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	va2, _ := c2.Value().Get(idA)
	vc2, _ := c2.Value().Get(idC)
	if _, ok := c2.Value().Get(idB); ok || va2.Cmp(fixed.Int128{}) != 0 || vc2.Cmp(mustInt128(t, "1")) != 0 {
		t.Fatalf("expected B masked by UniverseHalted: A=%s C=%s", va2, vc2)
	}
	if err := rankOp.Step(makeBarCausal(3000, kC, "2", timeline.FactFlagBarHalted), interner); err != nil {
		t.Fatal(err)
	}
	if rankOp.Ready() {
		t.Fatal("CSRank should not be Ready with only 1 unhalted instrument")
	}
}

func TestCSZScoreAndWinsorize(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	ids := []spec.InstrumentID{
		{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "A"},
		{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "B"},
		{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "C"},
		{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "D"},
		{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "E"},
	}
	keys := make([]uint32, len(ids))
	for i, id := range ids {
		keys[i] = interner.Intern(id, spec.BoardUS)
	}

	sma, _ := NewSMA(1)
	zOp, err := NewCSZScore(sma, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	winOp, err := NewWinsorize(sma, fixed.MustBps(2500), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for i, val := range []string{"0", "10", "20", "30", "100"} {
		ev := makeBarCausal(1000, keys[i], val, 0)
		if err := zOp.Step(ev, interner); err != nil {
			t.Fatal(err)
		}
		if err := winOp.Step(ev, interner); err != nil {
			t.Fatal(err)
		}
	}
	cz, err := zOp.QuantizedValue(1000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	if va, _ := cz.Value().Get(ids[0]); va.Sign() >= 0 {
		t.Fatalf("expected negative z-score for min element, got %s", va)
	}
	cw, err := winOp.QuantizedValue(1000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	vMin, _ := cw.Value().Get(ids[0])
	vMax, _ := cw.Value().Get(ids[4])
	if vMin.Cmp(mustInt128(t, "10")) != 0 || vMax.Cmp(mustInt128(t, "30")) != 0 {
		t.Fatalf("R-7 winsorize got min=%s max=%s, want 10 and 30", vMin, vMax)
	}

	flatMock := &mockFloatOp{ready: true, entries: []floatEntry{{keys[0], ids[0], 5, 1000}, {keys[1], ids[1], 5, 1000}}}
	zFlat, _ := NewCSZScore(flatMock, time.Hour)
	cFlat, err := zFlat.QuantizedValue(1000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	if z0, _ := cFlat.Value().Get(ids[0]); !z0.IsZero() {
		t.Fatalf("expected 0 z-score for std==0, got %s", z0)
	}
}

func TestVolTargetWeightsAndMockNonFiniteUpstream(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	idA := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	idB := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	idC := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "ETHUSDT"}
	kA := interner.Intern(idA, spec.BoardSPOT)
	kB := interner.Intern(idB, spec.BoardPERP)
	kC := interner.Intern(idC, spec.BoardPERP)

	src := &mockFloatOp{
		ready:   true,
		specStr: `{"op":"src"}`,
		entries: []floatEntry{{kA, idA, 1.0, 1000}, {kB, idB, -1.0, 1000}, {kC, idC, 1.0, 1000}},
	}
	vol := &mockFloatOp{
		ready:   true,
		specStr: `{"op":"vol"}`,
		entries: []floatEntry{{kA, idA, 0.10, 1000}, {kB, idB, 0.10, 1000}, {kC, idC, 0.0, 1000}},
	}
	cfg := VolTargetConfig{
		TargetVolBps: fixed.NewSignedBps(1500),
		MaxWeightBps: fixed.NewSignedBps(15000),
		MaxGrossBps:  fixed.NewSignedBps(20000),
		MaxAge:       time.Hour,
	}
	op, err := NewVolTargetWeights(src, vol, cfg)
	if err != nil {
		t.Fatal(err)
	}
	c, err := op.QuantizedValue(1000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	wa, _ := c.Value().Get(idA)
	wb, _ := c.Value().Get(idB)
	if _, ok := c.Value().Get(idC); ok {
		t.Fatal("expected zero-vol ETHUSDT masked out")
	}
	if wa.Cmp(mustInt128(t, "1")) != 0 || wb.Cmp(mustInt128(t, "-1")) != 0 {
		t.Fatalf("VolTargetWeights got A=%s B=%s, want 1 and -1", wa, wb)
	}

	nanSrc := &mockFloatOp{ready: true, entries: []floatEntry{{kA, idA, math.NaN(), 1000}}}
	nanRank, _ := NewCSRank(nanSrc, time.Hour)
	if err := nanRank.Step(makeBarCausal(1000, kA, "1", 0), interner); err != nil {
		t.Fatal(err)
	}
	if _, err := nanRank.QuantizedValue(1000, fixed.RoundTrunc); !errors.Is(err, ErrNonFiniteInput) {
		t.Fatalf("want ErrNonFiniteInput for NaN upstream, got %v", err)
	}

	nanZ, _ := NewCSZScore(nanSrc, time.Hour)
	if _, err := nanZ.QuantizedValue(1000, fixed.RoundTrunc); !errors.Is(err, ErrNonFiniteInput) {
		t.Fatalf("want ErrNonFiniteInput for NaN upstream on CSZScore, got %v", err)
	}

	grossCfg := VolTargetConfig{
		TargetVolBps: fixed.NewSignedBps(5000),
		MaxWeightBps: fixed.NewSignedBps(15000),
		MaxGrossBps:  fixed.NewSignedBps(10000),
		MaxAge:       time.Hour,
	}
	grossOp, err := NewVolTargetWeights(src, vol, grossCfg)
	if err != nil {
		t.Fatal(err)
	}
	cg, err := grossOp.QuantizedValue(1000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	gA, _ := cg.Value().Get(idA)
	gB, _ := cg.Value().Get(idB)
	if gA.Cmp(mustInt128(t, "0.5")) != 0 || gB.Cmp(mustInt128(t, "-0.5")) != 0 {
		t.Fatalf("expected gross-clamped weights (0.5, -0.5), got (%s, %s)", gA, gB)
	}

	extSrc := &mockNonFloatOp{ready: true, val: mustInt128(t, "42"), id: idA, key: kA}
	extZ, _ := NewCSZScore(extSrc, time.Hour)
	cz, err := extZ.QuantizedValue(1000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	if zv, ok := cz.Value().Get(idA); !ok || !zv.IsZero() {
		t.Fatalf("expected 0 for single non-float mock element, got (%s, %v)", zv, ok)
	}
}

func TestRegime4AxisFullAndHysteresis(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	eq := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "SPY"}
	bond := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "TLT"}
	btc := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	fID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	kEq := interner.Intern(eq, spec.BoardUS)
	kBond := interner.Intern(bond, spec.BoardUS)
	kBTC := interner.Intern(btc, spec.BoardSPOT)
	kFund := interner.Intern(fID, spec.BoardPERP)

	cfg := baseRegimeCfg(eq)
	cfg.BondID, cfg.BTCID = bond, btc
	cfg.FundingIDs = []spec.InstrumentID{fID}
	cfg.FundingPeriodsPerYear = 1095
	cfg.VIXSeries, cfg.VIX3MSeries = "VIX", "VIX3M"

	op, err := NewRegime4Axis(cfg)
	if err != nil {
		t.Fatal(err)
	}
	baseUs := int64(1_700_000_000_000_000)
	for i := range 25 {
		tUs := baseUs + int64(i)*dayMicros
		if i == 0 {
			if err := op.Step(makeSeriesCausal(tUs, "VIX", "32"), interner); err != nil {
				t.Fatal(err)
			}
			if err := op.Step(makeSeriesCausal(tUs, "VIX3M", "30"), interner); err != nil {
				t.Fatal(err)
			}
		}
		if err := op.Step(makeBarCausal(tUs, kBond, "100", 0), interner); err != nil {
			t.Fatal(err)
		}
		if err := op.Step(makeBarCausal(tUs, kBTC, "50000", 0), interner); err != nil {
			t.Fatal(err)
		}
		px := 100.0 * math.Pow(0.99, float64(i))
		if err := op.Step(makeBarCausal(tUs, kEq, strconv.FormatFloat(px, 'f', 8, 64), 0), interner); err != nil {
			t.Fatal(err)
		}
	}
	if !op.Ready() {
		t.Fatal("Regime4Axis should be Ready after 25 equity bars")
	}
	cNoCarry, err := op.QuantizedValue(baseUs+24*dayMicros, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	carryKey := spec.InstrumentID{VenueID: spec.VenueIDRegime, MarketType: spec.MarketRegime, NativeSymbol: "CARRY"}
	if _, ok := cNoCarry.Value().Get(carryKey); ok {
		t.Fatal("CARRY key must be omitted when 30d funding has 0 observations")
	}
	volKey := spec.InstrumentID{VenueID: spec.VenueIDRegime, MarketType: spec.MarketRegime, NativeSymbol: "VOL"}
	if volV, ok := cNoCarry.Value().Get(volKey); !ok || volV.Cmp(mustInt128(t, "2")) != 0 {
		t.Fatalf("expected Crisis VOL=2, got (%s, %v)", volV, ok)
	}

	fundUs := baseUs + 24*dayMicros - 15*dayMicros
	if err := op.Step(makeFundingCausal(fundUs, kFund, "0.0002", false), interner); err != nil {
		t.Fatal(err)
	}
	cWithCarry, err := op.QuantizedValue(baseUs+24*dayMicros, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	if cv, ok := cWithCarry.Value().Get(carryKey); !ok || cv.Cmp(mustInt128(t, "2")) != 0 {
		t.Fatalf("expected Rich CARRY=2 with 7d empty fallback f7=f30, got (%s, %v)", cv, ok)
	}
}

func TestSnapshotRestoreAndInternerRemap(t *testing.T) {
	interner1 := spec.NewMutableInternerFrom(nil)
	idA := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "AAPL"}
	idB := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "MSFT"}
	kA1 := interner1.Intern(idA, spec.BoardUS)
	kB1 := interner1.Intern(idB, spec.BoardUS)

	sma1, _ := NewSMA(2)
	vol1, _ := NewVol(2, 252)
	vtCfg := VolTargetConfig{TargetVolBps: fixed.NewSignedBps(1000), MaxWeightBps: fixed.NewSignedBps(10000), MaxGrossBps: fixed.NewSignedBps(20000), MaxAge: time.Hour}
	op1, err := NewVolTargetWeights(sma1, vol1, vtCfg)
	if err != nil {
		t.Fatal(err)
	}
	for i, px := range []string{"100", "110", "105"} {
		tUs := int64((i + 1) * 1000)
		if err := op1.Step(makeBarCausal(tUs, kA1, px, 0), interner1); err != nil {
			t.Fatal(err)
		}
		if err := op1.Step(makeBarCausal(tUs, kB1, px, 0), interner1); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := op1.Snapshot()
	if err != nil {
		t.Fatal(err)
	}

	sma2, _ := NewSMA(2)
	vol2, _ := NewVol(2, 252)
	op2, _ := NewVolTargetWeights(sma2, vol2, vtCfg)
	if err := op2.Restore(snap); err != nil {
		t.Fatal(err)
	}
	if err := op2.Restore([]byte("bad")); err == nil {
		t.Fatal("expected error restoring corrupt snapshot")
	}
	wrongOp, _ := NewSMA(5)
	if err := wrongOp.Restore(snap); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("want ErrInvalidConfig on spec mismatch, got %v", err)
	}

	interner2 := spec.NewMutableInternerFrom(nil)
	kB2 := interner2.Intern(idB, spec.BoardUS)
	kA2 := interner2.Intern(idA, spec.BoardUS)
	if err := op2.Step(makeBarCausal(4000, kA2, "133.1", 0), interner2); err != nil {
		t.Fatal(err)
	}
	c, err := op2.QuantizedValue(4000, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	seenKeys := make(map[spec.InstrumentID]uint32)
	c.Value().Range(func(key uint32, id spec.InstrumentID, _ fixed.Int128) bool {
		seenKeys[id] = key
		return true
	})
	if seenKeys[idA] != kA2 || seenKeys[idB] != kB2 {
		t.Fatalf("expected remapped keys (%d, %d), got %v", kA2, kB2, seenKeys)
	}

	reg1, _ := NewRegime4Axis(baseRegimeCfg(idA))
	for i := range 8 {
		if err := reg1.Step(makeBarCausal(int64(i+1)*dayMicros, kA1, "100", 0), interner1); err != nil {
			t.Fatal(err)
		}
	}
	rSnap, err := reg1.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	reg2, _ := NewRegime4Axis(baseRegimeCfg(idA))
	if err := reg2.Restore(rSnap); err != nil {
		t.Fatal(err)
	}
	rv1, err := reg1.QuantizedValue(8*dayMicros, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	rv2, err := reg2.QuantizedValue(8*dayMicros, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	if len(rv1.Value().Keys()) != len(rv2.Value().Keys()) {
		t.Fatalf("regime restore mismatch: %v vs %v", rv1.Value().Keys(), rv2.Value().Keys())
	}
}

func TestMulAddNoFMAAndCanonicalSpec(t *testing.T) {
	a, b := 1.0+math.Exp2(-27), 1.0+math.Exp2(-27)
	c := -(1.0 + math.Exp2(-26))
	got := mulAdd(a, b, c)
	if got != 0 {
		t.Fatalf("expected non-FMA float64(a*b)+c == 0, got %g (FMA would give %g)", got, math.FMA(a, b, c))
	}

	sma, _ := NewSMA(10)
	rank, _ := NewCSRank(sma, time.Minute)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(rank.CanonicalSpec()), &decoded); err != nil {
		t.Fatalf("invalid CanonicalSpec JSON %q: %v", rank.CanonicalSpec(), err)
	}
	if decoded["op"] != "cs_rank" {
		t.Fatalf("unexpected op in CanonicalSpec: %v", decoded)
	}
}

func TestRegimeTrendCorrAndDwell(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	eq := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "SPY"}
	bond := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "TLT"}
	btc := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	kEq := interner.Intern(eq, spec.BoardUS)
	kBond := interner.Intern(bond, spec.BoardUS)
	kBTC := interner.Intern(btc, spec.BoardSPOT)

	cfg := baseRegimeCfg(eq)
	cfg.BondID, cfg.BTCID = bond, btc
	op, err := NewRegime4Axis(cfg)
	if err != nil {
		t.Fatal(err)
	}

	baseUs := int64(1_700_000_000_000_000)
	stepDay := func(i int, eqPx, bPx, btcPx float64) {
		t.Helper()
		tUs := baseUs + int64(i)*dayMicros
		for _, pair := range []struct {
			k  uint32
			px float64
		}{{kBond, bPx}, {kBTC, btcPx}, {kEq, eqPx}} {
			if err := op.Step(makeBarCausal(tUs, pair.k, strconv.FormatFloat(pair.px, 'f', 8, 64), 0), interner); err != nil {
				t.Fatal(err)
			}
		}
	}

	eqPx, bPx, btcPx := 100.0, 100.0, 50000.0
	for i := range 66 {
		d := 0.004
		if i%2 == 1 {
			d = 0.012
		}
		eqPx *= 1.0 + d
		bPx *= 1.0 + d
		btcPx *= 1.0 - d
		stepDay(i, eqPx, bPx, btcPx)
	}
	vUp, err := op.QuantizedValue(baseUs+65*dayMicros, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	trendKey := spec.InstrumentID{VenueID: spec.VenueIDRegime, MarketType: spec.MarketRegime, NativeSymbol: "TREND"}
	corrKey := spec.InstrumentID{VenueID: spec.VenueIDRegime, MarketType: spec.MarketRegime, NativeSymbol: "CORR"}
	if tv, _ := vUp.Value().Get(trendKey); !tv.IsZero() {
		t.Fatalf("expected TrendUp=0, got %s", tv)
	}
	if cv, _ := vUp.Value().Get(corrKey); cv.Cmp(mustInt128(t, "2")) != 0 {
		t.Fatalf("expected InflationShock CORR=2 for positive eq-bond corr, got %s", cv)
	}

	for i := 66; i < 82; i++ {
		d := 0.004
		if i%2 == 1 {
			d = 0.012
		}
		eqPx *= 1.0 + d
		bPx *= 1.0 - d
		btcPx *= 1.0 + d
		stepDay(i, eqPx, bPx, btcPx)
	}
	vRiskOff, _ := op.QuantizedValue(baseUs+81*dayMicros, fixed.RoundTrunc)
	if cv, _ := vRiskOff.Value().Get(corrKey); cv.Cmp(mustInt128(t, "1")) != 0 {
		t.Fatalf("expected RiskOffConvergence CORR=1, got %s", cv)
	}

	h := hysteresisState{}
	h.update(0, 3)
	h.update(1, 3)
	if h.Comm != 0 || h.Days != 1 {
		t.Fatalf("day 1 candidate should hold 0/1, got %d/%d", h.Comm, h.Days)
	}
	h.update(1, 3)
	if h.Comm != 0 || h.Days != 2 {
		t.Fatalf("day 2 candidate should hold 0/2, got %d/%d", h.Comm, h.Days)
	}
	h.update(0, 3)
	if h.Comm != 0 || h.Days != 0 {
		t.Fatalf("revert should hold 0 and reset streak, got %d/%d", h.Comm, h.Days)
	}
	h.update(2, 3)
	h.update(2, 3)
	h.update(2, 3)
	if h.Comm != 2 {
		t.Fatalf("3rd consecutive day should flip to 2, got %d", h.Comm)
	}
}

func TestTimeSeriesAndCSRankSnapshotRestore(t *testing.T) {
	interner1 := spec.NewMutableInternerFrom(nil)
	idA := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	idB := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "ETHUSDT"}
	kA1 := interner1.Intern(idA, spec.BoardPERP)
	kB1 := interner1.Intern(idB, spec.BoardPERP)

	ema1, _ := NewEMA(3)
	fc1, _ := NewFundingCarry(2, 1095, time.Hour)
	for i, px := range []string{"100", "110"} {
		tUs := int64((i + 1) * 1000)
		_ = ema1.Step(makeBarCausal(tUs, kA1, px, 0), interner1)
		_ = ema1.Step(makeBarCausal(tUs, kB1, "50", 0), interner1)
		_ = fc1.Step(makeFundingCausal(tUs, kA1, "0.0001", false), interner1)
	}
	sEma, _ := ema1.Snapshot()
	sFc, _ := fc1.Snapshot()

	ema2, _ := NewEMA(3)
	fc2, _ := NewFundingCarry(2, 1095, time.Hour)
	if err := ema2.Restore(sEma); err != nil {
		t.Fatal(err)
	}
	if err := fc2.Restore(sFc); err != nil {
		t.Fatal(err)
	}
	interner2 := spec.NewMutableInternerFrom(nil)
	kB2 := interner2.Intern(idB, spec.BoardPERP)
	kA2 := interner2.Intern(idA, spec.BoardPERP)
	_ = ema1.Step(makeBarCausal(3000, kA1, "120", 0), interner1)
	_ = ema2.Step(makeBarCausal(3000, kA2, "120", 0), interner2)
	_ = fc1.Step(makeFundingCausal(3000, kA1, "0.0003", true), interner1)
	_ = fc2.Step(makeFundingCausal(3000, kA2, "0.0003", true), interner2)

	v1, _ := ema1.QuantizedValue(3000, fixed.RoundTrunc)
	v2, _ := ema2.QuantizedValue(3000, fixed.RoundTrunc)
	e1, _ := v1.Value().Get(idA)
	e2, _ := v2.Value().Get(idA)
	if e1.Cmp(e2) != 0 {
		t.Fatalf("EMA Snapshot/Restore mismatch: %s vs %s", e1, e2)
	}
	f1, _ := fc1.QuantizedValue(3000, fixed.RoundTrunc)
	f2, _ := fc2.QuantizedValue(3000, fixed.RoundTrunc)
	c1, _ := f1.Value().Get(idA)
	c2, _ := f2.Value().Get(idA)
	if c1.Cmp(c2) != 0 {
		t.Fatalf("FundingCarry Snapshot/Restore mismatch: %s vs %s", c1, c2)
	}
	rank1, _ := NewCSRank(ema1, time.Hour)
	_ = rank1.Step(makeBarCausal(3000, kB1, "50", 0), interner1)
	rs, _ := rank1.Snapshot()
	ema3, _ := NewEMA(3)
	rank2, _ := NewCSRank(ema3, time.Hour)
	if err := rank2.Restore(rs); err != nil {
		t.Fatal(err)
	}
	_ = rank2.Step(makeBarCausal(3500, kB2, "50", 0), interner2)
	rv, err := rank2.QuantizedValue(3500, fixed.RoundTrunc)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rv.Value().Get(idA); !ok {
		t.Fatal("expected restored CSRank to retain idA")
	}
}

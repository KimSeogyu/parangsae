package runtime

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func mustI(v int64) fixed.Int128 {
	q, err := fixed.Int128FromInt(v)
	if err != nil {
		panic(err)
	}
	return q
}

func mustID(s string) spec.InstrumentID {
	id, err := spec.ParseInstrumentID(s)
	if err != nil {
		panic(err)
	}
	return id
}

func mustRealm(s string) spec.Realm {
	r, err := spec.ParseRealm(s)
	if err != nil {
		panic(err)
	}
	return r
}

func mustTs(us int64) timeline.Timestamps {
	return timeline.Timestamps{SourceEvent: us, SourceAvailable: us, LocalReceived: us, IngestSeq: uint64(us)}
}

func barFact(us int64, key uint32, o, h, l, c, v int64, flags uint16) timeline.Fact {
	return timeline.NewBarFact(mustTs(us), key, timeline.BarPayload{
		Open: mustI(o), High: mustI(h), Low: mustI(l), Close: mustI(c), Volume: mustI(v), Flags: flags,
	})
}

type scriptStrategy struct {
	facts       []timeline.Fact
	warmupFacts []timeline.Fact
	decisions   int
	onDecision  func(availUs int64, view PortfolioView) ([]Intent, error)
}

func (s *scriptStrategy) OnFact(ev timeline.Causal[timeline.Fact], _ PortfolioView) error {
	s.facts = append(s.facts, ev.Value())
	return nil
}
func (s *scriptStrategy) OnWarmupFact(ev timeline.Causal[timeline.Fact], _ PortfolioView) error {
	s.warmupFacts = append(s.warmupFacts, ev.Value())
	return nil
}
func (s *scriptStrategy) OnDecision(availUs int64, view PortfolioView) ([]Intent, error) {
	s.decisions++
	if s.onDecision != nil {
		return s.onDecision(availUs, view)
	}
	return nil, nil
}
func (s *scriptStrategy) Ready() bool           { return true }
func (s *scriptStrategy) CanonicalSpec() string { return "test-strategy-v1" }
func (s *scriptStrategy) Snapshot() ([]byte, error) {
	return json.Marshal(struct{ Decisions int }{Decisions: s.decisions})
}
func (s *scriptStrategy) Restore(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	var p struct{ Decisions int }
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	s.decisions = p.Decisions
	return nil
}

type sliceSource struct {
	facts  []timeline.Fact
	idx    int
	err    error
	closed bool
}

func (s *sliceSource) Next() (timeline.Fact, bool) {
	if s.idx >= len(s.facts) {
		return timeline.Fact{}, false
	}
	f := s.facts[s.idx]
	s.idx++
	return f, true
}
func (s *sliceSource) Err() error   { return s.err }
func (s *sliceSource) Close() error { s.closed = true; return nil }

type captureSink struct {
	steps    int
	journals int
	rejects  []string
}

func (c *captureSink) OnStep(_ int64, _ Hash32, _, _ bool) { c.steps++ }
func (c *captureSink) OnJournal(_ ledger.JournalEntry)     { c.journals++ }
func (c *captureSink) OnReject(reason string, _ spec.CorrelationEnvelope) {
	c.rejects = append(c.rejects, reason)
}

type testAssetProvider struct {
	preRules []spec.PreTradeRiskRule
	posRules []spec.PositionRiskRule
	margins  map[spec.VenueID]spec.MarginRule
}

func (p testAssetProvider) MarginRules() map[spec.VenueID]spec.MarginRule { return p.margins }
func (p testAssetProvider) PreTradeRiskRules() []spec.PreTradeRiskRule    { return p.preRules }
func (p testAssetProvider) PositionRiskRules() []spec.PositionRiskRule    { return p.posRules }
func (p testAssetProvider) ValidateRunConfig(_ string, _ int) error       { return nil }
func (p testAssetProvider) AssetSpecCodeSHA256() string                   { return "test-sha" }

type maxQtyPreTradeRule struct{ limit fixed.Int128 }

func (r maxQtyPreTradeRule) CheckEntry(ctx spec.PreTradeContext) error {
	if !ctx.ReduceOnly && ctx.OrderQty.Cmp(r.limit) > 0 {
		return errors.New("exceeds max order qty")
	}
	return nil
}

type maxPosRule struct{ limit fixed.Int128 }

func (r maxPosRule) MaxPositionAbsQty(_ spec.PositionRiskContext) (*fixed.Int128, error) {
	v := r.limit
	return &v, nil
}

func loadTestRegistry(t *testing.T) (*spec.Registry, spec.MutableInterner) {
	t.Helper()
	reg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	return reg, spec.NewMutableInternerFrom(nil)
}

func TestFSMTransitionMatricesAndCodecs(t *testing.T) {
	for _, tc := range []struct {
		file      string
		protocol  spec.ProtocolClass
		states    int
		events    int
		cellCount int
	}{
		{"testdata/transitions_orderbook.json", spec.OrderBookProtocol, 10, 17, 170},
		{"testdata/transitions_onchain_clob.json", spec.OnChainCLOBProtocol, 12, 19, 228},
	} {
		raw, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", tc.file, err)
		}
		var doc struct {
			StateCount int `json:"state_count"`
			EventCount int `json:"event_count"`
			CellCount  int `json:"cell_count"`
			Cells      []struct {
				State   string   `json:"state"`
				Event   string   `json:"event"`
				Kind    string   `json:"kind"`
				Changed bool     `json:"changed"`
				Next    []string `json:"next"`
			} `json:"cells"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("Unmarshal(%s): %v", tc.file, err)
		}
		if doc.StateCount != tc.states || doc.EventCount != tc.events || doc.CellCount != tc.cellCount || len(doc.Cells) != tc.cellCount {
			t.Fatalf("%s mismatch counts: %+v", tc.file, doc)
		}
		for _, cell := range doc.Cells {
			var cur spec.OrderState
			if err := cur.UnmarshalText([]byte(cell.State)); err != nil {
				t.Fatalf("state %q: %v", cell.State, err)
			}
			var ev OrderFSMEvent
			if err := ev.UnmarshalText([]byte(cell.Event)); err != nil {
				t.Fatalf("event %q: %v", cell.Event, err)
			}
			txt, err := ev.MarshalText()
			if err != nil || string(txt) != cell.Event {
				t.Fatalf("MarshalText(%v) = %q, %v", ev, string(txt), err)
			}
			for _, filled := range []fixed.Int128{{}, mustI(1)} {
				next, changed, err := ApplyTransition(tc.protocol, cur, ev, filled)
				if cell.Kind == "illegal" {
					if !errors.Is(err, ErrIllegalTransition) {
						t.Fatalf("expected illegal (%s,%s), got (%v,%v,%v)", cell.State, cell.Event, next, changed, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("unexpected err (%s,%s): %v", cell.State, cell.Event, err)
				}
				wantIdx := 0
				if len(cell.Next) == 2 && !filled.IsZero() {
					wantIdx = 1
				}
				var wantNext spec.OrderState
				if err := wantNext.UnmarshalText([]byte(cell.Next[wantIdx])); err != nil {
					t.Fatalf("next %q: %v", cell.Next[wantIdx], err)
				}
				wantChanged := cell.Changed
				if len(cell.Next) == 2 {
					wantChanged = wantNext != cur
				}
				if next != wantNext || changed != wantChanged {
					t.Fatalf("cell(%s,%s,filled=%v) got (%v,%v), want (%v,%v)", cell.State, cell.Event, filled, next, changed, wantNext, wantChanged)
				}
			}
		}
	}
	if _, _, err := ApplyTransition(spec.ProtocolClass("bogus"), spec.StateNone, FSMEvOrderAck, fixed.Int128{}); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("expected ErrIllegalTransition for invalid protocol")
	}
	if _, err := OrderFSMEvent(99).MarshalText(); err == nil {
		t.Fatalf("expected invalid OrderFSMEvent MarshalText error")
	}
	if _, err := FactToFSMEvent(timeline.Fact{Kind: timeline.FactBar}, timeline.ControlMeta{}, false); !errors.Is(err, ErrIllegalTransition) {
		t.Fatalf("expected ErrIllegalTransition for non-exec fact")
	}
	var ia IntentAction
	if err := ia.UnmarshalText([]byte("cancel")); err != nil || !ia.Valid() {
		t.Fatalf("IntentAction cancel failed: %v", err)
	}
	if txt, err := ia.MarshalText(); err != nil || string(txt) != "cancel" {
		t.Fatalf("IntentAction MarshalText: %q %v", string(txt), err)
	}
	if err := ia.UnmarshalText([]byte("submit")); err != nil || ia != IntentSubmit {
		t.Fatalf("IntentAction submit failed")
	}
	if err := ia.UnmarshalText([]byte("bogus")); !errors.Is(err, ErrInvalidIntentAction) {
		t.Fatalf("expected ErrInvalidIntentAction")
	}
	if _, err := IntentAction(99).MarshalText(); !errors.Is(err, ErrInvalidIntentAction) {
		t.Fatalf("expected ErrInvalidIntentAction on invalid enum")
	}
	hHex := strings.Repeat("a", 64)
	var h Hash32
	if err := h.UnmarshalText([]byte(hHex)); err != nil {
		t.Fatalf("Hash32 UnmarshalText: %v", err)
	}
	if b, err := h.MarshalText(); err != nil || string(b) != hHex {
		t.Fatalf("Hash32 MarshalText mismatch")
	}
	if _, err := ParseHash32("abc"); err == nil {
		t.Fatalf("expected ParseHash32 length error")
	}
	if _, err := ParseHash32(strings.Repeat("Z", 64)); err == nil {
		t.Fatalf("expected ParseHash32 hex error")
	}
}

func TestConfigValidationAndSnapshotRestore(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx := mustID("KRX:equity:005930")
	krxKey := interner.Intern(krx, spec.BoardKOSPI)
	futureID := mustID("KRX:equity:000660")
	interner.Intern(futureID, spec.BoardKOSPI)
	btRealm := mustRealm("backtest/KRX/main")
	onlineRealm := mustRealm("paper/KRX/main")

	if _, err := NewRuntimeState(RunConfig{}, &scriptStrategy{}); err == nil {
		t.Fatalf("expected error on invalid config")
	}
	if _, err := NewRuntimeState(RunConfig{Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: onlineRealm}, &scriptStrategy{}); err == nil {
		t.Fatalf("expected error on non-backtest realm in simulated backtest")
	}
	if _, err := NewRuntimeState(RunConfig{Mode: RunModeOnline, Registry: reg, Interner: interner, DefaultRealm: btRealm}, &scriptStrategy{}); err == nil {
		t.Fatalf("expected error on backtest realm in online mode")
	}
	if _, err := NewRuntimeState(RunConfig{Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btRealm, BarInterval: "2m"}, &scriptStrategy{}); err == nil {
		t.Fatalf("expected error on invalid bar_interval")
	}
	bnRealm := mustRealm("backtest/BINANCE/main")
	bnbSpot := mustID("BINANCE:spot:BNBUSDT")
	interner.Intern(bnbSpot, spec.BoardSPOT)
	if _, err := NewRuntimeState(RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btRealm,
		InstrumentRealms: map[spec.InstrumentID]spec.Realm{bnbSpot: bnRealm},
		InitialCapital:   map[spec.Realm]map[spec.AssetID]fixed.Int128{bnRealm: {spec.AssetBNB: mustI(1)}},
	}, &scriptStrategy{}); err == nil {
		t.Fatalf("expected BNB fee pool + BNB base ambiguity error")
	}
	btcSpot := mustID("BINANCE:spot:BTCUSDT")
	interner.Intern(btcSpot, spec.BoardSPOT)
	if _, err := NewRuntimeState(RunConfig{
		Mode: RunModeSimulatedBacktest, Registry: reg, Interner: interner, DefaultRealm: btRealm,
		InstrumentRealms: map[spec.InstrumentID]spec.Realm{krx: onlineRealm},
	}, &scriptStrategy{}); err == nil {
		t.Fatalf("expected non-backtest realm in InstrumentRealms error")
	}

	strat1 := &scriptStrategy{}
	cfg := RunConfig{
		Mode: RunModeForensicReplay, Registry: reg, Interner: interner, DefaultRealm: btRealm, DefaultSleeveID: "alpha",
		BarInterval: "1m", InstrumentRealms: map[spec.InstrumentID]spec.Realm{krx: btRealm},
		AssetSpecProvider: testAssetProvider{margins: map[spec.VenueID]spec.MarginRule{}},
	}
	st1, err := NewRuntimeState(cfg, strat1)
	if err != nil {
		t.Fatalf("NewRuntimeState: %v", err)
	}
	ts0 := timeline.MakeDate(2026, 3, 2).TimeUTC().UnixMicro() + 9*3_600_000_000
	bootJSON, _ := json.Marshal(ledger.BootstrapRequest{
		AvailUs: ts0, DefaultSleeveID: "alpha", SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustI(1_000_000)},
		Correlation: spec.CorrelationEnvelope{Realm: btRealm, SleeveID: "alpha"},
	})
	if _, err := Step(st1, timeline.NewControlFact(mustTs(ts0), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ReasonCode: "bootstrap", RealmKey: btRealm.String(), SleeveID: "alpha", VenueEventID: "boot-1", RawJSON: bootJSON,
	})); err != nil {
		t.Fatalf("bootstrap Step: %v", err)
	}
	if _, err := Step(st1, barFact(ts0+1000, krxKey, 70000, 71000, 69000, 70500, 1000, timeline.FactFlagBarVerifiedRaw)); err != nil {
		t.Fatalf("bar Step: %v", err)
	}
	if _, ok := st1.View().KeyFor(futureID); ok {
		t.Fatalf("expected un-observed future key to be hidden in PortfolioView")
	}
	cid := DeriveExternalClientOrderID(btRealm, "alpha", 1)
	if _, err := Step(st1, timeline.NewControlFact(mustTs(ts0+2000), timeline.FactOrderDispatched, krxKey, timeline.ControlMeta{
		OrderAction: timeline.OrderActionSubmit, RealmKey: btRealm.String(), SleeveID: "alpha", ClientOrderID: cid,
		Side: encodeSide(spec.SideBuy), OrderType: encodeOrderType(spec.OrderLimit), TIF: encodeTIF(spec.TIFDay),
		Qty: mustI(5), LimitPrice: mustI(70000),
	})); err != nil {
		t.Fatalf("dispatch Step: %v", err)
	}
	if _, err := Step(st1, timeline.NewControlFact(mustTs(ts0+3000), timeline.FactOrderAck, krxKey, timeline.ControlMeta{
		RealmKey: btRealm.String(), SleeveID: "alpha", ClientOrderID: cid,
	})); err != nil {
		t.Fatalf("ack Step: %v", err)
	}

	snap, err := st1.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	strat2 := &scriptStrategy{}
	st2, err := NewRuntimeState(cfg, strat2)
	if err != nil {
		t.Fatalf("NewRuntimeState 2: %v", err)
	}
	if err := st2.Restore(snap); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	fillFact := timeline.NewControlFact(mustTs(ts0+4000), timeline.FactOrderFill, krxKey, timeline.ControlMeta{
		RealmKey: btRealm.String(), SleeveID: "alpha", ClientOrderID: cid, VenueFillID: "f-1",
		FeeAsset: string(spec.AssetKRW), Qty: mustI(5), Price: mustI(70000), Fee: mustI(100),
	})
	o1, err1 := Step(st1, fillFact)
	o2, err2 := Step(st2, fillFact)
	if err1 != nil || err2 != nil || o1.RollingHash != o2.RollingHash {
		t.Fatalf("post-restore parity failed: err=(%v,%v) hash=(%s,%s)", err1, err2, o1.RollingHash, o2.RollingHash)
	}
	if _, ok := st2.OrderIncludingTerminal(cid); !ok || !st2.HasAppliedFill(cid, "f-1") || !st2.HasAppliedLedgerEvent(btRealm, "boot-1") {
		t.Fatalf("expected terminal order, fill, and ledger event recorded")
	}
	if _, ok := st2.Account(btRealm); !ok || len(st2.LastMarks()) == 0 || st2.LastAvailUs() == 0 {
		t.Fatalf("expected getters populated")
	}
	_ = st2.LastFX()
	_ = st2.DecisionSeq()
	_ = st2.ExternalOrderSeq()
	_ = st2.HaltEpoch()
	_ = st2.IsHalted(btRealm)
	_ = st2.HaltReasons(btRealm)
	_ = st2.DailyPnLBaseline(btRealm)
	_ = st2.View().DefaultRealm()
	_ = st2.View().Realms()
	_, _ = st2.View().RealmForInstrument(krx)
	_ = st2.View().UnsettledCash(btRealm, spec.AssetKRW)
	_ = st2.View().LockedCollateral(btRealm, spec.AssetKRW)
	_ = st2.View().WorkingOrders(btRealm, krx)
	_ = st2.View().Entries()
	_, _ = st2.View().InstrumentByKey(krxKey)
	_, _ = st2.View().BoardFor(krx)
	_, _, _ = st2.View().MarkPrice(krx)
}

func loadTestRegistryWithIsolated(t *testing.T) (*spec.Registry, spec.MutableInterner, spec.InstrumentID) {
	t.Helper()
	reg, interner := loadTestRegistry(t)
	isoID := mustID("HYPERLIQUID:perp:SOL")
	hlVenue, err := reg.Venue(spec.VenueID("HYPERLIQUID"))
	if err != nil {
		t.Fatalf("Venue HL: %v", err)
	}
	ethInst, err := reg.Instrument(mustID("HYPERLIQUID:perp:ETH"), spec.BoardPERP)
	if err != nil {
		t.Fatalf("Instrument ETH: %v", err)
	}
	ethList, err := reg.ListingAt(mustID("HYPERLIQUID:perp:ETH"), spec.BoardPERP, timeline.MakeDate(2026, 1, 1).TimeUTC().UnixMicro())
	if err != nil {
		t.Fatalf("Listing ETH: %v", err)
	}
	solInst := ethInst
	solInst.InstrumentID = isoID
	solInst.BaseCurrency = spec.AssetID("SOL")
	solInst.UnderlyingCode = "SOL"
	solList := ethList
	solList.InstrumentID = isoID
	solList.MarginMode = spec.MarginIsolated
	krxInst, _ := reg.Instrument(mustID("KRX:equity:005930"), spec.BoardKOSPI)
	krxList, _ := reg.ListingAt(mustID("KRX:equity:005930"), spec.BoardKOSPI, timeline.MakeDate(2026, 1, 1).TimeUTC().UnixMicro())
	krxV, _ := reg.Venue(spec.VenueID("KRX"))
	hlInst, _ := reg.Instrument(mustID("HYPERLIQUID:perp:BTC"), spec.BoardPERP)
	hlList, _ := reg.ListingAt(mustID("HYPERLIQUID:perp:BTC"), spec.BoardPERP, timeline.MakeDate(2026, 1, 1).TimeUTC().UnixMicro())
	reg2, err := spec.NewRegistry([]spec.VenueSpec{hlVenue, krxV}, []spec.InstrumentSpec{hlInst, solInst, krxInst}, []spec.ListingSpec{hlList, solList, krxList})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	interner.Intern(isoID, spec.BoardPERP)
	return reg2, interner, isoID
}

func TestStepAllFactKindsAnd20ReasonCodes(t *testing.T) {
	reg, interner, isoHL := loadTestRegistryWithIsolated(t)
	hl := mustID("HYPERLIQUID:perp:BTC")
	hlKey := interner.Intern(hl, spec.BoardPERP)
	isoKey, _ := interner.KeyFor(isoHL)
	krx := mustID("KRX:equity:005930")
	krxKey := interner.Intern(krx, spec.BoardKOSPI)
	fxID := mustID("FX:fx:USDKRW")
	fxKey := interner.Intern(fxID, "")
	btHL := mustRealm("backtest/HYPERLIQUID/main")
	btKRX := mustRealm("backtest/KRX/main")
	sink := &captureSink{}
	strat := &scriptStrategy{}

	st, err := NewRuntimeState(RunConfig{
		Mode: RunModeForensicReplay, Registry: reg, Interner: interner, DefaultRealm: btHL, DefaultSleeveID: "alpha",
		BarInterval: "1h", TelemetrySink: sink,
		InstrumentRealms: map[spec.InstrumentID]spec.Realm{hl: btHL, krx: btKRX},
	}, strat)
	if err != nil {
		t.Fatalf("NewRuntimeState: %v", err)
	}
	t0 := timeline.MakeDate(2026, 4, 1).TimeUTC().UnixMicro()
	bootHL, _ := json.Marshal(ledger.BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "alpha", SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDC: mustI(100_000)},
		Correlation: spec.CorrelationEnvelope{Realm: btHL, SleeveID: "alpha"},
	})
	bootKRX, _ := json.Marshal(ledger.BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "alpha", SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustI(100_000_000)},
		Correlation: spec.CorrelationEnvelope{Realm: btKRX, SleeveID: "alpha"},
	})
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{ReasonCode: "bootstrap", RealmKey: btHL.String(), RawJSON: bootHL}))
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{ReasonCode: "bootstrap", RealmKey: btKRX.String(), RawJSON: bootKRX}))

	if _, err := Step(st, barFact(t0+100, krxKey, 70000, 70000, 70000, 70000, 10, 0).WithWarmup()); err != nil {
		t.Fatalf("warmup bar: %v", err)
	}
	if len(strat.warmupFacts) != 1 || len(strat.facts) != 0 {
		t.Fatalf("warmup routing mismatch")
	}

	if _, err := Step(st, timeline.NewMarkIndexFact(mustTs(t0+200), hlKey, timeline.MarkIndexPayload{Mark: mustI(50000), Index: mustI(49950)})); err != nil {
		t.Fatalf("MarkIndex: %v", err)
	}
	_, _ = Step(st, barFact(t0+210, hlKey, 99999, 99999, 99999, 99999, 10, 0))
	_, _ = Step(st, timeline.NewTradeTickFact(mustTs(t0+220), hlKey, timeline.TradeTickPayload{Price: mustI(99999), Qty: mustI(1), AggressorSide: 1, Sequence: 1}))
	if mq := st.LastMarks()[hl]; mq.Price.Cmp(mustI(50000)) != 0 {
		t.Fatalf("perp mark overwritten by bar/tick: %v", mq.Price)
	}

	_, _ = Step(st, timeline.NewFXRateFact(mustTs(t0+230), fxKey, mustI(1350)))
	_, _ = Step(st, timeline.NewUniverseStatusFact(mustTs(t0+240), krxKey, timeline.UniverseListed))
	sFact := timeline.NewSeriesFact(mustTs(t0+250), krxKey, timeline.SeriesPayload{
		Date: timeline.MakeDate(2026, 4, 1), Series: "mcap", Symbol: "005930", Unit: timeline.UnitKRW, Value: mustI(1000), RevisionID: "r1", AvailableTs: t0 + 250,
	})
	_, _ = Step(st, sFact)
	_, _ = Step(st, sFact)
	if len(strat.facts) != 6 {
		t.Fatalf("expected 6 non-warmup facts after dedup, got %d", len(strat.facts))
	}
	dFact := timeline.NewDisclosureFact(mustTs(t0+260), krxKey, timeline.DisclosureMeta{RceptNo: "20260401001", SubKind: 1}, []byte(`{}`))
	_, _ = Step(st, dFact)
	_, _ = Step(st, timeline.NewHorizonWatermarkFact(mustTs(t0+270), 0, true))

	cidHL := DeriveIntentClientOrderID(btHL, "alpha", 1, 0)
	for _, ev := range []timeline.Fact{
		timeline.NewControlFact(mustTs(t0+300), timeline.FactOrderDispatched, hlKey, timeline.ControlMeta{
			OrderAction: timeline.OrderActionSubmit, RealmKey: btHL.String(), SleeveID: "alpha", ClientOrderID: cidHL,
			Side: encodeSide(spec.SideBuy), OrderType: encodeOrderType(spec.OrderLimit), TIF: encodeTIF(spec.TIFGTC),
			Qty: mustI(2), LimitPrice: mustI(50000),
		}),
		timeline.NewControlFact(mustTs(t0+310), timeline.FactOrderUnknown, hlKey, timeline.ControlMeta{
			OrderAction: timeline.OrderActionSubmit, RealmKey: btHL.String(), ClientOrderID: cidHL,
		}),
		timeline.NewControlFact(mustTs(t0+320), timeline.FactOrderReject, hlKey, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, ReasonCode: "query_not_found", RealmKey: btHL.String(), ClientOrderID: cidHL, WindowElapsed: false,
		}),
		timeline.NewControlFact(mustTs(t0+330), timeline.FactOrderReject, hlKey, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, ReasonCode: "query_not_found", RealmKey: btHL.String(), ClientOrderID: cidHL, WindowElapsed: true,
		}),
	} {
		if _, err := Step(st, ev); err != nil {
			t.Fatalf("HL FSM step %v: %v", ev.Kind, err)
		}
	}
	if wo, ok := st.OrderIncludingTerminal(cidHL); !ok || wo.State != spec.StateRejected {
		t.Fatalf("expected StateRejected after 2nd WindowElapsed query_not_found, got %+v", wo)
	}

	cid2 := "hc-cancel-sticky"
	for _, ev := range []timeline.Fact{
		timeline.NewControlFact(mustTs(t0+400), timeline.FactOrderDispatched, hlKey, timeline.ControlMeta{
			OrderAction: timeline.OrderActionSubmit, RealmKey: btHL.String(), SleeveID: "alpha", ClientOrderID: cid2,
			Side: encodeSide(spec.SideBuy), OrderType: encodeOrderType(spec.OrderLimit), TIF: encodeTIF(spec.TIFGTC), Qty: mustI(2), LimitPrice: mustI(50000),
		}),
		timeline.NewControlFact(mustTs(t0+410), timeline.FactOrderBroadcastAccepted, hlKey, timeline.ControlMeta{RealmKey: btHL.String(), ClientOrderID: cid2}),
		timeline.NewControlFact(mustTs(t0+420), timeline.FactOrderAck, hlKey, timeline.ControlMeta{RealmKey: btHL.String(), ClientOrderID: cid2}),
		timeline.NewControlFact(mustTs(t0+430), timeline.FactOrderDispatched, hlKey, timeline.ControlMeta{
			OrderAction: timeline.OrderActionCancel, CancelStage: timeline.CancelStageDispatched, CancelSticky: true, RealmKey: btHL.String(), ClientOrderID: cid2,
		}),
		timeline.NewControlFact(mustTs(t0+440), timeline.FactCancelBroadcastAccepted, hlKey, timeline.ControlMeta{RealmKey: btHL.String(), ClientOrderID: cid2}),
		timeline.NewControlFact(mustTs(t0+450), timeline.FactOrderCancelReject, hlKey, timeline.ControlMeta{RealmKey: btHL.String(), ClientOrderID: cid2}),
	} {
		if _, err := Step(st, ev); err != nil {
			t.Fatalf("HL sticky %v: %v", ev.Kind, err)
		}
	}
	if wo, ok := st.Order(cid2); !ok || !wo.CancelRequested || !wo.CancelSticky {
		t.Fatalf("expected CancelRequested+CancelSticky preserved on OrderCancelReject")
	}
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0+460), timeline.FactOrderCancel, hlKey, timeline.ControlMeta{RealmKey: btHL.String(), ClientOrderID: cid2}))
	if _, err := Step(st, timeline.NewControlFact(mustTs(t0+470), timeline.FactOrderFill, hlKey, timeline.ControlMeta{
		RealmKey: btHL.String(), ClientOrderID: cid2, VenueFillID: "late-fill", FeeAsset: string(spec.AssetUSDC), Qty: mustI(1), Price: mustI(50000),
	})); err != nil {
		t.Fatalf("delayed PartialFill on StateCanceled: %v", err)
	}
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0+480), timeline.FactOrderFill, hlKey, timeline.ControlMeta{
		RealmKey: btHL.String(), ClientOrderID: cid2, VenueFillID: "late-fill", FeeAsset: string(spec.AssetUSDC), Qty: mustI(1), Price: mustI(50000),
	}))
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0+490), timeline.FactOrderFill, hlKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: btHL.String(), ClientOrderID: cid2, FeeAsset: string(spec.AssetUSDC), Qty: mustI(1), Price: mustI(50000),
	}))
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0+495), timeline.FactOrderFill, hlKey, timeline.ControlMeta{
		RealmKey: btHL.String(), ClientOrderID: cid2, FeeAsset: string(spec.AssetUSDC), Qty: mustI(1), Price: mustI(50000),
	}))
	if !st.IsHalted(btHL) {
		t.Fatalf("expected HaltManual when missing CumFilledQty after reconciled fill")
	}
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0+500), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{ReasonCode: "halt_cleared", RealmKey: btHL.String(), VenueEventID: "hc-1"}))

	if _, err := Step(st, timeline.NewSettledFundingRateFact(mustTs(t0+510), hlKey, mustI(25), timeline.ControlMeta{RealmKey: btHL.String(), SleeveID: "alpha", VenueEventID: "fnd-1"})); err != nil {
		t.Fatalf("SettledFunding: %v", err)
	}
	if _, err := Step(st, timeline.NewSettledCorpActionFact(mustTs(t0+520), krxKey, timeline.CorpActionPayload{Kind: timeline.CorpActionCashDividend, CashPerShare: mustI(100)}, timeline.ControlMeta{RealmKey: btKRX.String(), SleeveID: "alpha", VenueEventID: "ca-1"})); err != nil {
		t.Fatalf("SettledCA: %v", err)
	}
	hlOrd := "hl-liq-ord"
	for _, f := range []timeline.Fact{
		timeline.NewControlFact(mustTs(t0+521), timeline.FactOrderDispatched, hlKey, timeline.ControlMeta{
			OrderAction: timeline.OrderActionSubmit, RealmKey: btHL.String(), SleeveID: "alpha", ClientOrderID: hlOrd,
			Side: encodeSide(spec.SideBuy), OrderType: encodeOrderType(spec.OrderMarket), TIF: encodeTIF(spec.TIFGTC), Qty: mustI(1),
		}),
		timeline.NewControlFact(mustTs(t0+522), timeline.FactOrderAck, hlKey, timeline.ControlMeta{RealmKey: btHL.String(), ClientOrderID: hlOrd}),
		timeline.NewControlFact(mustTs(t0+523), timeline.FactOrderFill, hlKey, timeline.ControlMeta{
			RealmKey: btHL.String(), ClientOrderID: hlOrd, VenueFillID: "hl-fill-1", FeeAsset: string(spec.AssetUSDC), Qty: mustI(1), Price: mustI(50000),
		}),
	} {
		if _, err := Step(st, f); err != nil {
			t.Fatalf("open HL perp before liq %v: %v", f.Kind, err)
		}
	}
	if _, err := Step(st, timeline.NewControlFact(mustTs(t0+530), timeline.FactLiquidationOrADL, hlKey, timeline.ControlMeta{
		RealmKey: btHL.String(), SleeveID: "alpha", VenueEventID: "liq-1", FeeAsset: string(spec.AssetUSDC), Qty: mustI(1), Price: mustI(48000),
	})); err != nil {
		t.Fatalf("LiquidationOrADL: %v", err)
	}
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0+535), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{ReasonCode: "halt_cleared", RealmKey: btHL.String(), VenueEventID: "hc-2"}))
	_, _ = Step(st, timeline.NewMarkIndexFact(mustTs(t0+536), isoKey, timeline.MarkIndexPayload{Mark: mustI(100), Index: mustI(100)}))
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0+537), timeline.FactOrderDispatched, isoKey, timeline.ControlMeta{
		OrderAction: timeline.OrderActionSubmit, RealmKey: btHL.String(), SleeveID: "alpha", ClientOrderID: "iso-ord",
		Side: encodeSide(spec.SideBuy), OrderType: encodeOrderType(spec.OrderMarket), TIF: encodeTIF(spec.TIFGTC), Qty: mustI(2),
	}))
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0+538), timeline.FactOrderAck, isoKey, timeline.ControlMeta{RealmKey: btHL.String(), ClientOrderID: "iso-ord"}))
	_, _ = Step(st, timeline.NewControlFact(mustTs(t0+539), timeline.FactOrderFill, isoKey, timeline.ControlMeta{
		RealmKey: btHL.String(), ClientOrderID: "iso-ord", VenueFillID: "iso-f1", FeeAsset: string(spec.AssetUSDC), Qty: mustI(2), Price: mustI(100),
	}))

	mustJSON := func(v any) []byte { b, _ := json.Marshal(v); return b }
	reasons := []struct {
		code string
		raw  []byte
	}{
		{"reconcile_mark_snapshot", mustJSON(ReconcileMarksPayload{Marks: map[spec.InstrumentID]MarkSnapshot{krx: {Price: mustI(71000), TsUtcUs: t0 + 540}}, FX: map[string]FXSnapshot{"USD/KRW": {Rate: mustI(1360), TsUtcUs: t0 + 540}}})},
		{"external_cashflow", mustJSON(CashFlowEventPayload{SleeveID: "alpha", Asset: spec.AssetUSDC, Delta: mustI(500)})},
		{"baseline_cashflow_adjust", mustJSON(BaselineCashFlowAdjustPayload{Asset: spec.AssetUSDC, Delta: mustI(100)})},
		{"daily_rollover", mustJSON(DailyRolloverPayload{RolloverDate: "2026-04-01", RolloverTsUtcUs: t0 + 550, EquityRollover: mustI(100_000)})},
		{"interest_settled", mustJSON(InterestOverridePayload{SleeveID: "alpha", Asset: spec.AssetUSDC, Amount: mustI(5)})},
		{"borrow_fee_settled", mustJSON(BorrowFeeOverridePayload{SleeveID: "alpha", InstrumentID: krx, Amount: mustI(0)})},
		{"settlement_matured", mustJSON(SettlementMaturedPayload{SleeveID: "alpha", Asset: spec.AssetKRW, Amount: mustI(0)})},
		{"isolated_collateral_adjusted", mustJSON(IsolatedCollateralPayload{SleeveID: "alpha", InstrumentID: isoHL, Delta: mustI(50)})},
		{"insurance_clearance", mustJSON(InsuranceClearancePayload{SleeveID: "alpha", Asset: spec.AssetUSDC, Amount: mustI(10)})},
		{"compaction_prune", mustJSON(CompactionPrunePayload{LedgerPruneWatermarkUs: map[spec.Realm]int64{btHL: t0 + 10}})},
		{"halt_triggered", nil},
		{"daily_loss_breached", nil},
		{"venue_protocol_anomaly", nil},
		{"halt_cleared", nil},
		{"sleeve_guard_reject", nil},
		{"outbound_queue_full", nil},
		{"warmup_start", nil},
		{"warmup_end", nil},
		{"schedule_cancel_dispatched", nil},
	}
	for i, rc := range reasons {
		meta := timeline.ControlMeta{ReasonCode: rc.code, RealmKey: btHL.String(), SleeveID: "alpha", VenueEventID: rc.code, Nonce: uint64(i + 1), RawJSON: rc.raw}
		if _, err := Step(st, timeline.NewControlFact(mustTs(t0+560+int64(i)), timeline.FactRiskControlEvent, 0, meta)); err != nil {
			t.Fatalf("RiskControl %s: %v", rc.code, err)
		}
	}
	if _, err := Step(st, timeline.NewControlFact(mustTs(t0+600), timeline.FactRiskControlEvent, 0, timeline.ControlMeta{ReasonCode: "no_such_reason"})); !errors.Is(err, ErrUnknownRiskControlReason) {
		t.Fatalf("expected ErrUnknownRiskControlReason, got %v", err)
	}
	if sink.steps == 0 || sink.journals == 0 {
		t.Fatalf("expected telemetry sink callbacks")
	}
}

func TestExternalOrderSubmittedOnlineAndForensic(t *testing.T) {
	reg, interner := loadTestRegistry(t)
	krx := mustID("KRX:equity:005930")
	key := interner.Intern(krx, spec.BoardKOSPI)
	t0 := timeline.MakeDate(2026, 4, 1).TimeUTC().UnixMicro()
	for _, tc := range []struct {
		mode  RunMode
		realm spec.Realm
	}{
		{RunModeOnline, mustRealm("live/KRX/main")},
		{RunModeForensicReplay, mustRealm("paper/KRX/main")},
	} {
		st, err := NewRuntimeState(RunConfig{
			Mode: tc.mode, Registry: reg, Interner: interner, DefaultRealm: tc.realm, DefaultSleeveID: "alpha",
		}, &scriptStrategy{})
		if err != nil {
			t.Fatal(err)
		}
		cid := DeriveExternalClientOrderID(tc.realm, "alpha", 1)
		f := timeline.NewControlFact(mustTs(t0), timeline.FactExternalOrderSubmitted, key, timeline.ControlMeta{
			OrderAction: timeline.OrderActionSubmit, RealmKey: tc.realm.String(), SleeveID: "alpha",
			ClientOrderID: cid, SubmittedAtUs: t0, Side: encodeSide(spec.SideSell),
			OrderType: encodeOrderType(spec.OrderMarket), TIF: encodeTIF(spec.TIFIOC), Qty: mustI(5), ReduceOnly: true,
		})
		if _, err := Step(st, f); err != nil {
			t.Fatalf("mode=%v Step(FactExternalOrderSubmitted): %v", tc.mode, err)
		}
		snap, err := st.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		wo, ok := st.Order(cid)
		if !ok || wo.State != spec.StateDispatching || !wo.ReduceOnly || snap.ExternalOrderSeq != 1 {
			t.Fatalf("mode=%v unexpected state: ok=%v wo=%+v seq=%d", tc.mode, ok, wo, snap.ExternalOrderSeq)
		}
	}
}

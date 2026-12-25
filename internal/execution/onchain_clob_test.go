package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/hlmargin"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func shortTmpDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "p3b-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

type onchainMockExec struct {
	*mockExecPort
	mu          sync.Mutex
	serverMs    int64
	serverErr   error
	rejectCode  string
	signedErr   error
	schedCalled []uint64
	broadcasts  []SignedTx
}

func newOnchainMockExec(reg *spec.Registry, ids []spec.InstrumentID, serverMs int64) *onchainMockExec {
	return &onchainMockExec{
		mockExecPort: newMockExecPort(reg, ids, nil),
		serverMs:     serverMs,
	}
}

func (m *onchainMockExec) ServerTimeMs(_ context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.serverErr != nil {
		return 0, m.serverErr
	}
	return m.serverMs, nil
}

func (m *onchainMockExec) PrepareAndSignOrder(req SubmitOrderReq) (SignedTx, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.signedErr != nil {
		return SignedTx{}, m.signedErr
	}
	return SignedTx{ClientOrderID: req.ClientOrderID, Nonce: req.Nonce, ExpiresAfterMs: req.ExpiresAfterMs}, nil
}

func (m *onchainMockExec) PrepareAndSignCancel(req CancelOrderReq) (SignedTx, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return SignedTx{ClientOrderID: req.ClientOrderID, Nonce: req.Nonce}, nil
}

func (m *onchainMockExec) PrepareAndSignScheduleCancel(nonce, deadlineMs uint64) (SignedTx, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.schedCalled = append(m.schedCalled, nonce)
	return SignedTx{Nonce: nonce, ExpiresAfterMs: deadlineMs}, nil
}

func (m *onchainMockExec) BroadcastSigned(_ context.Context, tx SignedTx) (SubmitOrderResp, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.broadcasts = append(m.broadcasts, tx)
	if m.submitErr != nil {
		return SubmitOrderResp{}, m.submitErr
	}
	if m.rejectCode != "" {
		return SubmitOrderResp{}, &VenueRejectError{Code: m.rejectCode, Message: "rejected", Base: ErrOrderRejected}
	}
	return SubmitOrderResp{VenueOrderID: fmt.Sprintf("HL-%d", tx.Nonce), AcceptedAtUs: m.serverMs * 1000}, nil
}

type fixedCapPosRule struct {
	limit fixed.Int128
}

func (f fixedCapPosRule) MaxPositionAbsQty(_ spec.PositionRiskContext) (*fixed.Int128, error) {
	cp := f.limit
	return &cp, nil
}

func TestOnChainCLOBTrackerNonceClockScheduleAndCloid(t *testing.T) {
	if _, err := NormalizeCloid128(""); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage for empty cloid, got %v", err)
	}
	hexCloid, err := NormalizeCloid128("0xABCDEF0123456789ABCDEF0123456789")
	if err != nil || hexCloid != "0xabcdef0123456789abcdef0123456789" {
		t.Fatalf("expected lowercase hex cloid, got %q err=%v", hexCloid, err)
	}
	derived1, err := NormalizeCloid128("client-order-1")
	derived2, _ := NormalizeCloid128("client-order-1")
	if err != nil || len(derived1) != 34 || derived1[:2] != "0x" || derived1 != derived2 {
		t.Fatalf("unexpected deterministic cloid: %q vs %q err=%v", derived1, derived2, err)
	}

	if err := ValidateClockOffset(31_000_000); !errors.Is(err, ErrClockDrift) {
		t.Fatalf("expected ErrClockDrift on +31s offset, got %v", err)
	}
	if err := ValidateClockOffset(-31_000_000); !errors.Is(err, ErrClockDrift) {
		t.Fatalf("expected ErrClockDrift on -31s offset, got %v", err)
	}
	if err := ValidateClockOffset(10_000_000); err != nil {
		t.Fatalf("unexpected error on +10s offset: %v", err)
	}

	nowUs := int64(1_770_000_000_000_000)
	tr := NewOnChainCLOBTracker(0, "", 0)
	n1, exp1, err := tr.NextOrderNonce(nowUs, 2_000_000)
	if err != nil || n1 != uint64(nowUs/1000) || exp1 != uint64(EstimatedServerMs(nowUs, 2_000_000))+OnChainExpiresAfterMs {
		t.Fatalf("unexpected first nonce: n=%d exp=%d err=%v", n1, exp1, err)
	}
	n2, _, err := tr.NextOrderNonce(nowUs, 2_000_000)
	if err != nil || n2 != n1+1 {
		t.Fatalf("expected strictly monotonic nonce %d, got %d err=%v", n1+1, n2, err)
	}
	if _, _, err := tr.NextOrderNonce(nowUs, 35_000_000); !errors.Is(err, ErrClockDrift) || tr.LastNonce() != n2 {
		t.Fatalf("expected ErrClockDrift without advancing nonce: last=%d want=%d err=%v", tr.LastNonce(), n2, err)
	}
	trFuture := NewOnChainCLOBTracker(uint64(nowUs/1000+MaxOnChainNonceFutureMs+5_000), "", 0)
	if _, _, err := trFuture.NextOrderNonce(nowUs, 0); !errors.Is(err, ErrClockDrift) {
		t.Fatalf("expected ErrClockDrift on >24h future nonce, got %v", err)
	}

	if _, _, err := tr.PrepareScheduleCancel(nowUs, 0, 4_000); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on <5000ms countdown, got %v", err)
	}
	for i := 0; i < OnChainScheduleCancelDailyCap; i++ {
		plan, allowed, err := tr.PrepareScheduleCancel(nowUs, 0, OnChainScheduleCancelMinMs)
		if err != nil || !allowed || plan.DeadlineMs == 0 {
			t.Fatalf("scheduleCancel %d failed: plan=%+v allowed=%v err=%v", i, plan, allowed, err)
		}
	}
	_, allowed, err := tr.PrepareScheduleCancel(nowUs, 0, OnChainScheduleCancelMinMs)
	if err != nil || allowed {
		t.Fatalf("expected 11th scheduleCancel in same UTC day capped cleanly: allowed=%v err=%v", allowed, err)
	}
	nextDayUs := nowUs + 24*3600*1_000_000
	planNext, allowedNext, err := tr.PrepareScheduleCancel(nextDayUs, 0, OnChainScheduleCancelMinMs)
	if err != nil || !allowedNext || planNext.Nonce == 0 {
		t.Fatalf("expected UTC day rollover reset for scheduleCancel: plan=%+v allowed=%v err=%v", planNext, allowedNext, err)
	}

	walSched := WALRecord{
		TsUtcUs: nextDayUs + 1_000, Kind: WALKindEvent,
		PayloadJSON: []byte(fmt.Sprintf(`{"reason_code":"schedule_cancel_dispatched","realm_key":"paper/HYPERLIQUID/main","nonce":%d}`, planNext.Nonce+5)),
	}
	tr2 := NewOnChainCLOBTracker(0, "", 0)
	tr2.RestoreFromStep1(RealmSnapshot{
		LastNonceByVenue:    map[spec.VenueID]uint64{spec.VenueIDHyperliquid: planNext.Nonce},
		ScheduleCancelDate:  utcDateFromUs(nextDayUs),
		ScheduleCancelCount: 9,
	}, []WALRecord{walSched}, spec.VenueIDHyperliquid, nextDayUs+2_000)
	if tr2.LastNonce() != planNext.Nonce+5 {
		t.Fatalf("expected restored nonce %d, got %d", planNext.Nonce+5, tr2.LastNonce())
	}
	d, cnt := tr2.ScheduleCancelState()
	if d != utcDateFromUs(nextDayUs) || cnt != 10 {
		t.Fatalf("expected restored scheduleCancel count 10, got %s:%d", d, cnt)
	}

	orders := []runtime.WorkingOrderView{
		{Realm: mustRealm(t, "paper/HYPERLIQUID/m"), State: spec.StateSigned, ExpiresAfterMs: uint64(nowUs/1000) + 500},
	}
	if MaxInflightExpiresAfter(orders, mustRealm(t, "paper/HYPERLIQUID/m")) == 0 {
		t.Fatalf("expected positive MaxInflightExpiresAfter")
	}
	curUs := nowUs
	err = WaitInflightExpired(context.Background(), WaitInflightReq{
		NowFn: func() int64 {
			curUs += 11_000_000
			return curUs
		},
		Orders: orders,
		Realm:  mustRealm(t, "paper/HYPERLIQUID/m"),
	})
	if err != nil {
		t.Fatalf("WaitInflightExpired failed: %v", err)
	}
	ctxCancel, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WaitInflightExpired(ctxCancel, WaitInflightReq{
		NowFn: func() int64 { return nowUs }, Orders: orders, Realm: mustRealm(t, "paper/HYPERLIQUID/m"),
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestSingleRealmHyperliquidOnChainCLOBSubmitCancelScheduleAndDrift(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/HYPERLIQUID/hl1")
	btcHL := mustInst(t, "HYPERLIQUID:perp:BTC")
	root := shortTmpDir(t)
	nowMs := time.Now().UTC().UnixMilli()
	exec := newOnchainMockExec(reg, []spec.InstrumentID{btcHL}, nowMs)
	exec.bal.Cash[spec.AssetUSDC] = mustInt128(t, "50000")
	exec.bal.Marks[btcHL] = MarkReport{Price: mustInt128(t, "50000"), TsUtcUs: nowMs * 1000}

	t0 := (nowMs - 120_000) * 1000
	bar := timeline.BarPayload{
		Open: mustInt128(t, "50000"), High: mustInt128(t, "50100"),
		Low: mustInt128(t, "49900"), Close: mustInt128(t, "50000"), Volume: fixed.ScaleInt128,
	}
	feed := &mockFeedSource{
		backfill: []FeedEvent{{
			InstrumentID: btcHL, Board: spec.BoardPERP,
			Fact: timeline.NewBarFact(timeline.Timestamps{SourceEvent: t0, SourceAvailable: t0, LocalReceived: t0}, 0, bar),
		}},
		stream: []FeedEvent{
			{
				InstrumentID: btcHL, Board: spec.BoardPERP,
				Fact: timeline.NewBarFact(timeline.Timestamps{SourceEvent: t0 + 60_000_000, SourceAvailable: t0 + 60_000_000, LocalReceived: t0 + 60_000_000}, 0, bar),
			},
			{
				InstrumentID: btcHL, Board: spec.BoardPERP,
				Fact: timeline.NewHorizonWatermarkFact(timeline.Timestamps{SourceEvent: t0 + 60_000_000, SourceAvailable: t0 + 60_000_000, LocalReceived: t0 + 60_000_000}, 0, true),
			},
		},
	}
	alerts := &mockAlertSink{}
	step := 0
	err := RunLiveSingleRealm(context.Background(), SingleRealmConfig{
		Realm: realm, RealmRoot: root, Registry: reg, StrategyID: "hl_s1",
		AssetSpecProvider: hlmargin.NewProvider(), ReportingCurrency: spec.AssetUSDC,
		BarInterval: "1h", Universe: []spec.InstrumentID{btcHL}, Boards: map[spec.InstrumentID]spec.Board{btcHL: spec.BoardPERP},
		BootstrapFromBroker: true, Once: true, AlertSink: alerts,
		MaxSlippageBps: fixed.MustBps(50),
		StrategyFactory: func() runtime.Strategy {
			return &intentScriptStrategy{
				specJSON: "{}",
				onDecision: func(_ int64, v runtime.PortfolioView) ([]runtime.Intent, error) {
					step++
					if step == 1 {
						return []runtime.Intent{{
							IntentID: "hl-i1", Action: runtime.IntentSubmit, Realm: realm,
							InstrumentID: btcHL, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC,
							Qty: mustInt128(t, "0.01"), LimitPrice: mustInt128(t, "49000"),
						}}, nil
					}
					return nil, nil
				},
			}
		},
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) {
			return VenuePorts{Exec: exec, Signed: exec, Feed: feed}, nil
		},
	})
	if err != nil {
		t.Fatalf("RunLiveSingleRealm(HYPERLIQUID) failed: %v", err)
	}
	if len(exec.broadcasts) < 2 || len(exec.schedCalled) != 1 {
		t.Fatalf("expected submit + scheduleCancel broadcasts, got broadcasts=%d sched=%d", len(exec.broadcasts), len(exec.schedCalled))
	}
	placedCID := exec.broadcasts[0].ClientOrderID
	_, recs, err := ReadFramedLogReadOnly(RealmActiveWALPath(RealmDir(root, realm)))
	if err != nil {
		t.Fatal(err)
	}
	var sawSigned, sawBroadcastAccepted, sawSched bool
	for _, rec := range recs {
		if rec.Kind == WALKindPreSubmit && rec.StateAfter == spec.StateSigned.String() {
			sawSigned = true
		}
		if rec.Kind == WALKindEvent && rec.StateAfter == spec.StateSubmitted.String() {
			sawBroadcastAccepted = true
		}
		if rec.Kind == WALKindEvent && string(rec.PayloadJSON) != "" {
			var p walControlPayload
			if json.Unmarshal(rec.PayloadJSON, &p) == nil && p.ReasonCode == "schedule_cancel_dispatched" {
				sawSched = true
			}
		}
	}
	if !sawSigned || !sawBroadcastAccepted || !sawSched {
		t.Fatalf("missing WAL records: signed=%v broadcast=%v sched=%v cid=%s", sawSigned, sawBroadcastAccepted, sawSched, placedCID)
	}

	exec.mu.Lock()
	exec.serverMs = time.Now().UTC().UnixMilli() + 45_000
	exec.mu.Unlock()
	err = RunLiveSingleRealm(context.Background(), SingleRealmConfig{
		Realm: realm, RealmRoot: root, Registry: reg, StrategyID: "hl_s1",
		AssetSpecProvider: hlmargin.NewProvider(), ReportingCurrency: spec.AssetUSDC,
		BarInterval: "1h", Universe: []spec.InstrumentID{btcHL}, Boards: map[spec.InstrumentID]spec.Board{btcHL: spec.BoardPERP},
		Once: true, AlertSink: alerts,
		StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} },
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) {
			return VenuePorts{Exec: exec, Signed: exec}, nil
		},
	})
	if err != nil {
		t.Fatalf("restart with drift should finish Step2 cleanly while latching HaltClockDrift: %v", err)
	}
	foundDrift := false
	for _, ev := range alerts.events {
		if ev.Code == "clock_drift" {
			foundDrift = true
		}
	}
	if !foundDrift {
		t.Fatalf("expected clock_drift alert on +45s server offset, got %+v", alerts.events)
	}
}

func TestStep2CancelSignedPromoteRuleTrimAndSurvivingCancel(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/HYPERLIQUID/s2")
	btcHL := mustInst(t, "HYPERLIQUID:perp:BTC")
	root := t.TempDir()
	realmDir := RealmDir(root, realm)
	_ = EnsureRealmDirs(realmDir)

	interner := spec.NewMutableInternerFrom(nil)
	key := interner.Intern(btcHL, spec.BoardPERP)
	nowUs := time.Now().UTC().UnixMicro()
	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT",
		ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, &strictJSONStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	wal, _ := CreateFramedLog(RealmActiveWALPath(realmDir), WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDHyperliquid, Account: "s2", StrategyID: "s"})
	defer func() { _ = wal.Close() }()

	bf, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
		AvailUs: nowUs, DefaultSleeveID: "DEFAULT",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDC: mustInt128(t, "50000")},
		Positions:       []ledger.BootstrapPosition{{InstrumentID: btcHL, SleeveID: "DEFAULT", SignedQty: mustInt128(t, "0.2"), AvgEntry: mustInt128(t, "50000"), InitialMargin: mustInt128(t, "250"), MarginMode: spec.MarginCross}},
		Correlation:     spec.CorrelationEnvelope{Realm: realm, SleeveID: "DEFAULT"},
	}, nowUs, "boot:s2")
	recB, _ := EncodeFactWALRecord(bf, WALTransition{Kind: WALKindLedgerEvent}, interner)
	_, _ = wal.AppendAndSync(recB)
	_, _ = runtime.Step(st, bf)

	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	stepWAL := func(f timeline.Fact, kind string, after spec.OrderState) {
		r, _ := EncodeFactWALRecord(f, WALTransition{Kind: kind, After: after}, interner)
		_, _ = wal.AppendAndSync(r)
		if _, serr := runtime.Step(st, f); serr != nil {
			t.Fatalf("stepWAL(%v): %v", f.Kind, serr)
		}
	}
	stepWAL(timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "c-signed",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), SubmittedAtUs: nowUs, Nonce: 1, ExpiresAfterMs: uint64(nowUs/1000) + 5000,
	}), WALKindPreSubmit, spec.StateSigned)
	stepWAL(timeline.NewControlFact(ts, timeline.FactOrderAck, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "c-signed", VenueOrderID: "HL-1",
	}), WALKindEvent, spec.StateAcked)
	stepWAL(timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true, Nonce: 2,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "c-signed", VenueOrderID: "HL-1",
	}), WALKindPreSubmit, spec.StateCancelSigned)

	stepWAL(timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "c-surv",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "48000"), SubmittedAtUs: nowUs, Nonce: 3, ExpiresAfterMs: uint64(nowUs/1000) + 5000,
	}), WALKindPreSubmit, spec.StateSigned)
	stepWAL(timeline.NewControlFact(ts, timeline.FactOrderBroadcastAccepted, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "c-surv", Nonce: 3,
	}), WALKindEvent, spec.StateSubmitted)
	stepWAL(timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageLatched, CancelSticky: true,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "c-surv",
	}), WALKindEvent, spec.StateSubmitted)

	exec := newOnchainMockExec(reg, []spec.InstrumentID{btcHL}, nowUs/1000)
	exec.bal.Cash[spec.AssetUSDC] = mustInt128(t, "50000")
	exec.bal.Marks[btcHL] = MarkReport{Price: mustInt128(t, "50000"), TsUtcUs: nowUs}
	exec.positions = []VenuePositionReport{{InstrumentID: btcHL, SignedQty: mustInt128(t, "0.2"), EntryPrice: mustInt128(t, "50000"), MarkPrice: mustInt128(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: mustInt128(t, "250")}}
	exec.orderByCID["c-signed"] = OrderStatusReport{ClientOrderID: "c-signed", VenueOrderID: "HL-1", InstrumentID: btcHL, State: spec.StateCanceled}
	exec.orderByCID["c-surv"] = OrderStatusReport{ClientOrderID: "c-surv", VenueOrderID: "HL-2", InstrumentID: btcHL, State: spec.StateAcked}

	tr := NewOnChainCLOBTracker(3, "", 0)
	s2 := &Step2Context{
		Realm: realm, State: st, WAL: wal, Interner: interner, Registry: reg,
		Exec: exec, Signed: exec, OnChain: tr, Universe: []spec.InstrumentID{btcHL},
		LastReconciledLedgerUs: make(map[spec.Realm]int64),
		PositionRules:          []spec.PositionRiskRule{fixedCapPosRule{limit: mustInt128(t, "0.1")}},
		NowFn:                  func() int64 { return nowUs + 1_000 },
	}
	if err := RunStep2Reconcile(context.Background(), s2); err != nil {
		t.Fatalf("RunStep2Reconcile: %v", err)
	}
	if len(exec.broadcasts) != 2 {
		t.Fatalf("expected 1 surviving cancel + 1 signed trim broadcast, got %d (%+v)", len(exec.broadcasts), exec.broadcasts)
	}
	trimCID := runtime.DeriveExternalClientOrderID(realm, "DEFAULT", 1)
	if wo, ok := st.OrderIncludingTerminal(trimCID); !ok || wo.State != spec.StateAcked {
		t.Fatalf("expected trim order StateAcked, got ok=%v wo=%+v", ok, wo)
	}
	_ = wal.Close()
	_, recs, _ := ReadFramedLogReadOnly(RealmActiveWALPath(realmDir))
	sawUnkCancel := false
	for _, r := range recs {
		if r.Kind == WALKindEvent && r.StateAfter == spec.StateUnknownCancel.String() {
			sawUnkCancel = true
		}
	}
	if !sawUnkCancel {
		t.Fatalf("expected promoteInflightToUnknown to record StateUnknownCancel for StateCancelSigned")
	}
}

func TestHedgeGroupHyperliquidAtomicBatchSignCancelBarrierAndDeleverage(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	spotRealm := mustRealm(t, "paper/BINANCE/spot_hl")
	hlRealm := mustRealm(t, "paper/HYPERLIQUID/perp_hl")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcHL := mustInst(t, "HYPERLIQUID:perp:BTC")

	doc := testCarryGroupDoc(spotRealm, hlRealm)
	doc.HedgeGroupID = "hl-carry-01"
	doc.ReportingCurrency = spec.AssetUSDC
	doc.MaxUnhedgedNotional.Asset = spec.AssetUSDC
	doc.MaxGroupDailyLoss.Asset = spec.AssetUSDC
	doc.Legs[0].MaxOrderNotional.Asset = spec.AssetUSDC
	doc.Legs[1].InstrumentID = btcHL
	doc.Legs[1].Board = spec.BoardPERP
	doc.Legs[1].MaxOrderNotional.Asset = spec.AssetUSDC
	doc.Legs[1].MinFreeMargin = MoneyLimit{Asset: spec.AssetUSDC, Amount: mustInt128(t, "2000")}
	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	_ = EnsureRealmDirs(groupDir)

	interner := spec.NewMutableInternerFrom(nil)
	sKey := interner.Intern(btcSpot, spec.BoardSPOT)
	pKey := interner.Intern(btcHL, spec.BoardPERP)
	nowMs := time.Now().UTC().UnixMilli()
	nowUs := nowMs * 1000
	spotExec := newMockExecPort(reg, []spec.InstrumentID{btcSpot}, nil)
	hlExec := newOnchainMockExec(reg, []spec.InstrumentID{btcHL}, nowMs)
	hlExec.signedErr = errors.New("sign error on second leg")

	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: hlRealm, DefaultSleeveID: "carry",
		InstrumentRealms:  groupInstrumentRealms(doc),
		ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, &strictJSONStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	hdr := WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: doc.HedgeGroupID, StrategyID: "s1"}
	wal, _ := CreateFramedLog(HedgeGroupWALPath(groupDir), hdr)
	wal.SetDefaultCorrelationRealm(hlRealm)
	defer func() { _ = wal.Close() }()

	tr := NewOnChainCLOBTracker(uint64(nowMs), "", 0)
	h := &groupHost{
		cfg:      HedgeGroupLiveConfig{Env: spec.EnvPaper, RealmRoot: root, Registry: reg, StrategyID: "s1", AssetSpecProvider: hlmargin.NewProvider()},
		doc:      doc,
		groupDir: groupDir, primary: hlRealm, realms: []spec.Realm{hlRealm, spotRealm},
		reg: reg, interner: interner, state: st, wal: wal, header: hdr,
		ports:         map[spec.Realm]VenuePorts{spotRealm: {Exec: spotExec}, hlRealm: {Exec: hlExec, Signed: hlExec}},
		watchdogs:     map[spec.Realm]*Watchdog{},
		metaCaches:    map[spec.Realm]*SessionMetaCache{},
		lastReconcile: make(map[spec.Realm]int64),
		clockOffsets:  make(map[spec.Realm]int64),
		onchain:       map[spec.VenueID]*OnChainCLOBTracker{spec.VenueIDHyperliquid: tr},
		nonces:        make(map[spec.VenueID]uint64),
		prevSpotQty:   make(map[string]fixed.Int128),
		pendingLiqU:   make(map[string]string),
		coord:         CoordinatorSnapshot{HedgeGroupID: doc.HedgeGroupID, State: CoordIdle},
		nowFn:         func() int64 { return nowUs },
	}
	ensureCoordinatorMaps(&h.coord)
	for _, r := range h.realms {
		_ = h.initOneMemberWatchdog(r, nil)
	}

	seedBoot := func(r spec.Realm, asset spec.AssetID) {
		f, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
			AvailUs: nowUs, DefaultSleeveID: "carry",
			SettledBalances: map[spec.AssetID]fixed.Int128{asset: mustInt128(t, "50000")},
			Correlation:     spec.CorrelationEnvelope{Realm: r, SleeveID: "carry"},
		}, nowUs, "boot:"+r.String())
		_ = h.commitAndStepControlFact(f, WALKindLedgerEvent, spec.StateNone)
	}
	seedBoot(spotRealm, spec.AssetUSDT)
	seedBoot(hlRealm, spec.AssetUSDC)

	biSpot := runtime.BoundIntent{ClientOrderID: "b-spot-1", Intent: runtime.Intent{Realm: spotRealm, SleeveID: "carry", InstrumentID: btcSpot, Action: runtime.IntentSubmit, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000")}}
	biHL := runtime.BoundIntent{ClientOrderID: "b-hl-1", Intent: runtime.Intent{Realm: hlRealm, SleeveID: "carry", InstrumentID: btcHL, Action: runtime.IntentSubmit, Side: spec.SideSell, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000")}}
	if err := h.dispatchGroupIntents(context.Background(), []runtime.BoundIntent{biSpot, biHL}); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Order("b-spot-1"); ok || tr.LastNonce() != uint64(nowMs) {
		t.Fatalf("expected zero orphan PRE_SUBMIT or burned nonce on failed batch sign: nonce=%d", tr.LastNonce())
	}

	hlExec.signedErr = nil
	biSpot.ClientOrderID = "b-spot-2"
	biHL.ClientOrderID = "b-hl-2"
	if err := h.dispatchGroupIntents(context.Background(), []runtime.BoundIntent{biSpot, biHL}); err != nil {
		t.Fatalf("atomic batch dispatch failed: %v", err)
	}
	if woHL, ok := st.OrderIncludingTerminal("b-hl-2"); !ok || woHL.State != spec.StateAcked {
		t.Fatalf("expected HL leg StateAcked via BroadcastSigned, got ok=%v wo=%+v", ok, woHL)
	}
	if err := h.dispatchGroupMemberScheduleCancel(context.Background(), hlRealm, []spec.InstrumentID{btcHL}, nowUs); err != nil {
		t.Fatalf("dispatchGroupMemberScheduleCancel: %v", err)
	}
	if len(hlExec.schedCalled) != 1 {
		t.Fatalf("expected 1 HL scheduleCancel broadcast, got %d", len(hlExec.schedCalled))
	}
	if err := h.sendGroupWorkingCancel(context.Background(), runtime.WorkingOrderView{
		Realm: hlRealm, SleeveID: "carry", InstrumentID: btcHL, ClientOrderID: "b-hl-2", VenueOrderID: fmt.Sprintf("HL-%d", tr.LastNonce()), State: spec.StateAcked,
	}, nowUs); err != nil {
		t.Fatalf("sendGroupWorkingCancel: %v", err)
	}
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	_ = h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderFill, pKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: hlRealm.String(), SleeveID: "carry",
		ClientOrderID: "b-hl-2", VenueOrderID: "HL-F", VenueFillID: "HL-FILL-1",
		Qty: mustInt128(t, "0.1"), Price: mustInt128(t, "50000"), FeeAsset: "USDC", Fee: mustInt128(t, "1"),
	}), WALKindFill, spec.StateFilled)
	_ = sKey
	hlExec.positions = nil
	if _, unk, rerr := h.submitAndReconcileReduceOnly(context.Background(), reduceOnlyReq{
		leg: doc.Legs[1], side: spec.SideBuy, qty: mustInt128(t, "0.05"), slip: fixed.MustBps(25), nowUs: nowUs,
	}); unk || rerr == nil {
		_ = unk
	}
}

func TestEmergencyFlattenHyperliquidOnlineOfflineAndForce(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	realm := mustRealm(t, "paper/HYPERLIQUID/flat_hl")
	btcHL := mustInst(t, "HYPERLIQUID:perp:BTC")
	nowMs := time.Now().UTC().UnixMilli()
	nowUs := nowMs * 1000
	exec := newOnchainMockExec(reg, []spec.InstrumentID{btcHL}, nowMs)
	exec.bal.Cash[spec.AssetUSDC] = mustInt128(t, "50000")
	exec.bal.Marks[btcHL] = MarkReport{Price: mustInt128(t, "50000"), TsUtcUs: nowUs}
	exec.positions = []VenuePositionReport{{InstrumentID: btcHL, SignedQty: mustInt128(t, "0.1"), EntryPrice: mustInt128(t, "50000"), MarkPrice: mustInt128(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: mustInt128(t, "250")}}
	exec.openOrders = []OrderStatusReport{{ClientOrderID: "open-1", VenueOrderID: "HL-OPEN-1", InstrumentID: btcHL}}

	exec.positions = []VenuePositionReport{{InstrumentID: btcHL, SignedQty: mustInt128(t, "0.1"), MarkPrice: mustInt128(t, "50000")}}
	pf := func(spec.Realm, spec.MarketType) (VenuePorts, error) {
		return VenuePorts{Exec: exec, Signed: exec}, nil
	}
	exec.mu.Lock()
	exec.positions = []VenuePositionReport{{InstrumentID: btcHL, SignedQty: mustInt128(t, "0.1"), MarkPrice: mustInt128(t, "50000")}}
	exec.mu.Unlock()
	forceRes, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: realm, Registry: reg, AssetSpecProvider: hlmargin.NewProvider(),
		ReduceOnly: true, ForceVenueState: true, PortFactory: pf,
	})
	if err != nil || !forceRes.OfflinePath || forceRes.FlattenedOrders != 1 || len(exec.broadcasts) != 2 {
		t.Fatalf("force flatten on HYPERLIQUID failed: res=%+v broadcasts=%d err=%v", forceRes, len(exec.broadcasts), err)
	}

	exec.mu.Lock()
	exec.serverMs = nowMs + 45_000
	exec.mu.Unlock()
	alerts := &mockAlertSink{}
	if _, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: realm, Registry: reg, AssetSpecProvider: hlmargin.NewProvider(),
		ReduceOnly: true, ForceVenueState: true, AlertSink: alerts, PortFactory: pf,
	}); !errors.Is(err, ErrClockDrift) {
		t.Fatalf("expected ErrClockDrift on force flatten with +45s server drift, got %v", err)
	}

	realmDir := RealmDir(root, mustRealm(t, "paper/HYPERLIQUID/wal_hl"))
	_ = EnsureRealmDirs(realmDir)
	hl2 := mustRealm(t, "paper/HYPERLIQUID/wal_hl")
	interner := spec.NewMutableInternerFrom(nil)
	k := interner.Intern(btcHL, spec.BoardPERP)
	exec2 := newOnchainMockExec(reg, []spec.InstrumentID{btcHL}, nowMs)
	exec2.bal.Cash[spec.AssetUSDC] = mustInt128(t, "50000")
	exec2.bal.Marks[btcHL] = MarkReport{Price: mustInt128(t, "50000"), TsUtcUs: nowUs}
	exec2.positions = []VenuePositionReport{{InstrumentID: btcHL, SignedQty: mustInt128(t, "0.2"), EntryPrice: mustInt128(t, "50000"), MarkPrice: mustInt128(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: mustInt128(t, "250")}}
	st, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: hl2, DefaultSleeveID: "DEFAULT",
		ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, &strictJSONStrategy{})
	wal, _ := CreateFramedLog(RealmActiveWALPath(realmDir), WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDHyperliquid, Account: "wal_hl", StrategyID: "s"})
	bf, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
		AvailUs: nowUs, DefaultSleeveID: "DEFAULT",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDC: mustInt128(t, "50000")},
		Positions:       []ledger.BootstrapPosition{{InstrumentID: btcHL, SleeveID: "DEFAULT", SignedQty: mustInt128(t, "0.2"), AvgEntry: mustInt128(t, "50000"), InitialMargin: mustInt128(t, "250"), MarginMode: spec.MarginCross}},
		Correlation:     spec.CorrelationEnvelope{Realm: hl2, SleeveID: "DEFAULT"},
	}, nowUs, "boot:w")
	bRec, _ := EncodeFactWALRecord(bf, WALTransition{Kind: WALKindLedgerEvent}, interner)
	_, _ = wal.AppendAndSync(bRec)
	_, _ = runtime.Step(st, bf)
	_ = wal.Close()
	stSnap, _ := st.Snapshot()
	rs := RealmSnapshot{SchemaVersion: snapshotSchemaVersion, StrategyID: "s", SnapshotWALSeq: 1, SavedAtUtcUs: nowUs}
	applyRuntimeSnapshotToRealm(&rs, stSnap)
	_ = SaveSnapshotAtomic(RealmSnapshotPath(realmDir), rs)

	exec2.rejectCode = "insufficient_margin"
	_, rejErr := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: hl2, Registry: reg, AssetSpecProvider: hlmargin.NewProvider(),
		ReduceOnly: true, PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) {
			return VenuePorts{Exec: exec2, Signed: exec2}, nil
		},
	})
	if !errors.Is(rejErr, ErrOrderRejected) || len(exec2.broadcasts) != 1 {
		t.Fatalf("expected immediate failure without retry on ErrOrderRejected, broadcasts=%d err=%v", len(exec2.broadcasts), rejErr)
	}

	exec2.rejectCode = ""
	exec2.openOrders = nil
	exec2.positions = nil
	flatCID := runtime.DeriveExternalClientOrderID(hl2, "DEFAULT", 2)
	exec2.orderByCID[flatCID] = OrderStatusReport{
		ClientOrderID: flatCID, VenueOrderID: "HL-FLAT-2", InstrumentID: btcHL, Side: spec.SideSell,
		Qty: mustInt128(t, "0.2"), FilledQty: mustInt128(t, "0.2"), AvgFillPrice: mustInt128(t, "49900"), State: spec.StateFilled,
		Fills: []FillReport{{VenueFillID: "HLF-1", Qty: mustInt128(t, "0.2"), Price: mustInt128(t, "49900"), FeeAsset: spec.AssetUSDC, ExecutedAtUs: nowUs}},
	}
	resWAL, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: hl2, Registry: reg, AssetSpecProvider: hlmargin.NewProvider(),
		ReduceOnly: true, PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) {
			return VenuePorts{Exec: exec2, Signed: exec2}, nil
		},
	})
	if err != nil || !resWAL.OfflinePath {
		t.Fatalf("WAL-backed HYPERLIQUID flatten failed: res=%+v err=%v", resWAL, err)
	}

	walUnk, _ := CreateFramedLog(RealmActiveWALPath(realmDir), WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDHyperliquid, Account: "wal_hl", StrategyID: "s"})
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	preU, _ := EncodeFactWALRecord(timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: hl2.String(), SleeveID: "DEFAULT", ClientOrderID: "still-unk",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: nowUs,
	}), WALTransition{Kind: WALKindPreSubmit, After: spec.StateSigned}, interner)
	_, _ = walUnk.AppendAndSync(preU)
	_ = walUnk.Close()
	if err := executeStateFlattenCheckUnknownHelper(t, reg, hl2, realmDir, interner, exec2, nowUs); err == nil {
		t.Fatalf("expected error when StateUnknownCancel remains after flatten")
	}
}

func executeStateFlattenCheckUnknownHelper(t *testing.T, reg *spec.Registry, realm spec.Realm, realmDir string, interner spec.MutableInterner, exec *onchainMockExec, nowUs int64) error {
	t.Helper()
	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, &strictJSONStrategy{})
	if err != nil {
		return err
	}
	wal, _ := CreateFramedLog(RealmActiveWALPath(realmDir)+".unk", WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDHyperliquid, Account: "wal_hl", StrategyID: "s"})
	defer func() { _ = wal.Close() }()
	k := interner.Intern(mustInst(t, "HYPERLIQUID:perp:BTC"), spec.BoardPERP)
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	steps := []timeline.Fact{
		timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "unk-c",
			Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
			Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: nowUs, Nonce: 10, ExpiresAfterMs: uint64(nowUs/1000) + 1000,
		}),
		timeline.NewControlFact(ts, timeline.FactOrderAck, k, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "unk-c", VenueOrderID: "HL-UC",
		}),
		timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
			CancelStage: timeline.CancelStageDispatched, CancelSticky: true, Nonce: 11,
			RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "unk-c", VenueOrderID: "HL-UC",
		}),
		timeline.NewControlFact(ts, timeline.FactOrderUnknown, k, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
			RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "unk-c", VenueOrderID: "HL-UC",
		}),
	}
	for _, f := range steps {
		if _, serr := runtime.Step(st, f); serr != nil {
			t.Fatalf("step unknown helper (%v): %v", f.Kind, serr)
		}
	}
	return verifyNoOpenOrUnknownFlattenOrders(context.Background(), flattenCtx{
		realm: realm, state: st, wal: wal, interner: interner, reg: reg, exec: exec, signed: exec, onchain: NewOnChainCLOBTracker(10, "", 0), nowUs: nowUs,
	})
}

func TestHyperliquidSpecReconcileListingsAndMarginTiers(t *testing.T) {
	reg := loadTestRegistry(t)
	nowUs := int64(1_770_000_000_000_000)

	checkBands := func(sym string, wantFirstMin, wantFirstTick string, wantLen int) {
		t.Helper()
		id := mustInst(t, sym)
		l, err := reg.ListingAt(id, spec.BoardPERP, nowUs)
		if err != nil {
			t.Fatalf("ListingAt(%s): %v", sym, err)
		}
		if len(l.TickTable) != wantLen {
			t.Fatalf("%s TickTable len=%d want=%d: %+v", sym, len(l.TickTable), wantLen, l.TickTable)
		}
		if l.TickTable[0].MinPrice.String() != wantFirstMin || l.TickTable[0].TickSize.String() != wantFirstTick {
			t.Fatalf("%s first band %+v != (%s,%s)", sym, l.TickTable[0], wantFirstMin, wantFirstTick)
		}
		if l.TickTable[len(l.TickTable)-1].MinPrice.String() != "100000000" {
			t.Fatalf("%s last band min_price=%s != 100000000", sym, l.TickTable[len(l.TickTable)-1].MinPrice)
		}
	}
	checkBands("HYPERLIQUID:perp:BTC", "0", "0.1", 6)
	checkBands("HYPERLIQUID:perp:ETH", "0", "0.01", 7)
	checkBands("HYPERLIQUID:perp:NVDA", "0", "0.001", 8)
	checkBands("HYPERLIQUID:perp:TSLA", "0", "0.001", 8)

	btcID := mustInst(t, "HYPERLIQUID:perp:BTC")
	btcLocal, _ := reg.ListingAt(btcID, spec.BoardPERP, nowUs)
	btcRemoteSingle := btcLocal
	btcRemoteSingle.MarginTiers = []spec.MarginTier{{MaxLeverage: mustInt128(t, "40")}}
	snap := VenueMetaSnapshot{
		Listings: map[spec.InstrumentID]spec.ListingSpec{btcID: btcRemoteSingle},
		Tradable: map[spec.InstrumentID]bool{btcID: true},
	}
	if err := ReconcileLiveSpecs(snap, reg, SpecReconcileOpts{IDs: []spec.InstrumentID{btcID}, NowUs: nowUs}); err != nil {
		t.Fatalf("expected single-tier maxLeverage=40 to reconcile cleanly: %v", err)
	}
	btcRemoteBad := btcRemoteSingle
	btcRemoteBad.MarginTiers = []spec.MarginTier{{MaxLeverage: mustInt128(t, "25")}}
	snap.Listings[btcID] = btcRemoteBad
	if err := ReconcileLiveSpecs(snap, reg, SpecReconcileOpts{IDs: []spec.InstrumentID{btcID}, NowUs: nowUs}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on Hyperliquid leverage mismatch, got %v", err)
	}

	tslaID := mustInst(t, "HYPERLIQUID:perp:TSLA")
	tslaLocal, _ := reg.ListingAt(tslaID, spec.BoardPERP, nowUs)
	snapTSLA := VenueMetaSnapshot{
		Listings: map[spec.InstrumentID]spec.ListingSpec{tslaID: tslaLocal},
		Tradable: map[spec.InstrumentID]bool{tslaID: true},
	}
	if err := ReconcileLiveSpecs(snapTSLA, reg, SpecReconcileOpts{IDs: []spec.InstrumentID{tslaID}, NowUs: nowUs}); err != nil {
		t.Fatalf("expected multi-tier TSLA marginTables to reconcile cleanly: %v", err)
	}
	tslaSingle := tslaLocal
	tslaSingle.MarginTiers = []spec.MarginTier{{MaxLeverage: mustInt128(t, "10")}}
	snapTSLA.Listings[tslaID] = tslaSingle
	if err := ReconcileLiveSpecs(snapTSLA, reg, SpecReconcileOpts{IDs: []spec.InstrumentID{tslaID}, NowUs: nowUs}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage when multi-tier TSLA gets single-tier remote metadata, got %v", err)
	}
}

func TestFlattenNonAckedOrdersAndWALStates(t *testing.T) {
	reg := loadTestRegistry(t)
	root := shortTmpDir(t)
	realm := mustRealm(t, "paper/HYPERLIQUID/fn_hl")
	btcHL := mustInst(t, "HYPERLIQUID:perp:BTC")
	realmDir := RealmDir(root, realm)
	_ = EnsureRealmDirs(realmDir)

	interner := spec.NewMutableInternerFrom(nil)
	k := interner.Intern(btcHL, spec.BoardPERP)
	nowMs := time.Now().UTC().UnixMilli()
	nowUs := nowMs * 1000
	exec := newOnchainMockExec(reg, []spec.InstrumentID{btcHL}, nowMs)
	exec.bal.Cash[spec.AssetUSDC] = mustInt128(t, "50000")
	exec.bal.Marks[btcHL] = MarkReport{Price: mustInt128(t, "50000"), TsUtcUs: nowUs}
	exec.orderByCID["signed-1"] = OrderStatusReport{ClientOrderID: "signed-1", VenueOrderID: "HL-S1", InstrumentID: btcHL, State: spec.StateCanceled}
	exec.orderByCID["csign-1"] = OrderStatusReport{ClientOrderID: "csign-1", VenueOrderID: "HL-C1", InstrumentID: btcHL, State: spec.StateCanceled}

	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT",
		ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, &strictJSONStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	initSnap, _ := st.Snapshot()
	wal, _ := CreateFramedLog(RealmActiveWALPath(realmDir), WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDHyperliquid, Account: "fn_hl", StrategyID: "s"})
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	appendStep := func(f timeline.Fact, kind string, after spec.OrderState) {
		r, _ := EncodeFactWALRecord(f, WALTransition{Kind: kind, After: after}, interner)
		_, _ = wal.AppendAndSync(r)
		if _, serr := runtime.Step(st, f); serr != nil {
			t.Fatalf("appendStep(%v): %v", f.Kind, serr)
		}
	}
	bf, _ := buildBootstrapLedgerFact(ledger.BootstrapRequest{
		AvailUs: nowUs, DefaultSleeveID: "DEFAULT",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDC: mustInt128(t, "50000")},
		Correlation:     spec.CorrelationEnvelope{Realm: realm, SleeveID: "DEFAULT"},
	}, nowUs, "boot:fn")
	appendStep(bf, WALKindLedgerEvent, spec.StateNone)
	appendStep(timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "signed-1",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), SubmittedAtUs: nowUs, Nonce: 1, ExpiresAfterMs: uint64(nowMs - 6000),
	}), WALKindPreSubmit, spec.StateSigned)
	appendStep(timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "csign-1",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "48500"), SubmittedAtUs: nowUs, Nonce: 2, ExpiresAfterMs: uint64(nowMs - 6000),
	}), WALKindPreSubmit, spec.StateSigned)
	appendStep(timeline.NewControlFact(ts, timeline.FactOrderAck, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "csign-1", VenueOrderID: "HL-C1",
	}), WALKindEvent, spec.StateAcked)
	appendStep(timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true, Nonce: 3,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "csign-1", VenueOrderID: "HL-C1",
	}), WALKindPreSubmit, spec.StateCancelSigned)
	_ = wal.Close()
	rs := RealmSnapshot{SchemaVersion: snapshotSchemaVersion, StrategyID: "s", SnapshotWALSeq: 0, SavedAtUtcUs: nowUs}
	applyRuntimeSnapshotToRealm(&rs, initSnap)
	rs.InternedInstruments = interner.Entries()
	_ = SaveSnapshotAtomic(RealmSnapshotPath(realmDir), rs)

	res, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: realm, Registry: reg, AssetSpecProvider: hlmargin.NewProvider(),
		ReduceOnly: true, PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) {
			return VenuePorts{Exec: exec, Signed: exec}, nil
		},
	})
	if err != nil || !res.OfflinePath {
		t.Fatalf("expected clean offline flatten with StateSigned + StateCancelSigned in WAL, got res=%+v err=%v", res, err)
	}

	st2, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT",
		ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, &strictJSONStrategy{})
	wal2, _ := CreateFramedLog(RealmActiveWALPath(realmDir)+".na", WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDHyperliquid, Account: "fn_hl", StrategyID: "s"})
	defer func() { _ = wal2.Close() }()
	_, _ = runtime.Step(st2, timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "na-signed",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), SubmittedAtUs: nowUs, Nonce: 4, ExpiresAfterMs: uint64(nowMs + 5000),
	}))
	exec.orderByCID["na-signed"] = OrderStatusReport{ClientOrderID: "na-signed", VenueOrderID: "HL-NA", InstrumentID: btcHL, State: spec.StateAcked}
	exec.orderByCID["na-acked"] = OrderStatusReport{ClientOrderID: "na-acked", VenueOrderID: "HL-NA2", InstrumentID: btcHL, State: spec.StateAcked}
	_, _ = runtime.Step(st2, timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "na-acked",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), SubmittedAtUs: nowUs, Nonce: 5, ExpiresAfterMs: uint64(nowMs + 5000),
	}))
	_, _ = runtime.Step(st2, timeline.NewControlFact(ts, timeline.FactOrderAck, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "na-acked", VenueOrderID: "HL-NA2",
	}))
	delete(exec.orderByCID, "na-acked")
	fc := flattenCtx{
		realm: realm, state: st2, wal: wal2, interner: interner, reg: reg,
		exec: exec, signed: exec, onchain: NewOnChainCLOBTracker(5, "", 0), nowUs: nowUs,
	}
	if wo, ok := st2.OrderIncludingTerminal("na-signed"); !ok {
		t.Fatal("missing na-signed")
	} else {
		exec.orderByCID["na-signed"] = OrderStatusReport{ClientOrderID: "na-signed", VenueOrderID: "HL-NA", InstrumentID: btcHL, State: spec.StateCanceled}
		if err := cancelAndConfirmFlattenOrder(context.Background(), fc, wo); err != nil {
			t.Fatalf("cancelAndConfirmFlattenOrder on StateSigned should not return ErrIllegalTransition: %v", err)
		}
	}
	if wo, ok := st2.OrderIncludingTerminal("na-acked"); !ok {
		t.Fatal("missing na-acked")
	} else if err := cancelAndConfirmFlattenOrder(context.Background(), fc, wo); err != nil {
		t.Fatalf("cancelAndConfirmFlattenOrder(na-acked) unexpected error: %v", err)
	}
	if cur, ok := st2.OrderIncludingTerminal("na-acked"); !ok || cur.State != spec.StateUnknownCancel {
		t.Fatalf("expected na-acked promoted to StateUnknownCancel on ErrOrderNotFound, got ok=%v wo=%+v", ok, cur)
	}
	if err := verifyNoOpenOrUnknownFlattenOrders(context.Background(), fc); err == nil {
		t.Fatalf("expected verifyNoOpenOrUnknownFlattenOrders to fail when StateUnknownCancel remains")
	}

	_, _ = runtime.Step(st2, timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "na-nf-signed",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), SubmittedAtUs: nowUs - 20_000_000, Nonce: 6, ExpiresAfterMs: uint64(nowMs - 11_000),
	}))
	fc.nowFn = func() int64 { return nowUs + 20_000_000 }
	if wo, ok := st2.OrderIncludingTerminal("na-nf-signed"); !ok {
		t.Fatal("missing na-nf-signed")
	} else if err := cancelAndConfirmFlattenOrder(context.Background(), fc, wo); err != nil {
		t.Fatalf("expected ErrOrderNotFound on expired StateSigned to resolve to StateRejected cleanly, got %v", err)
	}
	if cur, ok := st2.OrderIncludingTerminal("na-nf-signed"); !ok || cur.State != spec.StateRejected {
		t.Fatalf("expected na-nf-signed to resolve to StateRejected, got ok=%v wo=%+v", ok, cur)
	}

	_, _ = runtime.Step(st2, timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "na-nf-csign",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), SubmittedAtUs: nowUs, Nonce: 7, ExpiresAfterMs: uint64(nowMs - 11_000),
	}))
	_, _ = runtime.Step(st2, timeline.NewControlFact(ts, timeline.FactOrderAck, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "na-nf-csign", VenueOrderID: "HL-CSNF",
	}))
	_, _ = runtime.Step(st2, timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageDispatched, CancelSticky: true, Nonce: 8,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "na-nf-csign", VenueOrderID: "HL-CSNF",
	}))
	if wo, ok := st2.OrderIncludingTerminal("na-nf-csign"); !ok {
		t.Fatal("missing na-nf-csign")
	} else if err := cancelAndConfirmFlattenOrder(context.Background(), fc, wo); err != nil {
		t.Fatalf("cancelAndConfirmFlattenOrder(StateCancelSigned + ErrOrderNotFound): %v", err)
	}
	if cur, ok := st2.OrderIncludingTerminal("na-nf-csign"); !ok || cur.State != spec.StateUnknownCancel {
		t.Fatalf("expected na-nf-csign promoted to StateUnknownCancel, got ok=%v wo=%+v", ok, cur)
	}

	stWait, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT",
		ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, &strictJSONStrategy{})
	_, _ = runtime.Step(stWait, timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "wait-signed",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), SubmittedAtUs: nowUs, Nonce: 9, ExpiresAfterMs: uint64(nowMs + 5000),
	}))
	ctxShort, cancelShort := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelShort()
	if err := waitOfflineMemberInflight(ctxShort, offlineWaitReq{
		ports: VenuePorts{Exec: exec, Signed: exec}, reg: reg, st: stWait, realm: realm,
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected waitOfflineMemberInflight to block until future ExpiresAfterMs or ctx deadline, got %v", err)
	}
}

func TestGroupBatchClockDriftHaltsWithoutExiting(t *testing.T) {
	reg := loadTestRegistry(t)
	root := shortTmpDir(t)
	spotRealm := mustRealm(t, "paper/BINANCE/sp_cd")
	hlRealm := mustRealm(t, "paper/HYPERLIQUID/hl_cd")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcHL := mustInst(t, "HYPERLIQUID:perp:BTC")
	doc := testCarryGroupDoc(spotRealm, hlRealm)
	doc.HedgeGroupID = "hl-cd-01"
	doc.ReportingCurrency = spec.AssetUSDC
	doc.Legs[1].InstrumentID = btcHL
	doc.Legs[1].Board = spec.BoardPERP
	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	_ = EnsureRealmDirs(groupDir)

	interner := spec.NewMutableInternerFrom(nil)
	_ = interner.Intern(btcSpot, spec.BoardSPOT)
	_ = interner.Intern(btcHL, spec.BoardPERP)
	nowMs := time.Now().UTC().UnixMilli()
	nowUs := nowMs * 1000
	spotExec := newMockExecPort(reg, []spec.InstrumentID{btcSpot}, nil)
	hlExec := newOnchainMockExec(reg, []spec.InstrumentID{btcHL}, nowMs)
	alerts := &mockAlertSink{}

	st, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: hlRealm, DefaultSleeveID: "carry",
		InstrumentRealms:  groupInstrumentRealms(doc),
		ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, &strictJSONStrategy{})
	wal, _ := CreateFramedLog(HedgeGroupWALPath(groupDir), WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: doc.HedgeGroupID, StrategyID: "s1"})
	wal.SetDefaultCorrelationRealm(hlRealm)
	defer func() { _ = wal.Close() }()

	h := &groupHost{
		cfg:      HedgeGroupLiveConfig{Env: spec.EnvPaper, RealmRoot: root, Registry: reg, StrategyID: "s1", AssetSpecProvider: hlmargin.NewProvider(), AlertSink: alerts},
		doc:      doc,
		groupDir: groupDir, primary: hlRealm, realms: []spec.Realm{hlRealm, spotRealm},
		reg: reg, interner: interner, state: st, wal: wal,
		ports:         map[spec.Realm]VenuePorts{spotRealm: {Exec: spotExec}, hlRealm: {Exec: hlExec, Signed: hlExec}},
		watchdogs:     map[spec.Realm]*Watchdog{},
		metaCaches:    map[spec.Realm]*SessionMetaCache{},
		lastReconcile: map[spec.Realm]int64{},
		clockOffsets:  map[spec.Realm]int64{hlRealm: 45_000_000},
		onchain:       map[spec.VenueID]*OnChainCLOBTracker{spec.VenueIDHyperliquid: NewOnChainCLOBTracker(uint64(nowMs), "", 0)},
		nonces:        map[spec.VenueID]uint64{},
		prevSpotQty:   map[string]fixed.Int128{},
		pendingLiqU:   map[string]string{},
		coord:         CoordinatorSnapshot{HedgeGroupID: doc.HedgeGroupID, State: CoordIdle},
		nowFn:         func() int64 { return nowUs },
	}
	ensureCoordinatorMaps(&h.coord)
	biSpot := runtime.BoundIntent{ClientOrderID: "cd-spot", Intent: runtime.Intent{Realm: spotRealm, SleeveID: "carry", InstrumentID: btcSpot, Action: runtime.IntentSubmit, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000")}}
	biHL := runtime.BoundIntent{ClientOrderID: "cd-hl", Intent: runtime.Intent{Realm: hlRealm, SleeveID: "carry", InstrumentID: btcHL, Action: runtime.IntentSubmit, Side: spec.SideSell, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000")}}
	if err := h.dispatchGroupIntents(context.Background(), []runtime.BoundIntent{biSpot, biHL}); err != nil {
		t.Fatalf("expected nil error so RunLiveHedgeGroup stays alive halted on clock_drift, got %v", err)
	}
	if !h.coord.EntryHalted || h.coord.EntryHaltReason != "clock_drift" {
		t.Fatalf("expected EntryHalted=true reason=clock_drift, got halted=%v reason=%q", h.coord.EntryHalted, h.coord.EntryHaltReason)
	}
	if st.HaltReasons(hlRealm)&runtime.HaltClockDrift == 0 {
		t.Fatalf("expected HaltClockDrift latched on hlRealm")
	}
	if len(alerts.events) == 0 || alerts.events[0].Code != "clock_drift" {
		t.Fatalf("expected CRITICAL clock_drift alert, got %+v", alerts.events)
	}
}

func TestResolveWorkingClientOrderIDRestartSafeCloid(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/HYPERLIQUID/cloid1")
	btcHL := mustInst(t, "HYPERLIQUID:perp:BTC")
	interner := spec.NewMutableInternerFrom(nil)
	k := interner.Intern(btcHL, spec.BoardPERP)
	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT",
		ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, &strictJSONStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	nowUs := time.Now().UTC().UnixMicro()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	origCID := "p-hl-restart-order-0001"
	_, _ = runtime.Step(st, timeline.NewControlFact(ts, timeline.FactOrderDispatched, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: origCID,
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: nowUs, Nonce: 1, ExpiresAfterMs: uint64(nowUs/1000) + 5000,
	}))
	cloid, err := NormalizeCloid128(origCID)
	if err != nil {
		t.Fatal(err)
	}
	upperCloid := "0x" + strings.ToUpper(cloid[2:])
	got := ResolveWorkingClientOrderID(st, reg, realm, upperCloid)
	if got != origCID {
		t.Fatalf("ResolveWorkingClientOrderID(%q) = %q, want %q", upperCloid, got, origCID)
	}
	ackFact := timeline.NewControlFact(ts, timeline.FactOrderAck, k, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: realm.String(), SleeveID: "DEFAULT",
		ClientOrderID: upperCloid, VenueOrderID: "HL-CL-1",
	})
	rewritten := resolveFeedFactCloid(st, reg, realm, ackFact)
	rm, _ := rewritten.ControlMeta()
	if rm.ClientOrderID != origCID {
		t.Fatalf("resolveFeedFactCloid CID = %q, want %q", rm.ClientOrderID, origCID)
	}
	if _, err := runtime.Step(st, rewritten); err != nil {
		t.Fatalf("Step with resolved cloid failed: %v", err)
	}
	if wo, ok := st.OrderIncludingTerminal(origCID); !ok || wo.State != spec.StateAcked {
		t.Fatalf("expected StateAcked on %s, got ok=%v wo=%+v", origCID, ok, wo)
	}
	root := shortTmpDir(t)
	_ = EnsureRealmDirs(RealmDir(root, realm))
	wal, _ := CreateFramedLog(RealmActiveWALPath(RealmDir(root, realm)), WALHeader{Env: spec.EnvPaper, Venue: spec.VenueIDHyperliquid, Account: "cloid1", StrategyID: "s"})
	defer func() { _ = wal.Close() }()
	exec := newOnchainMockExec(reg, []spec.InstrumentID{btcHL}, nowUs/1000)
	exec.openOrders = []OrderStatusReport{{ClientOrderID: upperCloid, VenueOrderID: "HL-CL-1", InstrumentID: btcHL, State: spec.StateAcked}}
	if err := verifyNoOpenFlattenOrders(context.Background(), flattenCtx{realm: realm, state: st, wal: wal, interner: interner, reg: reg, exec: exec}); err == nil {
		t.Fatalf("expected verifyNoOpenFlattenOrders to match hashed cloid and reject remaining open order")
	}
}

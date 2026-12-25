package execution

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestAll12LedgerEventKindsAndFXLookup(t *testing.T) {
	kinds := []string{
		"funding", "corp_action", "settlement_matured", "daily_rollover", "bootstrap",
		"external_cashflow", "baseline_cashflow_adjust", "interest_settled", "borrow_fee_settled",
		"isolated_collateral_adjusted", "insurance_clearance", "liquidation_or_adl",
	}
	for _, k := range kinds {
		if !isValidLedgerEventKind(k) {
			t.Fatalf("expected valid ledger kind %q", k)
		}
		if k == "baseline_cashflow_adjust" && isVenueDowntimeLedgerKind(k) {
			t.Fatalf("baseline_cashflow_adjust must not be valid venue downtime kind")
		}
	}
	if isValidLedgerEventKind("bogus") {
		t.Fatalf("expected invalid kind rejected")
	}

	fx := NewFXLookup(map[string]runtime.FXSnapshot{
		"USD/KRW": {Rate: mustInt128(t, "1350"), TsUtcUs: 1_000_000},
	}, 1_000_000)
	if v, err := ConvertViaFX(mustInt128(t, "100"), spec.AssetUSD, spec.AssetUSD, fx); err != nil || v.Cmp(mustInt128(t, "100")) != 0 {
		t.Fatalf("identity FX failed: v=%s err=%v", v, err)
	}
	if v, err := ConvertViaFX(mustInt128(t, "2"), spec.AssetUSD, spec.AssetKRW, fx); err != nil || v.Cmp(mustInt128(t, "2700")) != 0 {
		t.Fatalf("direct FX failed: v=%s err=%v", v, err)
	}
	if v, err := ConvertViaFX(mustInt128(t, "2700"), spec.AssetKRW, spec.AssetUSD, fx); err != nil || v.Cmp(mustInt128(t, "1.999999998")) != 0 {
		t.Fatalf("inverse FX failed: v=%s err=%v", v, err)
	}
	if _, err := ConvertViaFX(mustInt128(t, "1"), spec.AssetID("EUR"), spec.AssetKRW, fx); err == nil {
		t.Fatalf("expected missing FX pair error")
	}
}

func TestBootstrapFromBroker5Rules(t *testing.T) {
	reg := loadTestRegistry(t)
	krxRealm := mustRealm(t, "live/KRX/acct1")
	id := mustInst(t, "KRX:equity:005930")
	exec := newMockExecPort(reg, []spec.InstrumentID{id}, map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI})

	realmDir := RealmDir(t.TempDir(), krxRealm)
	if err := CheckRealmEmptyForBootstrap(realmDir); err != nil {
		t.Fatalf("empty realm should pass: %v", err)
	}
	_ = EnsureRealmDirs(realmDir)
	_ = SaveSnapshotAtomic(RealmSnapshotPath(realmDir), RealmSnapshot{})
	if err := CheckRealmEmptyForBootstrap(realmDir); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on non-empty realm, got %v", err)
	}

	exec.openOrders = []OrderStatusReport{{ClientOrderID: "c1"}}
	if _, _, err := BuildBootstrapFromBroker(context.Background(), exec, BootstrapBuildReq{Realm: krxRealm, Registry: reg}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage with open orders, got %v", err)
	}
	exec.openOrders = nil

	exec.bal.Cash[spec.AssetKRW] = mustInt128(t, "1000000")
	exec.bal.ProjectedTotal[spec.AssetKRW] = mustInt128(t, "1200000")
	if _, _, err := BuildBootstrapFromBroker(context.Background(), exec, BootstrapBuildReq{Realm: krxRealm, Registry: reg}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected KIS cash != projected_total failure, got %v", err)
	}
	exec.bal.ProjectedTotal[spec.AssetKRW] = mustInt128(t, "1000000")
	exec.bal.Marks[id] = MarkReport{Price: mustInt128(t, "70000")}
	req, _, err := BuildBootstrapFromBroker(context.Background(), exec, BootstrapBuildReq{
		Realm: krxRealm, DefaultSleeveID: "DEFAULT", Universe: []spec.InstrumentID{id},
		Boards: map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI}, Registry: reg, NowUs: 1_770_000_000_000_000,
	})
	if err != nil || req.SettledBalances[spec.AssetKRW].Cmp(mustInt128(t, "1000000")) != 0 {
		t.Fatalf("valid KIS bootstrap failed: req=%+v err=%v", req, err)
	}

	exec.bal.Cash[spec.AssetKRW] = fixed.Int128{}
	exec.bal.ProjectedTotal = map[spec.AssetID]fixed.Int128{}
	if err := VerifyBrokerFlatWhenNotBootstrapping(context.Background(), exec, []spec.InstrumentID{id}); err != nil {
		t.Fatalf("flat broker verify failed: %v", err)
	}
	exec.positions = []VenuePositionReport{{InstrumentID: id, SignedQty: mustInt128(t, "10")}}
	if err := VerifyBrokerFlatWhenNotBootstrapping(context.Background(), exec, []spec.InstrumentID{id}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage for non-flat broker, got %v", err)
	}

	binRealm := mustRealm(t, "live/BINANCE/perp")
	perpID := mustInst(t, "BINANCE:perp:BTCUSDT")
	binExec := newMockExecPort(reg, []spec.InstrumentID{perpID}, nil)
	binExec.bal.Cash[spec.AssetUSDT] = mustInt128(t, "50000")
	binExec.positions = []VenuePositionReport{{
		InstrumentID: perpID, SignedQty: fixed.ScaleInt128, EntryPrice: mustInt128(t, "50000"),
		MarkPrice: mustInt128(t, "50000"), MarginMode: spec.MarginCross,
	}}
	binReq, _, err := BuildBootstrapFromBroker(context.Background(), binExec, BootstrapBuildReq{
		Realm: binRealm, DefaultSleeveID: "DEFAULT", Universe: []spec.InstrumentID{perpID}, Registry: reg, NowUs: 1_770_000_000_000_000,
	})
	if err != nil || len(binReq.Positions) != 1 || binReq.Positions[0].InitialMargin.Sign() <= 0 {
		t.Fatalf("Binance cross perp bootstrap failed: req=%+v err=%v", binReq, err)
	}
}

func TestStep2ReconcileQueryNotFoundUnattributedAndFees(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "live/KRX/acct1")
	id := mustInst(t, "KRX:equity:005930")
	boards := map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI}
	interner := spec.NewMutableInternerFrom(nil)
	key := interner.Intern(id, spec.BoardKOSPI)

	nowUs := int64(1_770_000_000_000_000)
	dir := RealmDir(t.TempDir(), realm)
	_ = EnsureRealmDirs(dir)
	wal, _ := CreateFramedLog(RealmActiveWALPath(dir), WALHeader{Env: spec.EnvLive, Venue: spec.VenueIDKRX, Account: "acct1", StrategyID: "s1"})
	defer func() { _ = wal.Close() }()

	st, _ := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner, DefaultRealm: realm,
		DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetKRW,
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{realm: {spec.AssetKRW: mustInt128(t, "1000000")}},
	}, &intentScriptStrategy{specJSON: "{}"})

	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	_, _ = runtime.Step(st, timeline.NewHorizonWatermarkFact(ts, 0, true))
	exec := newMockExecPort(reg, []spec.InstrumentID{id}, boards)
	exec.bal.Cash[spec.AssetKRW] = mustInt128(t, "1000000")
	exec.bal.ProjectedTotal[spec.AssetKRW] = mustInt128(t, "1000000")
	exec.bal.Marks[id] = MarkReport{Price: mustInt128(t, "70000")}

	subFact := timeline.NewControlFact(ts, timeline.FactExternalOrderSubmitted, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "cid-nf",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "2"), LimitPrice: mustInt128(t, "70000"), SubmittedAtUs: nowUs - 120_000_000,
	})
	_, _ = runtime.Step(st, subFact)

	alert := &mockAlertSink{}
	c := &Step2Context{
		Realm: realm, State: st, WAL: wal, Interner: interner, Registry: reg,
		Exec: exec, AlertSink: alert, Universe: []spec.InstrumentID{id},
		CashTolerance:          map[spec.AssetID]fixed.Int128{spec.AssetKRW: fixed.ScaleInt128},
		LastReconciledLedgerUs: map[spec.Realm]int64{realm: nowUs - 10_000_000},
		PollTimeout:            100 * 1e6,
		NowFn:                  func() int64 { return nowUs },
	}
	if err := RunStep2Reconcile(context.Background(), c); err != nil {
		t.Fatalf("RunStep2Reconcile: %v", err)
	}
	if wo, ok := st.OrderIncludingTerminal("cid-nf"); !ok || wo.State != spec.StateRejected {
		t.Fatalf("expected cid-nf rejected after 2x QueryNotFound + elapsed, got %+v ok=%v", wo, ok)
	}
	if st.HaltReasons(realm)&runtime.HaltReconcileUnknown != 0 {
		t.Fatalf("expected HaltReconcileUnknown cleared")
	}

	wo := runtime.WorkingOrderView{Side: spec.SideSell, InstrumentID: id}
	prior := fixed.Int128{}
	fee, tax, feeAsset := c.resolveFillCosts(&wo, FillReport{Qty: mustInt128(t, "10"), Price: mustInt128(t, "70000")}, &prior)
	if feeAsset != spec.AssetKRW || fee.Sign() <= 0 || tax.Sign() <= 0 {
		t.Fatalf("expected KRX whole-KRW fee & tax computed, got fee=%s tax=%s asset=%s", fee, tax, feeAsset)
	}

	unattrFact := timeline.NewControlFact(ts, timeline.FactExternalOrderSubmitted, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "cid-ambig",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "70000"), SubmittedAtUs: nowUs - 5_000_000,
	})
	_, _ = runtime.Step(st, unattrFact)
	exec.unattributed = []OrderStatusReport{
		{VenueOrderID: "v1", InstrumentID: id, Side: spec.SideBuy, Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "70000"), State: spec.StateAcked},
		{VenueOrderID: "v2", InstrumentID: id, Side: spec.SideBuy, Qty: mustInt128(t, "1"), LimitPrice: mustInt128(t, "70000"), State: spec.StateAcked},
	}
	if err := c.reconcileKISUnattributed(context.Background(), func() runtime.WorkingOrderView { v, _ := st.Order("cid-ambig"); return v }()); err != nil {
		t.Fatalf("reconcileKISUnattributed: %v", err)
	}
	if st.HaltReasons(realm)&runtime.HaltManual == 0 {
		t.Fatalf("expected HaltManual on >= 2 ambiguous KIS unattributed orders")
	}
}

func TestSpecReconcileReceiptCompatAndDepositCap(t *testing.T) {
	reg := loadTestRegistry(t)
	id := mustInst(t, "KRX:equity:005930")
	boards := map[spec.InstrumentID]spec.Board{id: spec.BoardKOSPI}
	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(id, spec.BoardKOSPI)
	exec := newMockExecPort(reg, []spec.InstrumentID{id}, boards)
	nowUs := int64(1_770_000_000_000_000)

	metaSnap, _ := exec.FetchVenueMeta(context.Background(), []spec.InstrumentID{id})
	if err := ReconcileLiveSpecs(metaSnap, reg, SpecReconcileOpts{Interner: interner, IDs: []spec.InstrumentID{id}, NowUs: nowUs}); err != nil {
		t.Fatalf("ReconcileLiveSpecs match failed: %v", err)
	}
	badMeta := metaSnap
	badListing := badMeta.Listings[id]
	badListing.LotStep = mustInt128(t, "10")
	badMeta.Listings[id] = badListing
	if err := ReconcileLiveSpecs(badMeta, reg, SpecReconcileOpts{Interner: interner, IDs: []spec.InstrumentID{id}, NowUs: nowUs}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on LotStep mismatch, got %v", err)
	}

	l, _ := reg.ListingAt(id, spec.BoardKOSPI, nowUs)
	floor := forward.JudgedCostFloors{
		QuoteAsset: l.QuoteAsset, MarginAsset: l.MarginAsset, MarginMode: l.MarginMode,
		FundingIntervalDuration: l.FundingIntervalDuration, SettlementCycle: spec.SettlementT2,
		ExecutionCalendar: "KRX", UnderlyingReferenceCalendar: l.UnderlyingReferenceCalendar,
		AllowShort: l.AllowShort, MakerFeeBps: l.MakerFeeBps, TakerFeeBps: l.TakerFeeBps,
		SlippageBps: l.SlippageBps, NXTSlippageExtraBps: l.NXTSlippageExtraBps,
		MinEffectiveSellTaxBps: fixed.MustBps(20), DividendWithholdingTaxBps: l.DividendWithholdingTaxBps,
		DefaultBorrowFeeBps: l.DefaultBorrowFeeBps, CollateralHaircutBps: l.CollateralHaircutBps,
		ShortMaturityDays: l.ShortMaturityDays, ShortInitialMarginBps: l.ShortInitialMarginBps,
		ShortMaintenanceCollateralBps: l.ShortMaintenanceCollateralBps,
	}
	cache := NewSessionMetaCache(exec, reg, interner, map[string]forward.JudgedCostFloors{"KRX:equity:KOSPI:*": floor})
	if err := cache.EnsureDynamicSpecOK(context.Background(), id, spec.BoardKOSPI, nowUs); err != nil {
		t.Fatalf("EnsureDynamicSpecOK failed: %v", err)
	}
	if err := cache.EnsureDynamicSpecOK(context.Background(), mustInst(t, "KRX:equity:000660"), spec.BoardKOSDAQ, nowUs); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on unjudged dynamic template, got %v", err)
	}

	p := forward.ReceiptPayloadV2{
		StrategyID: "s1", CanonicalSpecSHA256: forward.SHA256Bytes([]byte("{}")),
		AssetClass: spec.AssetClass("KRX_EQUITY"), SelectsByFilings: true,
		ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
		InitialCapitalReporting: "1000000",
		InitialCapital:          map[spec.Realm]map[spec.AssetID]string{mustRealm(t, "live/KRX/acct1"): {spec.AssetKRW: "1000000"}},
		CostModel:               forward.ReceiptCostModel{JudgedTemplateFloors: map[string]forward.JudgedCostFloors{"KRX:equity:KOSPI:*": floor}},
	}
	req := ReceiptCompatRequest{
		StrategyID: "s1", CanonicalSpec: "{}", AssetClass: spec.AssetClass("KRX_EQUITY"),
		SelectsByFilings: true, ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
		Universe: []spec.InstrumentID{id}, Boards: boards, Registry: reg, NowUs: nowUs,
		Realm:            mustRealm(t, "live/KRX/acct1"),
		MaxOrderNotional: &MoneyLimit{Asset: spec.AssetKRW, Amount: mustInt128(t, "500000")},
		FX:               NewFXLookup(nil, nowUs), IsFreshRealm: true,
	}
	if err := checkReceiptFixedMeta(req, p); err != nil {
		t.Fatalf("checkReceiptFixedMeta: %v", err)
	}
	if err := checkReceiptUniverseAndFloors(req, p); err != nil {
		t.Fatalf("checkReceiptUniverseAndFloors: %v", err)
	}
	if err := checkReceiptCapitalAndNotional(req, p); err != nil {
		t.Fatalf("checkReceiptCapitalAndNotional: %v", err)
	}
	if err := CheckExternalCashflowDepositCap(DepositCapReq{
		Receipt: p, VenueID: spec.VenueIDKRX, Universe: []spec.InstrumentID{id},
		PaidIn: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(t, "1500000")}, FX: NewFXLookup(nil, nowUs),
	}); err == nil {
		t.Fatalf("expected error when external deposit exceeds initial capital cap")
	}

	recPath := filepath.Join(t.TempDir(), "bad.receipt.json")
	_ = os.WriteFile(recPath, []byte("{}"), 0o600)
	req.ReceiptPath = recPath
	if _, err := VerifyReceiptAndOnlineCompatibility(req); ExitCode(err) != 2 {
		t.Fatalf("expected exit code 2 on invalid receipt, got err=%v", err)
	}
}

package execution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func testCarryGroupDoc(spotRealm, perpRealm spec.Realm) HedgeGroupConfigDoc {
	return HedgeGroupConfigDoc{
		HedgeGroupID:         "carry-test-01",
		ReportingCurrency:    spec.AssetUSDT,
		BarInterval:          "1h",
		RolloverRule:         spec.RolloverRule{Timezone: "UTC", Hour: 0, Minute: 0},
		GracePeriodSec:       60,
		ImbalanceGraceSec:    30,
		MaxDeltaImbalanceBps: fixed.MustBps(100),
		MaxUnhedgedNotional:  MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128NoT("1000")},
		MaxGroupDailyLoss:    MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128NoT("5000")},
		MaxSlippageBps:       fixed.MustBps(50),
		PriceRelaxSteps:      3,
		Legs: []HedgeGroupLegConfig{
			{
				Realm: spotRealm, SleeveID: "carry", InstrumentID: mustInstNoT("BINANCE:spot:BTCUSDT"),
				HedgeRatio:       mustInt128NoT("1"),
				MaxOrderNotional: MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128NoT("20000")},
			},
			{
				Realm: perpRealm, SleeveID: "carry", InstrumentID: mustInstNoT("BINANCE:perp:BTCUSDT"),
				HedgeRatio:       mustInt128NoT("1"),
				MaxOrderNotional: MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128NoT("20000")},
				MinFreeMargin:    MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128NoT("2000")},
			},
		},
	}
}

func mustInstNoT(s string) spec.InstrumentID { id, _ := spec.ParseInstrumentID(s); return id }
func mustInt128NoT(s string) fixed.Int128    { v, _ := fixed.ParseInt128(s); return v }
func writeHedgeGroupJSON(t *testing.T, doc HedgeGroupConfigDoc) string {
	t.Helper()
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "hedge_group.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHedgeGroupConfigValidationAndBinanceMixing(t *testing.T) {
	reg := loadTestRegistry(t)
	spotRealm := mustRealm(t, "paper/BINANCE/spot_main")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_main")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	p := writeHedgeGroupJSON(t, doc)

	parsed, err := ParseHedgeGroupConfig(p, spec.EnvPaper)
	if err != nil || parsed.HedgeGroupID != doc.HedgeGroupID {
		t.Fatalf("valid carry config failed: %v", err)
	}
	if err := validateHedgeGroupRegistryRules(parsed, reg, 1_770_000_000_000_000); err != nil {
		t.Fatalf("validateHedgeGroupRegistryRules failed on valid spot+perp: %v", err)
	}
	if _, err := ParseHedgeGroupConfig(p, spec.EnvLive); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on env mismatch, got %v", err)
	}

	badID := doc
	badID.HedgeGroupID = "../escape"
	if _, err := ParseHedgeGroupConfig(writeHedgeGroupJSON(t, badID), spec.EnvPaper); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on unsafe hedge_group_id, got %v", err)
	}

	badSleeve := doc
	badSleeve.Legs[1].SleeveID = "SYSTEM"
	if _, err := ParseHedgeGroupConfig(writeHedgeGroupJSON(t, badSleeve), spec.EnvPaper); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on SYSTEM sleeve_id, got %v", err)
	}

	nonUniform := doc
	nonUniform.Legs[1].SleeveID = "other"
	if _, err := ParseHedgeGroupConfig(writeHedgeGroupJSON(t, nonUniform), spec.EnvPaper); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage on non-uniform sleeve_id, got %v", err)
	}

	missingMargin := doc
	missingMargin.Legs[1].MinFreeMargin = MoneyLimit{}
	if err := validateHedgeGroupRegistryRules(missingMargin, reg, 1_770_000_000_000_000); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage when perp leg lacks min_free_margin, got %v", err)
	}

	mixedRealm := doc
	mixedRealm.Legs[1].Realm = spotRealm
	if err := validateHedgeGroupRegistryRules(mixedRealm, reg, 1_770_000_000_000_000); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage when spot and perp share same BINANCE realm, got %v", err)
	}
}

func TestVerifyHedgeGroupReceiptCompatibility(t *testing.T) {
	reg := loadTestRegistry(t)
	spotRealm := mustRealm(t, "paper/BINANCE/spot_main")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_main")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	nowUs := int64(1_770_000_000_000_000)

	makeFloor := func(id spec.InstrumentID) forward.JudgedCostFloors {
		l, _ := reg.ListingAt(id, "", nowUs)
		var tierSnaps [][]spec.MarginTier
		if len(l.MarginTiers) > 0 {
			tierSnaps = [][]spec.MarginTier{l.MarginTiers}
		}
		return forward.JudgedCostFloors{
			QuoteAsset: l.QuoteAsset, MarginAsset: l.MarginAsset, MarginMode: l.MarginMode,
			FundingIntervalDuration: l.FundingIntervalDuration, SettlementCycle: spec.SettlementT0,
			ExecutionCalendar: "24x7", UnderlyingReferenceCalendar: l.UnderlyingReferenceCalendar,
			AllowShort: l.AllowShort, MakerFeeBps: l.MakerFeeBps, TakerFeeBps: l.TakerFeeBps,
			SlippageBps: l.SlippageBps, NXTSlippageExtraBps: l.NXTSlippageExtraBps,
			DividendWithholdingTaxBps: l.DividendWithholdingTaxBps, DefaultBorrowFeeBps: l.DefaultBorrowFeeBps,
			CollateralHaircutBps: l.CollateralHaircutBps, ShortMaturityDays: l.ShortMaturityDays,
			ShortInitialMarginBps: l.ShortInitialMarginBps, ShortMaintenanceCollateralBps: l.ShortMaintenanceCollateralBps,
			MarginTierSnapshots: tierSnaps,
		}
	}
	payload := forward.ReceiptPayloadV2{
		StrategyID:              "carry_s1",
		CanonicalSpecSHA256:     forward.SHA256Bytes([]byte("{}")),
		AssetClass:              spec.AssetClass("CRYPTO_PERP"),
		ReportingCurrency:       spec.AssetUSDT,
		BarInterval:             "1h",
		Universe:                []spec.InstrumentID{btcPerp, btcSpot},
		InitialCapitalReporting: "20000",
		InitialCapital: map[spec.Realm]map[spec.AssetID]string{
			spotRealm: {spec.AssetUSDT: "10000"},
			perpRealm: {spec.AssetUSDT: "10000"},
		},
		InstrumentRealms: map[spec.InstrumentID]spec.Realm{btcSpot: spotRealm, btcPerp: perpRealm},
		CostModel: forward.ReceiptCostModel{
			JudgedCostFloors: map[spec.InstrumentID]forward.JudgedCostFloors{
				btcSpot: makeFloor(btcSpot),
				btcPerp: makeFloor(btcPerp),
			},
		},
	}
	req := HedgeGroupReceiptReq{
		Doc: doc, StrategyID: "carry_s1", CanonicalSpec: "{}", AssetClass: spec.AssetClass("CRYPTO_PERP"),
		Registry: reg, FX: NewFXLookup(nil, nowUs), IsFreshRealm: true, NowUs: nowUs,
		MemberInitialCapitals: map[spec.Realm]map[spec.AssetID]fixed.Int128{
			spotRealm: {spec.AssetUSDT: mustInt128(t, "10000")},
			perpRealm: {spec.AssetUSDT: mustInt128(t, "10000")},
		},
	}
	if err := verifyHedgeGroupPayload(req, payload); err != nil {
		t.Fatalf("verifyHedgeGroupPayload failed: %v", err)
	}
	req.MemberInitialCapitals[perpRealm][spec.AssetUSDT] = mustInt128(t, "12000")
	if err := verifyHedgeGroupPayload(req, payload); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage when member cap exceeds native cap, got %v", err)
	}
	recPath := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(recPath, []byte("{}"), 0o600)
	req.ReceiptPath = recPath
	if _, err := VerifyHedgeGroupReceiptCompatibility(req); ExitCode(err) != 2 {
		t.Fatalf("expected exit 2 on invalid receipt signature/file, got %v", err)
	}
}

type blockingFeedSource struct{}

func (blockingFeedSource) BackfillRange(context.Context, map[spec.InstrumentID]map[timeline.FactKind]int64, int64) ([]FeedEvent, error) {
	return nil, nil
}

func (blockingFeedSource) Stream(ctx context.Context) (<-chan FeedEvent, <-chan error) {
	evCh := make(chan FeedEvent)
	errCh := make(chan error)
	go func() {
		<-ctx.Done()
		close(evCh)
		close(errCh)
	}()
	return evCh, errCh
}

func TestRunLiveHedgeGroupAndMemberIPCFlattenAndDissolve(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	spotRealm := mustRealm(t, "paper/BINANCE/spot_main")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_main")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	groupCfgPath := writeHedgeGroupJSON(t, doc)

	spotExec := newMockExecPort(reg, []spec.InstrumentID{btcSpot}, nil)
	perpExec := newMockExecPort(reg, []spec.InstrumentID{btcPerp}, nil)
	spotExec.bal.Cash[spec.AssetUSDT] = mustInt128(t, "10000")
	spotExec.bal.Marks[btcSpot] = MarkReport{Price: mustInt128(t, "50000")}
	spotExec.positions = []VenuePositionReport{{InstrumentID: btcSpot, SignedQty: mustInt128(t, "0.1"), EntryPrice: mustInt128(t, "50000"), MarkPrice: mustInt128(t, "50000"), MarginMode: spec.MarginCashOnly}}
	perpExec.bal.Cash[spec.AssetUSDT] = mustInt128(t, "10000")
	perpExec.bal.Marks[btcPerp] = MarkReport{Price: mustInt128(t, "50000")}
	perpExec.positions = []VenuePositionReport{{InstrumentID: btcPerp, SignedQty: mustInt128(t, "-0.1"), EntryPrice: mustInt128(t, "50000"), MarkPrice: mustInt128(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: mustInt128(t, "500")}}

	pf := func(r spec.Realm, mt spec.MarketType) (VenuePorts, error) {
		if r == spotRealm {
			return VenuePorts{Exec: spotExec}, nil
		}
		return VenuePorts{Exec: perpExec}, nil
	}

	alerts := &mockAlertSink{}
	spotFeed := blockingFeedSource{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunLiveHedgeGroup(ctx, HedgeGroupLiveConfig{
			Env: spec.EnvPaper, RealmRoot: root, Registry: reg, HedgeGroupPath: groupCfgPath,
			StrategyID: "carry_s1", AssetClass: spec.AssetClass("CRYPTO_PERP"),
			StrategyFactory:     func() runtime.Strategy { return &strictJSONStrategy{} },
			BootstrapFromBroker: true,
			PollInterval:        25 * time.Millisecond,
			AlertSink:           alerts,
			PortFactory: func(r spec.Realm, mt spec.MarketType) (VenuePorts, error) {
				p, _ := pf(r, mt)
				if r == spotRealm {
					p.Feed = spotFeed
				}
				return p, nil
			},
		})
	}()

	sockPath := RealmSockPath(RealmDir(root, perpRealm))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-doneCh:
			t.Fatalf("RunLiveHedgeGroup exited before binding socket: %v", err)
		default:
		}
		if _, err := os.Lstat(sockPath); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Lstat(sockPath); err != nil {
		t.Fatalf("expected member realm.sock bound at %s: %v", sockPath, err)
	}

	if err := RunLiveSingleRealm(context.Background(), SingleRealmConfig{
		Realm: spotRealm, RealmRoot: root, Registry: reg, StrategyID: "solo",
		ReportingCurrency: spec.AssetUSDT, BarInterval: "1h", Universe: []spec.InstrumentID{btcSpot},
		StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} },
		Once:            true, PortFactory: pf,
	}); !errors.Is(err, ErrUsage) {
		t.Fatalf("standalone RunLiveSingleRealm must refuse realm with hedge_group.ref: got %v", err)
	}

	if _, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: perpRealm, Registry: reg, ReduceOnly: true, ForceVenueState: true, PortFactory: pf,
	}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage when --force-venue-state while daemon IPC active, got %v", err)
	}

	spotExec.mu.Lock()
	spotExec.positions = nil
	spotExec.mu.Unlock()
	perpExec.mu.Lock()
	perpExec.positions = nil
	perpExec.mu.Unlock()
	resIPC, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: perpRealm, Registry: reg, ReduceOnly: true, PortFactory: pf,
	})
	if err != nil || resIPC.OfflinePath || resIPC.FlattenedOrders != 2 {
		t.Fatalf("IPC group flatten via member socket failed: res=%+v err=%v", resIPC, err)
	}
	spotExec.mu.Lock()
	spotSub := len(spotExec.submitted)
	spotExec.mu.Unlock()
	perpExec.mu.Lock()
	perpSub := len(perpExec.submitted)
	perpExec.mu.Unlock()
	if spotSub != 1 || perpSub != 1 {
		t.Fatalf("expected 1 submitted order per leg (no spurious deleverage), got spot=%d (%+v) perp=%d (%+v)", spotSub, spotExec.submitted, perpSub, perpExec.submitted)
	}
	if len(alerts.events) > 0 {
		t.Fatalf("unexpected alert during healthy carry run: %+v", alerts.events)
	}

	cancel()
	if err := <-doneCh; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("RunLiveHedgeGroup exit: %v", err)
	}

	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	hdr, recs, err := ReadFramedLogReadOnly(HedgeGroupWALPath(groupDir))
	if err != nil || hdr.Magic != walMagicGroup || hdr.HedgeGroupID != doc.HedgeGroupID {
		t.Fatalf("invalid group WAL header %+v err=%v", hdr, err)
	}
	for _, r := range recs {
		if r.Correlation.Realm == (spec.Realm{}) {
			t.Fatalf("WALRecord seq=%d missing valid Correlation.Realm", r.WALSeq)
		}
	}

	spotExec.positions = []VenuePositionReport{{InstrumentID: btcSpot, SignedQty: mustInt128(t, "0.1")}}
	if err := DissolveHedgeGroup(context.Background(), DissolveConfig{
		Env: spec.EnvPaper, RealmRoot: root, Registry: reg, HedgeGroupPath: groupCfgPath, PortFactory: pf,
	}); !errors.Is(err, ErrUsage) {
		t.Fatalf("DissolveHedgeGroup must fail when non-flat, got %v", err)
	}
	if _, ok, _ := ReadHedgeGroupRef(RealmDir(root, spotRealm)); !ok {
		t.Fatalf("hedge_group.ref must be preserved after failed dissolve")
	}

	spotExec.mu.Lock()
	spotExec.positions = nil
	spotExec.mu.Unlock()
	perpExec.mu.Lock()
	perpExec.positions = nil
	perpExec.mu.Unlock()
	if err := CompactGroupAndDissolveHelper(t, root, reg, groupCfgPath, doc, pf); err != nil {
		t.Fatalf("dissolve after flat failed: %v", err)
	}
}

func CompactGroupAndDissolveHelper(t *testing.T, root string, reg *spec.Registry, groupCfgPath string, doc HedgeGroupConfigDoc, pf PortFactory) error {
	t.Helper()
	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	snap, err := LoadAndVerifySnapshot(RealmSnapshotPath(groupDir))
	if err != nil {
		return err
	}
	if _, recs, err := ReadFramedLogReadOnly(HedgeGroupWALPath(groupDir)); err == nil && len(recs) > 0 {
		snap.SnapshotWALSeq = recs[len(recs)-1].WALSeq
	}
	snap.WorkingOrders = map[string]runtime.WorkingOrderView{}
	for r, gl := range snap.Accounts {
		for k := range gl.Balances {
			if k.Bucket == ledger.BucketPositionInventory || k.Bucket == ledger.BucketShortInventory {
				gl.Balances[k] = fixed.Int128{}
			}
		}
		snap.Accounts[r] = gl
	}
	if err := SaveSnapshotAtomic(RealmSnapshotPath(groupDir), snap); err != nil {
		return err
	}
	if err := DissolveHedgeGroup(context.Background(), DissolveConfig{
		Env: spec.EnvPaper, RealmRoot: root, Registry: reg, HedgeGroupPath: groupCfgPath, PortFactory: pf,
	}); err != nil {
		return err
	}
	for _, leg := range doc.Legs {
		if _, ok, _ := ReadHedgeGroupRef(RealmDir(root, leg.Realm)); ok {
			t.Fatalf("expected hedge_group.ref removed for %s", leg.Realm)
		}
	}
	return nil
}

func TestCoordinatorDeleverageDustNeutralizeGuardedWaitAndReplay(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	spotRealm := mustRealm(t, "paper/BINANCE/spot_d")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_d")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	doc.HedgeGroupID = "carry-dlv-01"
	groupCfgPath := writeHedgeGroupJSON(t, doc)
	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	_ = EnsureRealmDirs(groupDir)

	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(btcSpot, "")
	interner.Intern(btcPerp, "")
	spotExec := newMockExecPort(reg, []spec.InstrumentID{btcSpot}, nil)
	perpExec := newMockExecPort(reg, []spec.InstrumentID{btcPerp}, nil)
	spotWrap := &autoQueryExec{mockExecPort: spotExec, status: spec.StateCanceled}
	perpWrap := &autoQueryExec{mockExecPort: perpExec, status: spec.StateCanceled}
	alerts := &mockAlertSink{}

	t0 := int64(1_770_000_000_000_000)
	rcfg := runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: spotRealm, DefaultSleeveID: "carry",
		InstrumentRealms:  groupInstrumentRealms(doc),
		ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		MarginRules: map[spec.VenueID]spec.MarginRule{spec.VenueIDBinance: nil},
	}
	st, err := runtime.NewRuntimeState(rcfg, &strictJSONStrategy{})
	if err != nil {
		t.Fatalf("NewRuntimeState: %v", err)
	}
	hdr := WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: doc.HedgeGroupID, StrategyID: "s1"}
	wal, _ := CreateFramedLog(HedgeGroupWALPath(groupDir), hdr)
	wal.SetDefaultCorrelationRealm(perpRealm)

	h := &groupHost{
		cfg: HedgeGroupLiveConfig{
			Env: spec.EnvPaper, RealmRoot: root, Registry: reg, HedgeGroupPath: groupCfgPath,
			StrategyID: "s1", StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} }, AlertSink: alerts,
		},
		doc: doc, groupDir: groupDir, primary: perpRealm, realms: []spec.Realm{perpRealm, spotRealm},
		reg: reg, interner: interner, state: st, wal: wal, header: hdr,
		ports:         map[spec.Realm]VenuePorts{spotRealm: {Exec: spotWrap}, perpRealm: {Exec: perpWrap}},
		lastReconcile: make(map[spec.Realm]int64), nonces: make(map[spec.VenueID]uint64),
		prevSpotQty: make(map[string]fixed.Int128), pendingLiqU: make(map[string]string),
		coord: CoordinatorSnapshot{HedgeGroupID: doc.HedgeGroupID, State: CoordIdle},
		nowFn: func() int64 { return t0 },
	}
	ensureCoordinatorMaps(&h.coord)

	seedGroupBoot := func(r spec.Realm, amt string) {
		br := ledger.BootstrapRequest{
			AvailUs: t0, DefaultSleeveID: "carry",
			SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(t, amt)},
			Correlation:     spec.CorrelationEnvelope{Realm: r, SleeveID: "carry"},
		}
		f, _ := buildBootstrapLedgerFact(br, t0, "boot:"+r.String())
		if err := h.commitAndStepControlFact(f, WALKindLedgerEvent, spec.StateNone); err != nil {
			t.Fatalf("seedGroupBoot(%s): %v", r, err)
		}
	}
	seedGroupBoot(spotRealm, "50000")
	seedGroupBoot(perpRealm, "1500")

	commitMark := func(id spec.InstrumentID, px string, tsUs int64) {
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		mf := timeline.NewMarkIndexFact(ts, h.interner.Intern(id, ""), timeline.MarkIndexPayload{Mark: mustInt128(t, px), Index: mustInt128(t, px)})
		rec, _ := EncodeFactWALRecord(mf, WALTransition{Kind: WALKindFACT}, h.interner)
		_, _ = h.wal.AppendAndSync(rec)
		_, _ = runtime.Step(h.state, mf)
	}
	commitMark(btcSpot, "50000", t0+1)
	commitMark(btcPerp, "50000", t0+1)

	h.recordSpotBaseFeeDust(spotDustFillArgs{
		leg: doc.Legs[0], filledQty: mustInt128(t, "1"), fee: mustInt128(t, "0.001"), feeAsset: spec.AssetID("BTC"), nowUs: t0 + 2,
	})
	if h.coord.KnownBaseFeeDust["BTC"].Sign() <= 0 {
		t.Fatalf("expected positive knownBaseFeeDust for BTC")
	}
	h.syncSpotDustAfterPositionChange("BTC", doc.Legs)
	if !h.coord.KnownBaseFeeDust["BTC"].IsZero() {
		t.Fatalf("expected knownBaseFeeDust reset to 0 when spot position is 0, got %s", h.coord.KnownBaseFeeDust["BTC"])
	}

	commitFill := func(r spec.Realm, id spec.InstrumentID, side spec.Side, qty, px, cid string, tsUs int64) {
		key := h.interner.Intern(id, "")
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		disp := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: r.String(), SleeveID: "carry", ClientOrderID: cid,
			Side: encodeSideUint8(side), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
			Qty: mustInt128(t, qty), LimitPrice: mustInt128(t, px), SubmittedAtUs: tsUs,
		})
		if err := h.commitAndStepControlFact(disp, WALKindPreSubmit, spec.StateDispatching); err != nil {
			t.Fatalf("disp(%s): %v", cid, err)
		}
		ack := timeline.NewControlFact(ts, timeline.FactOrderAck, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: r.String(), SleeveID: "carry", ClientOrderID: cid, VenueOrderID: "V-" + cid,
		})
		if err := h.commitAndStepControlFact(ack, WALKindEvent, spec.StateAcked); err != nil {
			t.Fatalf("ack(%s): %v", cid, err)
		}
		fill := timeline.NewControlFact(ts, timeline.FactOrderFill, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: r.String(), SleeveID: "carry", ClientOrderID: cid, VenueOrderID: "V-" + cid,
			FeeAsset: string(spec.AssetUSDT), Qty: mustInt128(t, qty), Price: mustInt128(t, px), Fee: mustInt128(t, "1"),
		})
		if err := h.commitAndStepControlFact(fill, WALKindFill, spec.StateFilled); err != nil {
			t.Fatalf("fill(%s): %v", cid, err)
		}
	}
	commitFill(spotRealm, btcSpot, spec.SideBuy, "0.2", "50000", "s1", t0+10)
	commitFill(perpRealm, btcPerp, spec.SideSell, "0.2", "50000", "p1", t0+10)
	if pPos := h.state.View().Position(perpRealm, btcPerp).NetQty; pPos.Cmp(mustInt128(t, "-0.2")) != 0 {
		t.Fatalf("expected perp pos -0.2, got %s", pPos)
	}

	if err := h.handleLowMarginDeleverage(context.Background(), t0+20); err != nil {
		t.Fatalf("handleLowMarginDeleverage: %v", err)
	}
	if len(spotExec.submitted) == 0 || len(perpExec.submitted) == 0 {
		t.Fatalf("expected simultaneous reduce-only orders on both legs during deleverage: spot=%d perp=%d", len(spotExec.submitted), len(perpExec.submitted))
	}

	_ = h.finishFullDeleverage(context.Background(), t0+30)
	if !h.coord.EntryHalted || h.coord.EntryHaltReason != "insufficient_margin_after_full_deleverage" {
		t.Fatalf("expected insufficient_margin_after_full_deleverage latch, got %+v", h.coord)
	}

	h.coord.EntryHalted = false
	h.coord.State = CoordIdle
	h.coord.FailingRealm = perpRealm.String()
	h.coord.State = CoordGuardedWait
	h.coord.GraceDeadlineUtcUs = t0 + 100
	perpExec.queryErr = map[string]error{}
	perpExec.ledgerEvents = []DowntimeLedgerEvent{{
		VenueEventID: "liq:1", EventKind: "liquidation_or_adl", InstrumentID: btcPerp, AvailUs: t0 + 50,
		PayloadJSON: []byte(`{"qty":"0.1","price":"50000","fee":"0","fee_asset":"USDT","sleeve_id":"carry"}`),
	}}
	if err := h.handleRealmGraceExpiry(context.Background(), t0+100); err != nil {
		t.Fatalf("handleRealmGraceExpiry: %v", err)
	}
	if !h.coord.EntryHalted {
		t.Fatalf("expected EntryHalted after grace expiry downtime liquidation / neutralization")
	}

	cfPayload, _ := json.Marshal(runtime.CashFlowEventPayload{Asset: spec.AssetUSDT, Delta: mustInt128(t, "500")})
	cfFact := timeline.NewControlFact(
		timeline.Timestamps{SourceEvent: t0 + 120, SourceAvailable: t0 + 120, LocalReceived: t0 + 120},
		timeline.FactRiskControlEvent, 0,
		timeline.ControlMeta{ControlSource: timeline.ControlSourceReconcile, ReasonCode: "external_cashflow", RealmKey: spotRealm.String(), SleeveID: "carry", VenueEventID: "cf:1", RawJSON: cfPayload},
	)
	if err := h.commitAndStepControlFact(cfFact, WALKindLedgerEvent, spec.StateNone); err != nil {
		t.Fatalf("external_cashflow: %v", err)
	}
	if h.coord.GroupDailyBaseline.NetExternalCashFlowToday.Cmp(mustInt128(t, "500")) != 0 {
		t.Fatalf("expected NetExternalCashFlowToday=500, got %s", h.coord.GroupDailyBaseline.NetExternalCashFlowToday)
	}
	_ = h.persistCoordIfChanged(t0 + 130)

	newWAL, err := CompactHedgeGroup(CompactGroupRequest{
		GroupDir: groupDir, PrimaryRealm: perpRealm, WAL: h.wal, State: h.state,
		Coordinator: h.coord, Interner: h.interner, Header: h.header,
		LastReconciledLedgerUs: h.lastReconcile, Nonces: h.nonces,
		NowUs: t0 + 140, RetentionDays: 30,
	})
	if err != nil {
		t.Fatalf("CompactHedgeGroup: %v", err)
	}
	h.wal = newWAL
	_ = h.escalateGroup(context.Background(), "test_escalate_post_compact", perpRealm.String(), t0+150)
	_ = h.persistCoordIfChanged(t0 + 150)
	liveSnap, _ := h.state.Snapshot()
	_ = h.wal.Close()

	rep, err := ReplayMultiRealmForensic(groupDir, MultiRealmReplayConfig{
		Registry:        reg,
		HedgeGroupPath:  groupCfgPath,
		StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} },
	})
	if err != nil {
		t.Fatalf("ReplayMultiRealmForensic: %v", err)
	}
	if rep.RollingHash != liveSnap.RollingHash {
		t.Fatalf("multi-realm replay RollingHash mismatch: replay=%d live=%d", rep.RollingHash, liveSnap.RollingHash)
	}
	if rep.CoordinatorState.State != CoordEscalated || !rep.CoordinatorState.EntryHalted {
		t.Fatalf("expected replayed CoordinatorState escalated & halted, got %+v", rep.CoordinatorState)
	}
	for r, liveGL := range liveSnap.Accounts {
		repGL := rep.State.Accounts[r]
		if len(repGL.Balances) != len(liveGL.Balances) {
			t.Fatalf("GL balance count mismatch on %s: replay=%d live=%d", r, len(repGL.Balances), len(liveGL.Balances))
		}
		for k, want := range liveGL.Balances {
			if got := repGL.Balances[k]; got.Cmp(want) != 0 {
				t.Fatalf("0-ULP mismatch on %s key %+v: replay=%s live=%s", r, k, got, want)
			}
		}
	}

	otherRealm := mustRealm(t, "paper/BINANCE/other")
	if _, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: otherRealm, HedgeGroupPath: groupCfgPath, Registry: reg, ReduceOnly: true,
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) { return VenuePorts{Exec: spotExec}, nil },
	}); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected ErrUsage for non-member realm offline flatten, got %v", err)
	}
	spotExec.positions = []VenuePositionReport{{InstrumentID: btcSpot, SignedQty: mustInt128(t, "0.2"), MarkPrice: mustInt128(t, "50000")}}
	perpExec.positions = []VenuePositionReport{{InstrumentID: btcPerp, SignedQty: mustInt128(t, "-0.2"), MarkPrice: mustInt128(t, "50000")}}
	forcePortCalled := map[spec.MarketType]bool{}
	forceRes, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: spotRealm, HedgeGroupPath: groupCfgPath, Registry: reg,
		ReduceOnly: true, ForceVenueState: true,
		PortFactory: func(r spec.Realm, mt spec.MarketType) (VenuePorts, error) {
			forcePortCalled[mt] = true
			if r == spotRealm {
				return VenuePorts{Exec: spotExec}, nil
			}
			return VenuePorts{Exec: perpExec}, nil
		},
	})
	if err != nil || !forceRes.OfflinePath || forceRes.FlattenedOrders != 2 {
		t.Fatalf("offline multi-realm force flatten failed: res=%+v err=%v", forceRes, err)
	}
	if !forcePortCalled[spec.MarketSpot] || !forcePortCalled[spec.MarketPerp] {
		t.Fatalf("expected per-leg MarketType derivation on force flatten, got %+v", forcePortCalled)
	}
}

func TestCoordinatorExclusionBarrierDailyLossResetAndOfflineWALFlatten(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	spotRealm := mustRealm(t, "paper/BINANCE/spot_e")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_e")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	ethSpot := mustInst(t, "BINANCE:spot:ETHUSDT")
	ethPerp := mustInst(t, "BINANCE:perp:ETHUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	doc.HedgeGroupID = "carry-edge-01"
	doc.Legs = append(doc.Legs,
		HedgeGroupLegConfig{
			Realm: spotRealm, SleeveID: "carry", InstrumentID: ethSpot,
			HedgeRatio: mustInt128(t, "1"), MaxOrderNotional: MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128(t, "20000")},
		},
		HedgeGroupLegConfig{
			Realm: perpRealm, SleeveID: "carry", InstrumentID: ethPerp,
			HedgeRatio: mustInt128(t, "1"), MaxOrderNotional: MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128(t, "20000")},
			MinFreeMargin: MoneyLimit{Asset: spec.AssetUSDT, Amount: mustInt128(t, "2000")},
		},
	)
	groupCfgPath := writeHedgeGroupJSON(t, doc)
	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	_ = EnsureRealmDirs(groupDir)

	interner := spec.NewMutableInternerFrom(nil)
	for _, id := range []spec.InstrumentID{btcSpot, btcPerp, ethSpot, ethPerp} {
		interner.Intern(id, "")
	}
	spotExec := newMockExecPort(reg, []spec.InstrumentID{btcSpot, ethSpot}, nil)
	perpExec := newMockExecPort(reg, []spec.InstrumentID{btcPerp, ethPerp}, nil)
	alerts := &mockAlertSink{}
	t0 := int64(1_770_000_000_000_000)

	rcfg := runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: perpRealm, DefaultSleeveID: "carry", InstrumentRealms: groupInstrumentRealms(doc),
		ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		MarginRules: map[spec.VenueID]spec.MarginRule{spec.VenueIDBinance: nil},
	}
	st, err := runtime.NewRuntimeState(rcfg, &strictJSONStrategy{})
	if err != nil {
		t.Fatalf("NewRuntimeState: %v", err)
	}
	hdr := WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: doc.HedgeGroupID, StrategyID: "s1"}
	wal, _ := CreateFramedLog(HedgeGroupWALPath(groupDir), hdr)
	wal.SetDefaultCorrelationRealm(perpRealm)

	h := &groupHost{
		cfg: HedgeGroupLiveConfig{
			Env: spec.EnvPaper, RealmRoot: root, Registry: reg, HedgeGroupPath: groupCfgPath,
			StrategyID: "s1", StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} },
			AlertSink: alerts, ResetHalt: true,
		},
		doc: doc, groupDir: groupDir, primary: perpRealm, realms: []spec.Realm{perpRealm, spotRealm},
		reg: reg, interner: interner, state: st, wal: wal, header: hdr,
		ports:         map[spec.Realm]VenuePorts{spotRealm: {Exec: spotExec}, perpRealm: {Exec: perpExec}},
		lastReconcile: make(map[spec.Realm]int64), nonces: make(map[spec.VenueID]uint64),
		prevSpotQty: make(map[string]fixed.Int128), pendingLiqU: make(map[string]string),
		coord: CoordinatorSnapshot{HedgeGroupID: doc.HedgeGroupID, State: CoordIdle},
		nowFn: func() int64 { return t0 },
	}
	ensureCoordinatorMaps(&h.coord)

	seedBoot := func(r spec.Realm, amt string) {
		br := ledger.BootstrapRequest{
			AvailUs: t0, DefaultSleeveID: "carry",
			SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(t, amt)},
			Correlation:     spec.CorrelationEnvelope{Realm: r, SleeveID: "carry"},
		}
		f, _ := buildBootstrapLedgerFact(br, t0, "boot:"+r.String())
		_ = h.commitAndStepControlFact(f, WALKindLedgerEvent, spec.StateNone)
	}
	seedBoot(spotRealm, "50000")
	seedBoot(perpRealm, "2500")

	commitMark := func(id spec.InstrumentID, px string, tsUs int64) {
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		mf := timeline.NewMarkIndexFact(ts, h.interner.Intern(id, ""), timeline.MarkIndexPayload{Mark: mustInt128(t, px), Index: mustInt128(t, px)})
		rec, _ := EncodeFactWALRecord(mf, WALTransition{Kind: WALKindFACT}, h.interner)
		_, _ = h.wal.AppendAndSync(rec)
		_, _ = runtime.Step(h.state, mf)
	}
	commitMark(btcSpot, "50000", t0+1)
	commitMark(btcPerp, "50000", t0+1)
	commitMark(ethSpot, "3000", t0+1)
	commitMark(ethPerp, "3000", t0+1)

	commitFill := func(r spec.Realm, id spec.InstrumentID, side spec.Side, qty, px, cid string, tsUs int64) {
		key := h.interner.Intern(id, "")
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		disp := timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: r.String(), SleeveID: "carry", ClientOrderID: cid,
			Side: encodeSideUint8(side), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
			Qty: mustInt128(t, qty), LimitPrice: mustInt128(t, px), SubmittedAtUs: tsUs,
		})
		_ = h.commitAndStepControlFact(disp, WALKindPreSubmit, spec.StateDispatching)
		ack := timeline.NewControlFact(ts, timeline.FactOrderAck, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: r.String(), SleeveID: "carry", ClientOrderID: cid, VenueOrderID: "V-" + cid,
		})
		_ = h.commitAndStepControlFact(ack, WALKindEvent, spec.StateAcked)
		fill := timeline.NewControlFact(ts, timeline.FactOrderFill, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: r.String(), SleeveID: "carry", ClientOrderID: cid, VenueOrderID: "V-" + cid,
			FeeAsset: string(spec.AssetUSDT), Qty: mustInt128(t, qty), Price: mustInt128(t, px), Fee: mustInt128(t, "1"),
		})
		_ = h.commitAndStepControlFact(fill, WALKindFill, spec.StateFilled)
	}
	commitFill(spotRealm, btcSpot, spec.SideBuy, "0.2", "50000", "b-s", t0+10)
	commitFill(perpRealm, btcPerp, spec.SideSell, "0.2", "50000", "b-p", t0+10)
	commitFill(spotRealm, ethSpot, spec.SideBuy, "1", "3000", "e-s", t0+11)
	commitFill(perpRealm, ethPerp, spec.SideSell, "1", "3000", "e-p", t0+11)

	h.coord.ImbalancesByUnderlying["ETH"] = UnderlyingImbalanceState{State: CoordNeutralizing, Reason: "test_excl"}
	eligible, excluded := h.eligibleDeleverageUnderlyings(t0 + 15)
	if excluded != 1 || len(eligible) != 1 || eligible[0] != "BTC" {
		t.Fatalf("expected ETH excluded and only BTC eligible, got eligible=%v excluded=%d", eligible, excluded)
	}

	h.coord.ImbalancesByUnderlying["BTC"] = UnderlyingImbalanceState{State: CoordNeutralizing, Reason: "test_excl_all"}
	if err := h.handleLowMarginDeleverage(context.Background(), t0+16); err != nil {
		t.Fatalf("handleLowMarginDeleverage when all excluded: %v", err)
	}
	if h.coord.State != CoordEscalated || !h.coord.EntryHalted {
		t.Fatalf("expected CoordEscalated when all held underlyings excluded, got %+v", h.coord)
	}

	h.coord.State = CoordIdle
	h.coord.EntryHalted = false
	h.coord.ImbalancesByUnderlying = make(map[string]UnderlyingImbalanceState)
	workKey := h.interner.Intern(btcSpot, "")
	workTs := timeline.Timestamps{SourceEvent: t0 + 20, SourceAvailable: t0 + 20, LocalReceived: t0 + 20}
	_ = h.commitAndStepControlFact(timeline.NewControlFact(workTs, timeline.FactOrderDispatched, workKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: spotRealm.String(), SleeveID: "carry", ClientOrderID: "work-cancel-fail",
		Side: encodeSideUint8(spec.SideBuy), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
		Qty: mustInt128(t, "0.1"), LimitPrice: mustInt128(t, "49000"), SubmittedAtUs: t0 + 20,
	}), WALKindPreSubmit, spec.StateDispatching)
	_ = h.commitAndStepControlFact(timeline.NewControlFact(workTs, timeline.FactOrderAck, workKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: spotRealm.String(), SleeveID: "carry",
		ClientOrderID: "work-cancel-fail", VenueOrderID: "V-WCF",
	}), WALKindEvent, spec.StateAcked)
	spotExec.cancelErr = errors.New("cancel network timeout")
	okBarrier, err := h.preCancelBarrier(context.Background(), doc.Legs[:2], t0+25)
	if err != nil || okBarrier || h.coord.State != CoordEscalated {
		t.Fatalf("expected preCancelBarrier to abort to CoordEscalated on StateUnknownCancel, ok=%v state=%s err=%v", okBarrier, h.coord.State, err)
	}
	if err := h.handleGroupResetHalt(t0 + 26); !errors.Is(err, ErrUsage) {
		t.Fatalf("expected --reset-halt refused while StateUnknownCancel active, got %v", err)
	}

	_ = h.commitAndStepControlFact(timeline.NewControlFact(workTs, timeline.FactOrderCancel, workKey, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, RealmKey: spotRealm.String(), SleeveID: "carry",
		ClientOrderID: "work-cancel-fail", VenueOrderID: "V-WCF",
	}), WALKindEvent, spec.StateCanceled)
	spotExec.cancelErr = nil
	if err := h.handleGroupResetHalt(t0 + 27); err != nil {
		t.Fatalf("expected clean --reset-halt clearance, got %v", err)
	}
	if h.coord.State != CoordIdle || h.coord.EntryHalted {
		t.Fatalf("expected CoordIdle and EntryHalted=false after reset-halt, got %+v", h.coord)
	}

	if err := h.checkGroupRolloverAndDailyLoss(context.Background(), t0+30); err != nil {
		t.Fatalf("init rollover baseline: %v", err)
	}
	commitMark(btcPerp, "90000", t0+35)
	if err := h.checkGroupRolloverAndDailyLoss(context.Background(), t0+35); err != nil {
		t.Fatalf("daily loss check: %v", err)
	}
	if !h.coord.GroupDailyBaseline.DailyLossBreached || !h.coord.EntryHalted || !h.state.IsHalted(perpRealm) {
		t.Fatalf("expected max_group_daily_loss breach + EntryHalted + HaltDailyLoss, coord=%+v halted=%v", h.coord, h.state.IsHalted(perpRealm))
	}

	stSnap, _ := h.state.Snapshot()
	coordRaw, _ := marshalCoordinatorRaw(h.coord)
	snap := RealmSnapshot{
		SchemaVersion: snapshotSchemaVersion, StrategyID: "s1", SnapshotWALSeq: h.wal.LastSeq(),
		SavedAtUtcUs: t0 + 40, Coordinator: coordRaw,
	}
	applyRuntimeSnapshotToRealm(&snap, stSnap)
	_ = SaveSnapshotAtomic(RealmSnapshotPath(groupDir), snap)
	_ = h.wal.Close()
	_ = bindMemberRefsForGroup(memberBindArgs{realmRoot: root, groupDir: groupDir, groupID: doc.HedgeGroupID, realms: []spec.Realm{perpRealm, spotRealm}, nowUs: t0 + 40})

	spotExec.positions = []VenuePositionReport{{InstrumentID: btcSpot, SignedQty: mustInt128(t, "0.2")}, {InstrumentID: ethSpot, SignedQty: mustInt128(t, "1")}}
	perpExec.positions = []VenuePositionReport{{InstrumentID: btcPerp, SignedQty: mustInt128(t, "-0.2")}, {InstrumentID: ethPerp, SignedQty: mustInt128(t, "-1")}}
	spotExec.bal.Cash[spec.AssetUSDT] = st.View().Cash(spotRealm, spec.AssetUSDT)
	perpCash, _ := st.View().Cash(perpRealm, spec.AssetUSDT).Add(st.View().LockedCollateral(perpRealm, spec.AssetUSDT))
	perpExec.bal.Cash[spec.AssetUSDT] = perpCash
	walRes, err := RunEmergencyFlatten(context.Background(), EmergencyFlattenRequest{
		RealmRoot: root, Realm: spotRealm, HedgeGroupPath: groupCfgPath, Registry: reg, ReduceOnly: true,
		PortFactory: func(r spec.Realm, mt spec.MarketType) (VenuePorts, error) {
			if r == spotRealm {
				return VenuePorts{Exec: spotExec}, nil
			}
			return VenuePorts{Exec: perpExec}, nil
		},
	})
	if err != nil || !walRes.OfflinePath || walRes.FlattenedOrders != 4 {
		t.Fatalf("WAL-backed multi-realm offline flatten failed: res=%+v err=%v", walRes, err)
	}
}

func TestCoordinatorDustPartialCloseRelaxExhaustAndAutoRealmReplay(t *testing.T) {
	reg := loadTestRegistry(t)
	root := t.TempDir()
	spotRealm := mustRealm(t, "paper/BINANCE/spot_x")
	perpRealm := mustRealm(t, "paper/BINANCE/perp_x")
	btcSpot := mustInst(t, "BINANCE:spot:BTCUSDT")
	btcPerp := mustInst(t, "BINANCE:perp:BTCUSDT")
	doc := testCarryGroupDoc(spotRealm, perpRealm)
	doc.HedgeGroupID = "carry-dust-exhaust-01"
	groupDir := HedgeGroupDir(root, spec.EnvPaper, doc.HedgeGroupID)
	_ = EnsureRealmDirs(groupDir)

	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(btcSpot, "")
	interner.Intern(btcPerp, "")
	spotExec := newMockExecPort(reg, []spec.InstrumentID{btcSpot}, nil)
	perpExec := newMockExecPort(reg, []spec.InstrumentID{btcPerp}, nil)
	spotWrap := &autoQueryExec{mockExecPort: spotExec, status: spec.StateCanceled}
	perpWrap := &autoQueryExec{mockExecPort: perpExec, status: spec.StateCanceled}
	alerts := &mockAlertSink{}
	t0 := int64(1_770_000_000_000_000)

	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner,
		DefaultRealm: spotRealm, DefaultSleeveID: "carry",
		InstrumentRealms:  groupInstrumentRealms(doc),
		ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		MarginRules: map[spec.VenueID]spec.MarginRule{spec.VenueIDBinance: nil},
	}, &strictJSONStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	hdr := WALHeader{Magic: walMagicGroup, Env: spec.EnvPaper, HedgeGroupID: doc.HedgeGroupID, StrategyID: "s1"}
	wal, _ := CreateFramedLog(HedgeGroupWALPath(groupDir), hdr)
	wal.SetDefaultCorrelationRealm(perpRealm)

	h := &groupHost{
		cfg: HedgeGroupLiveConfig{Env: spec.EnvPaper, RealmRoot: root, Registry: reg, StrategyID: "s1", StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} }, AlertSink: alerts},
		doc: doc, groupDir: groupDir, primary: perpRealm, realms: []spec.Realm{perpRealm, spotRealm},
		reg: reg, interner: interner, state: st, wal: wal, header: hdr,
		ports:         map[spec.Realm]VenuePorts{spotRealm: {Exec: spotWrap}, perpRealm: {Exec: perpWrap}},
		lastReconcile: make(map[spec.Realm]int64), nonces: make(map[spec.VenueID]uint64),
		prevSpotQty: make(map[string]fixed.Int128), pendingLiqU: make(map[string]string),
		coord: CoordinatorSnapshot{HedgeGroupID: doc.HedgeGroupID, State: CoordIdle},
		nowFn: func() int64 { return t0 },
	}
	ensureCoordinatorMaps(&h.coord)

	seedBoot := func(r spec.Realm, amt string) {
		br := ledger.BootstrapRequest{
			AvailUs: t0, DefaultSleeveID: "carry",
			SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(t, amt)},
			Correlation:     spec.CorrelationEnvelope{Realm: r, SleeveID: "carry"},
		}
		f, _ := buildBootstrapLedgerFact(br, t0, "boot:"+r.String())
		if err := h.commitAndStepControlFact(f, WALKindLedgerEvent, spec.StateNone); err != nil {
			t.Fatal(err)
		}
	}
	seedBoot(spotRealm, "100000")
	seedBoot(perpRealm, "20000")
	baseSnap, _ := h.state.Snapshot()
	coordInitRaw, _ := marshalCoordinatorRaw(h.coord)
	initSnap := RealmSnapshot{
		SchemaVersion: snapshotSchemaVersion, StrategyID: "s1", SnapshotWALSeq: h.wal.LastSeq(),
		SavedAtUtcUs: t0, Coordinator: coordInitRaw,
	}
	applyRuntimeSnapshotToRealm(&initSnap, baseSnap)
	if err := SaveSnapshotAtomic(RealmSnapshotPath(groupDir), initSnap); err != nil {
		t.Fatal(err)
	}

	commitMark := func(id spec.InstrumentID, px string, tsUs int64) {
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		mf := timeline.NewMarkIndexFact(ts, h.interner.Intern(id, ""), timeline.MarkIndexPayload{Mark: mustInt128(t, px), Index: mustInt128(t, px)})
		rec, _ := EncodeFactWALRecord(mf, WALTransition{Kind: WALKindFACT}, h.interner)
		_, _ = h.wal.AppendAndSync(rec)
		_, _ = runtime.Step(h.state, mf)
	}
	commitMark(btcSpot, "50000", t0+1)
	commitMark(btcPerp, "50000", t0+1)

	stepFill := func(r spec.Realm, id spec.InstrumentID, side spec.Side, qty, cid string, tsUs int64) {
		key := h.interner.Intern(id, "")
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		_ = h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderDispatched, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
			RealmKey: r.String(), SleeveID: "carry", ClientOrderID: cid,
			Side: encodeSideUint8(side), OrderType: encodeOrderTypeUint8(spec.OrderLimit), TIF: encodeTIFUint8(spec.TIFGTC),
			Qty: mustInt128(t, qty), LimitPrice: mustInt128(t, "50000"), SubmittedAtUs: tsUs,
		}), WALKindPreSubmit, spec.StateDispatching)
		_ = h.commitAndStepControlFact(timeline.NewControlFact(ts, timeline.FactOrderFill, key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: r.String(), SleeveID: "carry",
			ClientOrderID: cid, VenueOrderID: "V-" + cid, VenueFillID: "F-" + cid,
			Qty: mustInt128(t, qty), Price: mustInt128(t, "50000"), FeeAsset: "USDT", Fee: mustInt128(t, "0"),
		}), WALKindEvent, spec.StateFilled)
	}
	stepFill(spotRealm, btcSpot, spec.SideBuy, "1", "c-buy-1", t0+2)
	h.recordSpotBaseFeeDust(spotDustFillArgs{leg: doc.Legs[0], filledQty: mustInt128(t, "1"), fee: mustInt128(t, "0.001"), feeAsset: "BTC", nowUs: t0 + 2})
	h.syncSpotDustAfterPositionChange("BTC", doc.Legs)
	if h.coord.KnownBaseFeeDust["BTC"].Cmp(mustInt128(t, "0.001")) != 0 {
		t.Fatalf("expected known dust 0.001, got %s", h.coord.KnownBaseFeeDust["BTC"])
	}
	stepFill(spotRealm, btcSpot, spec.SideSell, "0.6", "c-sell-1", t0+3)
	h.syncSpotDustAfterPositionChange("BTC", doc.Legs)
	if h.coord.KnownBaseFeeDust["BTC"].Cmp(mustInt128(t, "0.0004")) != 0 {
		t.Fatalf("expected proportional partial-close scaled dust 0.0004, got %s", h.coord.KnownBaseFeeDust["BTC"])
	}

	spotExec.submitErr = ErrOrderRejected
	if err := h.evaluateCoordinator(context.Background(), t0+4); err != nil {
		t.Fatalf("evaluateCoordinator relax exhaust: %v", err)
	}
	if h.coord.State != CoordEscalated || !h.coord.EntryHalted || len(spotExec.submitted) != doc.PriceRelaxSteps {
		t.Fatalf("expected CoordEscalated after %d price_relax_steps, state=%s submitted=%d", doc.PriceRelaxSteps, h.coord.State, len(spotExec.submitted))
	}

	liveSnap, _ := h.state.Snapshot()
	finalSeq := h.wal.LastSeq()
	_ = h.wal.Close()
	rep, err := ReplayMultiRealmForensic(groupDir, MultiRealmReplayConfig{
		Registry:        reg,
		StrategyFactory: func() runtime.Strategy { return &strictJSONStrategy{} },
	})
	if err != nil {
		t.Fatalf("ReplayMultiRealmForensic without HedgeGroupPath: %v", err)
	}
	if rep.FinalWALSeq != finalSeq || rep.RollingHash != liveSnap.RollingHash || rep.CoordinatorState.State != CoordEscalated {
		t.Fatalf("auto-inferred multi-realm replay mismatch: seq=%d/%d hash=%v/%v state=%s", rep.FinalWALSeq, finalSeq, rep.RollingHash, liveSnap.RollingHash, rep.CoordinatorState.State)
	}
}

type autoQueryExec struct {
	*mockExecPort
	status spec.OrderState
}

func (a *autoQueryExec) SubmitOrder(ctx context.Context, req SubmitOrderReq) (SubmitOrderResp, error) {
	resp, err := a.mockExecPort.SubmitOrder(ctx, req)
	if err != nil {
		return resp, err
	}
	a.mu.Lock()
	a.orderByCID[req.ClientOrderID] = OrderStatusReport{
		ClientOrderID: req.ClientOrderID,
		VenueOrderID:  resp.VenueOrderID,
		InstrumentID:  req.InstrumentID,
		Side:          req.Side,
		Qty:           req.Qty,
		State:         a.status,
	}
	a.mu.Unlock()
	return resp, nil
}

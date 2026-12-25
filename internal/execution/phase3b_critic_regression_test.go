package execution

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/hlmargin"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func TestRegressionOnChainCLOBTrackerConcurrentNonceRace(t *testing.T) {
	nowUs := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC).UnixMicro()
	tr := NewOnChainCLOBTracker(0, "", 0)
	const workers = 16
	const iters = 100
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := make(map[uint64]bool, workers*iters)
	dups := 0
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			runConcurrentTrackerWorker(t, tr, nowUs, id, iters, &mu, seen, &dups)
		}(g)
	}
	wg.Wait()
	if dups > 0 {
		t.Fatalf("duplicate nonces across %d goroutines: dups=%d unique=%d", workers, dups, len(seen))
	}
}

func runConcurrentTrackerWorker(t *testing.T, tr *OnChainCLOBTracker, nowUs int64, id, iters int, mu *sync.Mutex, seen map[uint64]bool, dups *int) {
	t.Helper()
	for i := 0; i < iters; i++ {
		n, err := invokeConcurrentTrackerOp(tr, nowUs, id+i)
		if err != nil {
			t.Errorf("worker %d iter %d err: %v", id, i, err)
			return
		}
		if n == 0 {
			continue
		}
		mu.Lock()
		if seen[n] {
			*dups++
		}
		seen[n] = true
		mu.Unlock()
	}
}

func invokeConcurrentTrackerOp(tr *OnChainCLOBTracker, nowUs int64, op int) (uint64, error) {
	switch op % 4 {
	case 0:
		n, _, err := tr.NextOrderNonce(nowUs, 0)
		return n, err
	case 1:
		return tr.NextCancelNonce(nowUs, 0)
	case 2:
		n, _, err := tr.PeekNextOrderNonce(nowUs, 0, 0)
		if err == nil {
			tr.CommitNonce(n)
		}
		return n, err
	default:
		p, ok, err := tr.PrepareScheduleCancel(nowUs, 0, OnChainScheduleCancelMinMs)
		if ok {
			return p.Nonce, err
		}
		return 0, err
	}
}

type regressionTransientFirstMock struct {
	*onchainMockExec
	calls int
}

func (m *regressionTransientFirstMock) BroadcastSigned(ctx context.Context, tx SignedTx) (SubmitOrderResp, error) {
	m.mu.Lock()
	m.calls++
	c := m.calls
	m.mu.Unlock()
	if c == 1 {
		return SubmitOrderResp{}, errors.New("transient transport error")
	}
	return m.onchainMockExec.BroadcastSigned(ctx, tx)
}

func TestRegressionMultiAssetEmergencyFlattenRetryCIDCollision(t *testing.T) {
	reg := loadTestRegistry(t)
	realm := mustRealm(t, "paper/HYPERLIQUID/regflatten")
	btcHL := mustInst(t, "HYPERLIQUID:perp:BTC")
	ethHL := mustInst(t, "HYPERLIQUID:perp:ETH")
	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(btcHL, spec.BoardPERP)
	interner.Intern(ethHL, spec.BoardPERP)

	root := shortTmpDir(t)
	realmDir := RealmDir(root, realm)
	if err := EnsureRealmDirs(realmDir); err != nil {
		t.Fatal(err)
	}
	wal, err := CreateFramedLog(RealmActiveWALPath(realmDir), WALHeader{
		Env: spec.EnvPaper, Venue: spec.VenueIDHyperliquid, Account: "regflatten", StrategyID: "s",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()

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
	bf, err := buildBootstrapLedgerFact(ledger.BootstrapRequest{
		AvailUs: nowUs, DefaultSleeveID: "DEFAULT",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDC: mustInt128(t, "50000")},
		Positions: []ledger.BootstrapPosition{
			{InstrumentID: btcHL, SleeveID: "DEFAULT", SignedQty: mustInt128(t, "0.1"), AvgEntry: mustInt128(t, "50000"), InitialMargin: mustInt128(t, "250"), MarginMode: spec.MarginCross},
			{InstrumentID: ethHL, SleeveID: "DEFAULT", SignedQty: mustInt128(t, "1"), AvgEntry: mustInt128(t, "3000"), InitialMargin: mustInt128(t, "150"), MarginMode: spec.MarginCross},
		},
		Correlation: spec.CorrelationEnvelope{Realm: realm, SleeveID: "DEFAULT"},
	}, nowUs, "boot:regflatten")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Step(st, bf); err != nil {
		t.Fatal(err)
	}

	exec := &regressionTransientFirstMock{onchainMockExec: newOnchainMockExec(reg, []spec.InstrumentID{btcHL, ethHL}, nowUs/1000)}
	cid1 := runtime.DeriveExternalClientOrderID(realm, "DEFAULT", 1)
	cid2 := runtime.DeriveExternalClientOrderID(realm, "DEFAULT", 2)
	cid3 := runtime.DeriveExternalClientOrderID(realm, "DEFAULT", 3)
	exec.orderByCID[cid1] = OrderStatusReport{InstrumentID: btcHL, State: spec.StateRejected}
	exec.orderByCID[cid2] = OrderStatusReport{
		InstrumentID: btcHL, State: spec.StateFilled, FilledQty: mustInt128(t, "0.1"), AvgFillPrice: mustInt128(t, "50000"),
		Fills: []FillReport{{VenueFillID: "f1", Qty: mustInt128(t, "0.1"), Price: mustInt128(t, "50000"), FeeAsset: spec.AssetUSDC, ExecutedAtUs: nowUs}},
	}
	exec.orderByCID[cid3] = OrderStatusReport{
		InstrumentID: ethHL, State: spec.StateFilled, FilledQty: mustInt128(t, "1"), AvgFillPrice: mustInt128(t, "3000"),
		Fills: []FillReport{{VenueFillID: "f2", Qty: mustInt128(t, "1"), Price: mustInt128(t, "3000"), FeeAsset: spec.AssetUSDC, ExecutedAtUs: nowUs}},
	}
	curUs := nowUs
	sent, err := executeStateFlatten(context.Background(), flattenCtx{
		realm: realm, state: st, wal: wal, interner: interner, reg: reg,
		exec: exec, signed: exec, onchain: NewOnChainCLOBTracker(1, "", 0),
		slip: fixed.MustBps(50), nowUs: nowUs, nowFn: func() int64 { curUs += 20_000_000; return curUs },
	})
	if err != nil {
		t.Fatalf("multi-asset flatten with retry failed: sent=%d err=%v", sent, err)
	}
	if sent != 2 {
		t.Fatalf("expected 2 flatten orders, got %d", sent)
	}
}

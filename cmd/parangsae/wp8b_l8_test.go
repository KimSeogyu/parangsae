package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp8bLiveFiles struct {
	*liveTestHost
	dir     string
	wal     string
	ledger  string
	cache   string
	tokPath string
}

func newWP8bLiveFiles(t *testing.T) wp8bLiveFiles {
	t.Helper()
	dir := t.TempDir()
	return wp8bLiveFiles{
		liveTestHost: newLiveTestHost(wp8bLegacyTestsAssumeOpenMarket),
		dir:          dir,
		wal:          filepath.Join(dir, "orders.wal.jsonl"),
		ledger:       filepath.Join(dir, "ledger_snapshot.json"),
		cache:        filepath.Join(dir, "dart_docs"),
		tokPath:      filepath.Join(dir, "kis_token.json"),
	}
}

func (f wp8bLiveFiles) args(v *wp8bVenue, extra ...string) []string {
	out := []string{
		"live",
		"--mode=paper",
		"--strategy=tender",
		"--wal=" + f.wal,
		"--ledger-state=" + f.ledger,
		"--cache-dir=" + f.cache,
		"--kis-base-url=" + v.srv.URL,
		"--dart-base-url=" + v.srv.URL,
		"--once",
	}
	return append(out, extra...)
}

func wp8bKISClient(t *testing.T, v *wp8bVenue, f wp8bLiveFiles) *kis.Client {
	t.Helper()
	c, err := kis.NewClient(kis.Config{
		AppKey:         "wp8b-key",
		AppSecret:      "wp8b-secret",
		AccountNo:      "50123456-01",
		Mode:           execution.ModePaper,
		BaseURL:        v.srv.URL,
		TokenCachePath: f.tokPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func wp8bSetupLive(t *testing.T, cashWon int64) (*wp8bVenue, wp8bLiveFiles) {
	t.Helper()
	v := newWP8bVenue(t, cashWon)
	f := newWP8bLiveFiles(t)
	cash, err := fixed.CashFromInt(cashWon)
	if err != nil {
		t.Fatal(err)
	}
	st := newLiveRuntimeState()
	if err := saveLiveSnapshot(f.ledger, ledger.New(cash, ledger.AccountingFIFO), st); err != nil {
		t.Fatal(err)
	}
	return v, f
}

func wp8bDispatchMarket(t *testing.T, g *execution.GuardedExecutor, led *ledger.Ledger, cid string, side ledger.Side, qtyWhole, expectedWon int64) execution.OrderReport {
	t.Helper()
	qty, _ := fixed.QtyFromInt(qtyWhole)
	px, _ := fixed.PriceFromInt(expectedWon)
	nowUs := timeline.UtcMicros(time.Now().UTC().UnixMicro())
	rep, err := g.Dispatch(context.Background(), led, execution.OrderRequest{
		ClientOrderID: cid,
		IntentID:      "intent:" + cid,
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          side,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           qty,
		ExpectedPrice: px,
		DecisionTime:  timeline.NewDecisionTime(nowUs),
		Date:          timeline.DateFromKSTMicros(nowUs),
	})
	if err != nil {
		t.Fatalf("dispatch %s: %v", cid, err)
	}
	if rep.State != execution.StateAcked {
		t.Fatalf("dispatch %s: state %s, want Acked", cid, rep.State)
	}
	return rep
}

type wp8bFillStep struct {
	totQty    int64
	totAmtWon int64
	avgWon    int64
}

type wp8bCrashCase struct {
	name       string
	steps      []wp8bFillStep
	brokerCash int64
	brokerQty  int64
}

func wp8bRunFillScenario(t *testing.T, tc wp8bCrashCase, applyBeforeRestart []bool) (*ledger.Ledger, int, string) {
	t.Helper()
	v, f := wp8bSetupLive(t, 50_000_000)
	kc := wp8bKISClient(t, v, f)
	led, st, err := loadLiveSnapshot(f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	wal, err := execution.OpenWAL(f.wal)
	if err != nil {
		t.Fatal(err)
	}
	g, err := execution.NewGuardedExecutor(kc, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	runner := &liveRunner{guard: g, wal: wal, quotes: kc, ledgerStatePath: f.ledger, led: led, state: st, logger: wp8bDiscardLogger()}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	rep := wp8bDispatchMarket(t, g, led, "l8-buy-1", ledger.SideBuy, 10, 60_000)
	for i, step := range tc.steps {
		v.fillOrder(rep.BrokerOrderID, step.totQty, step.totAmtWon, step.avgWon)
		if applyBeforeRestart[i] {
			if err := runner.syncWorkingOrders(context.Background(), today); err != nil {
				t.Fatalf("step %d: in-process sync+apply: %v", i, err)
			}
			continue
		}
		deltas, err := g.SyncWorkingOrders(context.Background(), today)
		if err != nil || len(deltas) != 1 {
			t.Fatalf("step %d: SyncWorkingOrders deltas=%d err=%v, want 1 delta persisted as POST_FILL", i, len(deltas), err)
		}
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}
	v.setAccount(tc.brokerCash, map[string]int64{"005930": tc.brokerQty})
	rc, out := f.run(t, f.args(v))
	finalLed, _, err := loadLiveSnapshot(f.ledger)
	if err != nil {
		t.Fatalf("reload snapshot after restart: %v", err)
	}
	return finalLed, rc, out
}

func wp8bLedgerSummary(t *testing.T, led *ledger.Ledger) (int64, int64, int64, int64) {
	t.Helper()
	pending, err := led.PendingCash()
	if err != nil {
		t.Fatal(err)
	}
	var qty, basis int64
	if pos := led.Positions["005930"]; pos != nil {
		qty = pos.Qty.Ticks()
		basis = pos.CostBasisTicks
	}
	return led.Cash.Ticks() + pending.Ticks(), qty, basis, led.FeesPaid.Ticks()
}

func TestWP8bL8FillPersistedInWALButNotLedgerIsReappliedOnRestart(t *testing.T) {
	t.Parallel()
	cases := []wp8bCrashCase{
		{
			name:       "single_fill",
			steps:      []wp8bFillStep{{totQty: 10, totAmtWon: 600_000, avgWon: 60_000}},
			brokerCash: 50_000_000 - 600_000 - 120,
			brokerQty:  10,
		},
		{
			name: "two_slice_partial_then_full",
			steps: []wp8bFillStep{
				{totQty: 4, totAmtWon: 240_000, avgWon: 60_000},
				{totQty: 10, totAmtWon: 615_000, avgWon: 61_500},
			},
			brokerCash: 50_000_000 - 615_000 - 123,
			brokerQty:  10,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allApplied := make([]bool, len(tc.steps))
			for i := range allApplied {
				allApplied[i] = true
			}
			controlLed, controlRC, controlOut := wp8bRunFillScenario(t, tc, allApplied)
			if controlRC != 0 {
				t.Fatalf("control (fills applied before restart) exit %d, want 0\n%s", controlRC, controlOut)
			}
			cCash, cQty, cBasis, cFees := wp8bLedgerSummary(t, controlLed)
			for crashAt := range tc.steps {
				applied := make([]bool, len(tc.steps))
				for i := range applied {
					applied[i] = i < crashAt
				}
				crashLed, rc, out := wp8bRunFillScenario(t, tc, applied)
				if rc != 0 {
					t.Fatalf("crash after POST_FILL of step %d: restart exit %d, want 0 (WAL fill must be re-applied before Reconcile)\n%s", crashAt, rc, out)
				}
				cash, qty, basis, fees := wp8bLedgerSummary(t, crashLed)
				if cash != cCash || qty != cQty || basis != cBasis || fees != cFees {
					t.Fatalf("crash after step %d: ledger cash=%d qty=%d basis=%d fees=%d, control cash=%d qty=%d basis=%d fees=%d", crashAt, cash, qty, basis, fees, cCash, cQty, cBasis, cFees)
				}
			}
		})
	}
}

func TestWP8bL8BootstrapOverFilledWALSeedsAppliedFillsWithoutDoubleCount(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		syncBeforeRun bool
	}{
		{name: "wal_already_synced", syncBeforeRun: true},
		{name: "broker_filled_while_wal_still_acked", syncBeforeRun: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := newWP8bVenue(t, 50_000_000)
			f := newWP8bLiveFiles(t)
			kc := wp8bKISClient(t, v, f)
			wal, err := execution.OpenWAL(f.wal)
			if err != nil {
				t.Fatal(err)
			}
			g, err := execution.NewGuardedExecutor(kc, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
			if err != nil {
				t.Fatal(err)
			}
			cash, _ := fixed.CashFromInt(50_000_000)
			rep := wp8bDispatchMarket(t, g, ledger.New(cash, ledger.AccountingFIFO), "l8-boot-1", ledger.SideBuy, 10, 60_000)
			v.fillOrder(rep.BrokerOrderID, 10, 600_000, 60_000)
			if tc.syncBeforeRun {
				today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
				if _, err := g.SyncWorkingOrders(context.Background(), today); err != nil {
					t.Fatal(err)
				}
			}
			if err := wal.Close(); err != nil {
				t.Fatal(err)
			}
			v.setAccount(50_000_000-600_000-120, map[string]int64{"005930": 10})

			if rc, out := f.run(t, f.args(v, "--bootstrap-from-broker")); rc != 0 {
				t.Fatalf("bootstrap over filled WAL exit %d, want 0\n%s", rc, out)
			}
			if rc, out := f.run(t, f.args(v)); rc != 0 {
				t.Fatalf("restart after bootstrap exit %d, want 0 (bootstrapped fills must not be re-applied)\n%s", rc, out)
			}
			led, _, err := loadLiveSnapshot(f.ledger)
			if err != nil {
				t.Fatal(err)
			}
			if got := livePosQty(led, "005930").Ticks(); got != 10*fixed.Scale {
				t.Fatalf("position after restart = %d ticks, want 10 shares", got)
			}
		})
	}
}

func TestWP8bL8SnapshotWithoutAppliedFillsIsRejected(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "legacy.json")
	body := `{"initial_cash_ticks": 100000000000, "cash_ticks": 100000000000, "accounting": "FIFO"}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := loadLiveSnapshot(p)
	if err == nil || !strings.Contains(err.Error(), "applied_fills") {
		t.Fatalf("snapshot without applied_fills watermark must be rejected, got %v", err)
	}
}

func TestWP8bL8SnapshotAppliedFillAbsentFromWALFailsStartup(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	body := `{"initial_cash_ticks": 5000000000000000, "cash_ticks": 5000000000000000, "accounting": "FIFO", "booked_loss_ticks": {}, "applied_fills": {"ghost-order": {"qty_ticks": 1000000000, "notional_ticks": 60000000000000}}}`
	if err := os.WriteFile(f.ledger, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	rc, out := f.run(t, f.args(v))
	if rc != 1 || !strings.Contains(out, "ghost-order") {
		t.Fatalf("snapshot fill for an order missing from the WAL must fail startup with exit 1, got %d\n%s", rc, out)
	}
}

func TestWP8bL8DailyLossRecordedEvenWhenSnapshotSaveFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cash, _ := fixed.CashFromInt(10_000_000)
	port := &wp8bStaticPort{cash: cash}
	wal, err := execution.OpenWAL(filepath.Join(dir, "loss.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()
	guard, err := execution.NewGuardedExecutor(port, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	runner := &liveRunner{
		guard:           guard,
		wal:             wal,
		ledgerStatePath: filepath.Join(blocker, "ledger.json"),
		led:             ledger.New(cash, ledger.AccountingFIFO),
		state:           newLiveRuntimeState(),
		logger:          wp8bDiscardLogger(),
	}
	day := timeline.MakeDate(2026, time.December, 22)
	qty, _ := fixed.QtyFromInt(10)
	px, _ := fixed.PriceFromInt(50_000)
	fee, _ := fixed.NotionalFromInt(100)
	zero, _ := fixed.NewNotional(0)
	notional, _ := fixed.CalcNotional(px, qty)
	err = runner.recordFillEventsAndLoss(day, "loss-1", []ledger.FillEvent{{Date: day, SettleDate: day, Symbol: "005930", Side: ledger.SideBuy, Qty: qty, Price: px, Fee: fee, Tax: zero}}, liveAppliedFill{qtyTicks: qty.Ticks(), notionalTicks: notional.Ticks()})
	if err == nil {
		t.Fatal("expected snapshot save into a non-directory parent to fail")
	}
	if got := guard.DailyLoss(day).Ticks(); got != fee.Ticks() {
		t.Fatalf("daily loss must be recorded before the snapshot write: got %d want %d", got, fee.Ticks())
	}
	if livePosQty(runner.led, "005930").Ticks() != qty.Ticks() {
		t.Fatal("in-memory ledger must keep the WAL-backed fill after a failed snapshot write")
	}
}

func TestWP8bL8CancelWithPartialFillKeepsWatermarkInStepWithWAL(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	kc := wp8bKISClient(t, v, f)
	led, st, err := loadLiveSnapshot(f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	wal, err := execution.OpenWAL(f.wal)
	if err != nil {
		t.Fatal(err)
	}
	g, err := execution.NewGuardedExecutor(kc, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}
	runner := &liveRunner{guard: g, wal: wal, quotes: kc, ledgerStatePath: f.ledger, led: led, state: st, logger: wp8bDiscardLogger()}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	rep := wp8bDispatchMarket(t, g, led, "l8-cancel-1", ledger.SideBuy, 10, 60_000)
	v.fillOrder(rep.BrokerOrderID, 4, 240_000, 60_000)
	if err := runner.cancelWorkingOrder(context.Background(), today, "l8-cancel-1"); err != nil {
		t.Fatalf("cancel with partial fill: %v", err)
	}
	if got := livePosQty(runner.led, "005930").Ticks(); got != 4*fixed.Scale {
		t.Fatalf("partial fill on cancel must reach the ledger, got %d ticks", got)
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}
	v.setAccount(50_000_000-240_000-48, map[string]int64{"005930": 4})
	if rc, out := f.run(t, f.args(v)); rc != 0 {
		t.Fatalf("restart after a cancel with a partial fill exit %d, want 0\n%s", rc, out)
	}
	led2, _, err := loadLiveSnapshot(f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	if got := livePosQty(led2, "005930").Ticks(); got != 4*fixed.Scale {
		t.Fatalf("restart must not re-apply the cancel fill, position %d ticks", got)
	}
}

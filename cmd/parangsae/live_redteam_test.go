package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestRT_V05_RunLiveRejectsPlaintextRemoteHTTPBaseURL(t *testing.T) {
	setMockLiveCreds(t)
	dir := t.TempDir()
	rc := run([]string{
		"live",
		"--mode=live",
		"--confirm-live",
		"--allow-unverified",
		"--max-order-krw=5000000",
		"--max-daily-loss-krw=500000",
		"--strategy=tender",
		"--wal=" + filepath.Join(dir, "v05.wal.jsonl"),
		"--ledger-state=" + filepath.Join(dir, "v05.ledger.json"),
		"--cache-dir=" + filepath.Join(dir, "docs"),
		"--kis-base-url=http://openapi.koreainvestment.com:9443",
		"--bootstrap-from-broker",
		"--once",
	})
	if rc == 0 {
		t.Fatal("expected runLive --mode=live with plaintext non-loopback http:// --kis-base-url to fail")
	}
}

func TestRT_V08_LoadLiveSnapshotRejectsPoisonedState(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cases := []struct {
		name string
		body string
	}{
		{
			name: "negative_cash_without_positions",
			body: `{
				"initial_cash_ticks": 100000000000,
				"cash_ticks": -999999999999,
				"accounting": "FIFO"
			}`,
		},
		{
			name: "negative_initial_cash",
			body: `{
				"initial_cash_ticks": -100,
				"cash_ticks": 0,
				"accounting": "FIFO"
			}`,
		},
		{
			name: "zero_cost_basis_position",
			body: `{
				"initial_cash_ticks": 100000000000,
				"cash_ticks": 100000000000,
				"accounting": "FIFO",
				"positions": {
					"005930": {
						"symbol": "005930",
						"qty_ticks": 1000000000,
						"cost_basis_ticks": 0,
						"lots": [
							{"qty_ticks": 1000000000, "cost_price_ticks": 0, "cost_basis_ticks": 0, "acquired_date": "2026-12-22"}
						]
					}
				}
			}`,
		},
		{
			name: "conservation_violation",
			body: `{
				"initial_cash_ticks": 100000000000,
				"cash_ticks": 999999999999,
				"accounting": "FIFO"
			}`,
		},
		{
			name: "duplicate_whitespace_symbol",
			body: `{
				"initial_cash_ticks": 100000000000,
				"cash_ticks": 50000000000,
				"accounting": "AVG_COST",
				"positions": {
					"005930": {"symbol": "005930", "qty_ticks": 100000000, "cost_basis_ticks": 25000000000},
					" 005930 ": {"symbol": "005930", "qty_ticks": 500000000, "cost_basis_ticks": 25000000000}
				}
			}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".json")
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := loadLiveSnapshot(p); err == nil {
				t.Fatalf("%s: expected loadLiveSnapshot to reject poisoned snapshot", tc.name)
			}
		})
	}
}

func TestRT_V18_BuyFeesTrackedInDailyLossAndNoOpLiveStrategiesRejected(t *testing.T) {
	t.Parallel()
	for _, noop := range []string{"buyback_cliff", "dividend_carry", "cb_refix"} {
		if _, _, err := resolveLiveStrategy(noop); err == nil {
			t.Fatalf("expected resolveLiveStrategy(%q) to fail for unsupported no-op live strategy", noop)
		}
	}
	for _, okStrat := range []string{"tender", "rights"} {
		if _, _, err := resolveLiveStrategy(okStrat); err != nil {
			t.Fatalf("expected resolveLiveStrategy(%q) to succeed, got %v", okStrat, err)
		}
	}

	dt := timeline.MakeDate(2026, time.December, 22)
	initCash, _ := fixed.CashFromInt(10_000_000)
	maxLoss, _ := fixed.NotionalFromInt(100_000)
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	buyFee200k, _ := fixed.NotionalFromInt(200_000)
	zeroNot, _ := fixed.NewNotional(0)

	port := &staticAccountPort{
		mode: execution.ModePaper,
		acct: execution.AccountState{Cash: initCash},
	}
	wal, err := execution.OpenWAL(filepath.Join(t.TempDir(), "v18.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()
	guard, err := execution.NewGuardedExecutor(port, execution.LiveSafetyFlags{
		Mode:            execution.ModePaper,
		MaxDailyLossKRW: maxLoss,
	}, wal)
	if err != nil {
		t.Fatal(err)
	}
	runner := &liveRunner{
		guard:           guard,
		wal:             wal,
		ledgerStatePath: filepath.Join(t.TempDir(), "v18_ledger.json"),
		led:             ledger.New(initCash, ledger.AccountingFIFO),
		state:           newLiveRuntimeState(),
		logger:          slog.New(slog.NewJSONHandler(io.Discard, nil)),
	}

	notional500k, _ := fixed.CalcNotional(px50k, qty10)
	if err := runner.recordFillEventsAndLoss(dt, "buy-fee-1", []ledger.FillEvent{{
		Date:       dt,
		SettleDate: dt,
		Symbol:     "005930",
		Side:       ledger.SideBuy,
		Qty:        qty10,
		Price:      px50k,
		Fee:        buyFee200k,
		Tax:        zeroNot,
	}}, liveAppliedFill{qtyTicks: qty10.Ticks(), notionalTicks: notional500k.Ticks()}); err != nil {
		t.Fatalf("recordFillEventsAndLoss failed: %v", err)
	}
	if guard.DailyLoss(dt).Ticks() != buyFee200k.Ticks() {
		t.Fatalf("expected buy fee 200,000 recorded in DailyLoss, got %d", guard.DailyLoss(dt).Ticks())
	}
	if !guard.IsHalted() {
		t.Fatal("expected buy fee 200,000 > MaxDailyLossKRW 100,000 to latch halt")
	}
}

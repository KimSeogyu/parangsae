package execution

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2CrashedPreSubmitWAL(t *testing.T, attempt int) string {
	t.Helper()
	walPath := filepath.Join(t.TempDir(), "orders.wal.jsonl")
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := wal.Append(WALRecord{
		Kind:               "PRE_SUBMIT",
		TimestampUs:        timeline.MakeDate(2026, 12, 21).KSTMarketOpenMicros(),
		ClientOrderID:      "w2-crash",
		IntentID:           "w2-crash-intent",
		Attempt:            attempt,
		Symbol:             "005930",
		Market:             instrument.MarketKRXKOSPI,
		Side:               ledger.SideBuy,
		OrderType:          OrderMarket,
		TIF:                TIFDay,
		State:              StatePendingNew,
		Sent:               true,
		OrderQtyTicks:      10 * fixed.Scale,
		PriceTicks:         50_000 * fixed.Scale,
		ExpectedPriceTicks: 50_000 * fixed.Scale,
	}); err != nil {
		t.Fatal(err)
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}
	return walPath
}

func w2Restart(t *testing.T, port ExecutionPort, walPath string) (*GuardedExecutor, *WAL) {
	t.Helper()
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wal.Close() })
	g, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		t.Fatalf("the WAL must replay: %v", err)
	}
	g.SetClock(func() timeline.UtcMicros { return timeline.MakeDate(2026, 12, 22).KSTMarketOpenMicros() })
	return g, wal
}

func TestW2CrashedPreSubmitResolvedAsNotFoundReplaysOnEveryLaterStart(t *testing.T) {
	cases := []struct {
		name      string
		attempt   int
		wantState OrderState
	}{
		{"retry_budget_left", 0, StatePendingNew},
		{"last_attempt", DefaultMaxAttempts - 1, StateRejected},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			port := &scriptedPort{mode: ModePaper}
			port.queryFn = func(context.Context, string, string, string, timeline.Date) (OrderReport, error) {
				return OrderReport{}, ErrOrderNotFound
			}
			walPath := w2CrashedPreSubmitWAL(t, tc.attempt)
			g, wal := w2Restart(t, port, walPath)
			if e, _ := g.Order("w2-crash"); e.State != StateUnknown || !g.IsHalted() {
				t.Fatalf("a crash after PRE_SUBMIT must start as Unknown+HALT: state=%s halted=%v", e.State, g.IsHalted())
			}
			rep, err := g.ResolveUnknown(context.Background(), "w2-crash", timeline.MakeDate(2026, 12, 21), true)
			if err != nil || rep.State != tc.wantState {
				t.Fatalf("resolve: %+v err=%v want %s", rep, err, tc.wantState)
			}
			before, _ := g.Order("w2-crash")
			for restart := 1; restart <= 2; restart++ {
				if err := wal.Close(); err != nil {
					t.Fatal(err)
				}
				g, wal = w2Restart(t, port, walPath)
				if after, _ := g.Order("w2-crash"); after != before {
					t.Fatalf("restart %d must restore the resolved order:\nbefore=%+v\nafter =%+v", restart, before, after)
				}
			}
			if tc.wantState != StatePendingNew {
				return
			}
			local := wp8aLedger()
			port.account = AccountState{Cash: local.Cash}
			if err := g.Reconcile(context.Background(), local, 0); err != nil {
				t.Fatal(err)
			}
			if err := g.OperatorReset(timeline.MakeDate(2026, 12, 22)); err != nil {
				t.Fatal(err)
			}
			rep, err = g.Dispatch(context.Background(), local, wp8aRequest(g, "w2-retry", "w2-crash-intent"))
			if err != nil || rep.State != StateAcked {
				t.Fatalf("the intent must be dispatchable again: %+v err=%v", rep, err)
			}
			if err := wal.Close(); err != nil {
				t.Fatal(err)
			}
			g, _ = w2Restart(t, port, walPath)
			old, _ := g.Order("w2-crash")
			retry, _ := g.Order("w2-retry")
			if old.State != StateCanceled || retry.State != StateAcked || retry.Attempt != 1 {
				t.Fatalf("replay after the retry: old=%s retry=%s attempt=%d", old.State, retry.State, retry.Attempt)
			}
		})
	}
}

func TestW2UnsentPendingNewResetStaysCorruptWithoutAResolvableOrder(t *testing.T) {
	const preSubmit = `{"kind":"PRE_SUBMIT","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000}`
	const unsentQuery = `{"kind":"QUERY","client_order_id":"c1","state":"PendingNew","sent":false,"order_qty_ticks":1000000000,"attempt":1}`
	cases := []struct {
		name  string
		lines []string
	}{
		{"report_instead_of_query", []string{preSubmit, `{"kind":"REPORT","client_order_id":"c1","state":"PendingNew","sent":false,"order_qty_ticks":1000000000,"attempt":1}`}},
		{"acked_before_query", []string{preSubmit, `{"kind":"REPORT","client_order_id":"c1","state":"Acked","sent":true,"acked":true,"order_qty_ticks":1000000000,"broker_order_id":"B1"}`, unsentQuery}},
		{"cancel_pending_before_query", []string{preSubmit, `{"kind":"CANCEL_REQ","client_order_id":"c1","state":"PendingCancel","sent":true,"order_qty_ticks":1000000000}`, unsentQuery}},
		{"bound_before_query", []string{preSubmit, `{"kind":"BIND","client_order_id":"c1","state":"PendingNew","sent":true,"order_qty_ticks":1000000000,"broker_order_id":"B1"}`, unsentQuery}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			walPath := filepath.Join(t.TempDir(), "orders.wal.jsonl")
			if err := os.WriteFile(walPath, []byte(strings.Join(tc.lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			wal, err := OpenWAL(walPath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = wal.Close() }()
			if _, err := NewGuardedExecutor(&scriptedPort{mode: ModePaper}, LiveSafetyFlags{Mode: ModePaper}, wal); !errors.Is(err, ErrCorruptWAL) {
				t.Fatalf("expected ErrCorruptWAL, got %v", err)
			}
		})
	}
}

package execution

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
)

type stubPort struct {
	mode    Mode
	account AccountState
	fills   int
	fillP   fixed.Price
}

func (s *stubPort) Mode() Mode { return s.mode }
func (s *stubPort) SubmitOrder(req OrderRequest) (OrderReport, error) {
	s.fills++
	fee, _ := fixed.NotionalFromInt(100)
	tax, _ := fixed.NewNotional(0)
	return OrderReport{
		ClientOrderID: req.ClientOrderID,
		BrokerOrderID: "KIS-0001",
		State:         StateFilled,
		FilledQty:     req.Qty,
		AvgPrice:      s.fillP,
		Fee:           fee,
		Tax:           tax,
	}, nil
}
func (s *stubPort) CancelOrder(string) error                 { return nil }
func (s *stubPort) FetchAccountState() (AccountState, error) { return s.account, nil }

func TestModeLiveHardLockedAndPaperWALIdempotency(t *testing.T) {
	if err := (LiveSafetyFlags{}).Validate(); !errors.Is(err, ErrUnsafeLiveFlags) {
		t.Fatalf("expected unset mode to return ErrUnsafeLiveFlags, got %v", err)
	}
	if err := (LiveSafetyFlags{Mode: ModeLive}).Validate(); !errors.Is(err, ErrLiveDisabled) {
		t.Fatalf("expected bare ModeLive to return ErrLiveDisabled, got %v", err)
	}
	capKRW, _ := fixed.NotionalFromInt(5_000_000)
	lossKRW, _ := fixed.NotionalFromInt(500_000)
	fullLiveFlags := LiveSafetyFlags{
		Mode:                ModeLive,
		ConfirmLive:         true,
		MaxOrderKRW:         capKRW,
		MaxDailyLossKRW:     lossKRW,
		ProvenReceiptSHA256: "abc123",
		AllowUnverified:     true,
	}
	if err := fullLiveFlags.Validate(); !errors.Is(err, ErrLiveDisabled) {
		t.Fatalf("expected populated ModeLive flags to return ErrLiveDisabled, got %v", err)
	}
	if _, err := NewGuardedExecutor(&stubPort{mode: ModeLive}, fullLiveFlags, nil); !errors.Is(err, ErrLiveDisabled) {
		t.Fatalf("expected NewGuardedExecutor ModeLive to return ErrLiveDisabled, got %v", err)
	}
	if err := (LiveSafetyFlags{Mode: ModeBacktest}).Validate(); err != nil {
		t.Fatalf("expected ModeBacktest to pass Validate, got %v", err)
	}

	paperFlags := LiveSafetyFlags{
		Mode:        ModePaper,
		MaxOrderKRW: capKRW,
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	local := ledger.New(initCash, ledger.AccountingFIFO)
	expP, _ := fixed.PriceFromInt(50_000)
	actP, _ := fixed.PriceFromInt(50_100)
	qty, _ := fixed.QtyFromInt(10)
	port := &stubPort{
		mode:    ModePaper,
		account: AccountState{Cash: initCash, Positions: map[string]fixed.Qty{}},
		fillP:   actP,
	}
	walPath := filepath.Join(t.TempDir(), "orders.wal.jsonl")
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	exec, err := NewGuardedExecutor(port, paperFlags, wal)
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Reconcile(local, 0); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	req := OrderRequest{
		ClientOrderID: "tender:005930:1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFDay,
		Qty:           qty,
		ExpectedPrice: expP,
		Date:          timeline.MakeDate(2026, time.December, 20),
	}
	rep, err := exec.Dispatch(req)
	if err != nil || rep.State != StateFilled {
		t.Fatalf("dispatch failed: %v", err)
	}
	res := exec.Residuals()
	if len(res) != 1 || res[0].PriceDiffTicks != 100*fixed.Scale {
		t.Fatalf("expected +100 won residual, got %+v", res)
	}

	wal2, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	exec2, err := NewGuardedExecutor(port, paperFlags, wal2)
	if err != nil {
		t.Fatal(err)
	}
	_ = exec2.Reconcile(local, 0)
	if _, err := exec2.Dispatch(req); !errors.Is(err, ErrDuplicateOrder) {
		t.Fatalf("expected crash-restart WAL to block duplicate order, got %v", err)
	}
}

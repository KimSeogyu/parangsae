package execution

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp8aGuard(t *testing.T, port ExecutionPort) (*GuardedExecutor, *WAL, string) {
	t.Helper()
	walPath := filepath.Join(t.TempDir(), "orders.wal.jsonl")
	wal, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal)
	if err != nil {
		_ = wal.Close()
		t.Fatal(err)
	}
	return g, wal, walPath
}

func wp8aRequest(g *GuardedExecutor, cid, intent string) OrderRequest {
	px, _ := fixed.PriceFromInt(50_000)
	q, _ := fixed.QtyFromInt(10)
	return OrderRequest{
		ClientOrderID: cid,
		IntentID:      intent,
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFDay,
		Qty:           q,
		ExpectedPrice: px,
		Date:          timeline.MakeDate(2026, 12, 21),
	}
}

func wp8aLedger() *ledger.Ledger {
	cash, _ := fixed.CashFromInt(10_000_000)
	return ledger.New(cash, ledger.AccountingFIFO)
}

func wp8aWALKinds(w *WAL) []string {
	var out []string
	for _, r := range w.Records() {
		out = append(out, r.Kind+"/"+r.State.String())
	}
	return out
}

func TestWP8aDispatchWithCancelledContextNeverSubmits(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rep, err := g.Dispatch(ctx, wp8aLedger(), wp8aRequest(g, "wp8a-c1", "wp8a-i1"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if port.submitCalls != 0 || len(wal.Records()) != 0 || g.IsHalted() || rep.State == StateUnknown {
		t.Fatalf("cancelled ctx must stop before PRE_SUBMIT: submits=%d wal=%v halted=%v state=%s", port.submitCalls, wp8aWALKinds(wal), g.IsHalted(), rep.State)
	}
	rep, err = g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-c2", "wp8a-i1"))
	if err != nil || rep.State != StateAcked {
		t.Fatalf("the same intent must dispatch normally afterwards: %+v err=%v", rep, err)
	}
	if e, _ := g.Order("wp8a-c2"); e.Attempt != 0 {
		t.Fatalf("a dispatch stopped before PRE_SUBMIT must not consume an attempt, got attempt %d", e.Attempt)
	}
}

type wp8aValidatingPort struct {
	*scriptedPort
	validateErr error
}

func (p wp8aValidatingPort) ValidateOrder(OrderRequest) error {
	return p.validateErr
}

func TestWP8aPortValidationFailureStopsBeforePreSubmit(t *testing.T) {
	inner := &scriptedPort{mode: ModePaper}
	port := wp8aValidatingPort{scriptedPort: inner, validateErr: fmt.Errorf("%w: unsupported time-in-force", ErrInvalidOrder)}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-v1", "wp8a-vi"))
	if !errors.Is(err, ErrInvalidOrder) {
		t.Fatalf("expected ErrInvalidOrder from port validation, got %v", err)
	}
	if inner.submitCalls != 0 || len(wal.Records()) != 0 || g.IsHalted() || rep.State != 0 {
		t.Fatalf("port validation failure must stop before PRE_SUBMIT: submits=%d wal=%v halted=%v state=%s", inner.submitCalls, wp8aWALKinds(wal), g.IsHalted(), rep.State)
	}
}

func TestWP8aNotSentSubmitIsCanceledAndReplayKeepsItsAttemptUnconsumed(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	port.submitFn = func(context.Context, OrderRequest) (OrderReport, error) {
		return OrderReport{}, fmt.Errorf("%w: token: %w", ErrOrderNotSent, context.DeadlineExceeded)
	}
	g, wal, walPath := wp8aGuard(t, port)
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-n1", "wp8a-ni"))
	if !errors.Is(err, ErrOrderNotSent) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the not-sent error back, got %v", err)
	}
	if rep.State != StateCanceled || g.IsHalted() {
		t.Fatalf("not-sent submit must end Canceled without halt: state=%s halted=%v", rep.State, g.IsHalted())
	}
	recs := wal.Records()
	if len(recs) != 2 || recs[0].Kind != "PRE_SUBMIT" || recs[1].Kind != "CANCEL_CONFIRMED" || recs[1].State != StateCanceled || recs[1].Sent {
		t.Fatalf("unexpected WAL: %v", wp8aWALKinds(wal))
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}
	wal2, err := OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal2.Close() }()
	port.submitFn = nil
	g2, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, wal2)
	if err != nil {
		t.Fatalf("replay of a not-sent cancel must be legal: %v", err)
	}
	if g2.IsHalted() {
		t.Fatalf("replay of a not-sent cancel must not halt")
	}
	if e, ok := g2.Order("wp8a-n1"); !ok || e.State != StateCanceled || e.Sent {
		t.Fatalf("replay must restore the never-sent cancel exactly as it was in memory: %+v ok=%v", e, ok)
	}
	rep, err = g2.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g2, "wp8a-n2", "wp8a-ni"))
	if err != nil || rep.State != StateAcked {
		t.Fatalf("retry of the same intent after a not-sent cancel must dispatch: %+v err=%v", rep, err)
	}
	if e, _ := g2.Order("wp8a-n2"); e.Attempt != 0 {
		t.Fatalf("an order that never reached the broker must not consume an attempt across a restart, got attempt %d", e.Attempt)
	}
}

func TestWP8aSubmitErrorWithoutNotSentProofStaysUnknownAndHalts(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	port.submitFn = func(context.Context, OrderRequest) (OrderReport, error) {
		return OrderReport{}, fmt.Errorf("order-cash: %w", context.DeadlineExceeded)
	}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-u1", "wp8a-ui"))
	if err == nil || rep.State != StateUnknown || !g.IsHalted() {
		t.Fatalf("a submit failure that may have reached the broker must stay Unknown+HALT: state=%s halted=%v err=%v", rep.State, g.IsHalted(), err)
	}
}

func TestWP8aNotSentSubmitsDoNotConsumeTheIntentAttemptBudget(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	notSent := true
	port.submitFn = func(_ context.Context, req OrderRequest) (OrderReport, error) {
		if notSent {
			return OrderReport{}, fmt.Errorf("%w: token: gateway unavailable", ErrOrderNotSent)
		}
		return OrderReport{ClientOrderID: req.ClientOrderID, BrokerOrgNo: "01234", BrokerOrderID: "ORD-" + req.ClientOrderID, State: StateAcked}, nil
	}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	for i, cid := range []string{"wp8a-b0", "wp8a-b1", "wp8a-b2"} {
		rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, cid, "wp8a-bi"))
		if !errors.Is(err, ErrOrderNotSent) || rep.State != StateCanceled {
			t.Fatalf("dispatch %d: expected not-sent cancel, got state=%s err=%v", i, rep.State, err)
		}
		if e, _ := g.Order(cid); e.Attempt != 0 {
			t.Fatalf("dispatch %d: a never-sent order must keep attempt 0, got %d", i, e.Attempt)
		}
	}
	notSent = false
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-b3", "wp8a-bi"))
	if err != nil || rep.State != StateAcked {
		t.Fatalf("the intent must still dispatch after never-sent failures: %+v err=%v", rep, err)
	}
	if e, _ := g.Order("wp8a-b3"); e.Attempt != 0 || g.IsHalted() {
		t.Fatalf("expected the first broker-visible attempt to be 0 without halt, got attempt=%d halted=%v", e.Attempt, g.IsHalted())
	}
}

func TestWP8aBrokerSeenAttemptsStillExhaustTheBudgetAroundNotSentFailures(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	outcomes := []error{ErrOrderRejected, ErrOrderNotSent, ErrOrderRejected}
	port.submitFn = func(_ context.Context, req OrderRequest) (OrderReport, error) {
		next := outcomes[0]
		outcomes = outcomes[1:]
		if errors.Is(next, ErrOrderRejected) {
			return OrderReport{ClientOrderID: req.ClientOrderID, State: StateRejected, RejectReason: "APBK0919"}, fmt.Errorf("%w: APBK0919", ErrOrderRejected)
		}
		return OrderReport{}, fmt.Errorf("%w: pace: %w", ErrOrderNotSent, context.DeadlineExceeded)
	}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	wantAttempts := []int{0, 1, 1}
	for i, cid := range []string{"wp8a-r0", "wp8a-r1", "wp8a-r2"} {
		if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, cid, "wp8a-ri")); err == nil {
			t.Fatalf("dispatch %d: expected a scripted failure", i)
		}
		if e, _ := g.Order(cid); e.Attempt != wantAttempts[i] {
			t.Fatalf("dispatch %d: attempt=%d want %d", i, e.Attempt, wantAttempts[i])
		}
	}
	if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-r3", "wp8a-ri")); !errors.Is(err, ErrIntentConflict) {
		t.Fatalf("two broker-rejected attempts must exhaust the budget, got %v", err)
	}
	if port.submitCalls != 3 || g.IsHalted() {
		t.Fatalf("expected 3 submits and no halt, got submits=%d halted=%v", port.submitCalls, g.IsHalted())
	}
}

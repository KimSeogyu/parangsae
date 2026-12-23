package execution

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8aTransientStatusQueryFailureDoesNotHaltAckedOrder(t *testing.T) {
	for _, qErr := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run(qErr.Error(), func(t *testing.T) {
			port := &scriptedPort{mode: ModePaper}
			g, wal, _ := wp8aGuard(t, port)
			defer func() { _ = wal.Close() }()
			if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-s1", "wp8a-si")); err != nil {
				t.Fatal(err)
			}
			before := len(wal.Records())
			port.queryFn = func(context.Context, string, string, string, timeline.Date) (OrderReport, error) {
				return OrderReport{}, fmt.Errorf("kis daily_ccld: %w", qErr)
			}
			if _, err := g.SyncWorkingOrders(context.Background(), timeline.MakeDate(2026, 12, 21)); !errors.Is(err, qErr) {
				t.Fatalf("expected the query error back, got %v", err)
			}
			e, _ := g.Order("wp8a-s1")
			if g.IsHalted() || e.State != StateAcked || len(wal.Records()) != before {
				t.Fatalf("transient status failure must keep Acked without halt: state=%s halted=%v wal=%v", e.State, g.IsHalted(), wp8aWALKinds(wal))
			}
		})
	}
}

func TestWP8aStatusQueryClassification(t *testing.T) {
	cases := []struct {
		name     string
		qErr     error
		wantHalt bool
	}{
		{"status_unavailable", fmt.Errorf("%w: daily_ccld status=500", ErrStatusUnavailable), false},
		{"unclassified_error", errors.New("daily_ccld: unexpected payload"), true},
		{"payload_invalid", fmt.Errorf("%w: duplicate rows", ErrPayloadInvalid), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			port := &scriptedPort{mode: ModePaper}
			g, wal, _ := wp8aGuard(t, port)
			defer func() { _ = wal.Close() }()
			if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-q1", "wp8a-qi")); err != nil {
				t.Fatal(err)
			}
			port.queryFn = func(context.Context, string, string, string, timeline.Date) (OrderReport, error) {
				return OrderReport{}, tc.qErr
			}
			if _, err := g.SyncWorkingOrders(context.Background(), timeline.MakeDate(2026, 12, 21)); !errors.Is(err, tc.qErr) {
				t.Fatalf("expected query error back, got %v", err)
			}
			e, _ := g.Order("wp8a-q1")
			if g.IsHalted() != tc.wantHalt {
				t.Fatalf("halted=%v want %v (state=%s)", g.IsHalted(), tc.wantHalt, e.State)
			}
			if !tc.wantHalt && e.State != StateAcked {
				t.Fatalf("transient failure changed state to %s", e.State)
			}
			if tc.wantHalt && e.State != StateUnknown {
				t.Fatalf("non-transient failure must mark Unknown, got %s", e.State)
			}
		})
	}
}

func wp8aTwoAckedOrders(t *testing.T) (*scriptedPort, *GuardedExecutor, *WAL) {
	t.Helper()
	port := &scriptedPort{mode: ModePaper}
	g, wal, _ := wp8aGuard(t, port)
	for _, cid := range []string{"wp8a-a", "wp8a-b"} {
		if rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, cid, "intent-"+cid)); err != nil || rep.State != StateAcked {
			_ = wal.Close()
			t.Fatalf("dispatch %s: %+v err=%v", cid, rep, err)
		}
	}
	return port, g, wal
}

func wp8aFullFill(cid, ordID string) (OrderReport, error) {
	q, _ := fixed.QtyFromInt(10)
	px, _ := fixed.PriceFromInt(50_000)
	return OrderReport{ClientOrderID: cid, BrokerOrgNo: "01234", BrokerOrderID: ordID, State: StateFilled, FilledQty: q, AvgFillPrice: px}, nil
}

func TestWP8aTransientStatusFailureDoesNotBlockOtherOrderFills(t *testing.T) {
	port, g, wal := wp8aTwoAckedOrders(t)
	defer func() { _ = wal.Close() }()
	port.queryFn = func(_ context.Context, cid, _, ordID string, _ timeline.Date) (OrderReport, error) {
		if cid == "wp8a-a" {
			return OrderReport{}, fmt.Errorf("%w: daily_ccld status=500", ErrStatusUnavailable)
		}
		return wp8aFullFill(cid, ordID)
	}
	deltas, err := g.SyncWorkingOrders(context.Background(), timeline.MakeDate(2026, 12, 21))
	if !errors.Is(err, ErrStatusUnavailable) {
		t.Fatalf("expected the first transient error back after the loop, got %v", err)
	}
	if len(deltas) != 1 || deltas[0].ClientOrderID != "wp8a-b" || deltas[0].State != StateFilled {
		t.Fatalf("the fill of the second order must be reported in the same sync, got %+v", deltas)
	}
	a, _ := g.Order("wp8a-a")
	b, _ := g.Order("wp8a-b")
	if g.IsHalted() || a.State != StateAcked || b.State != StateFilled {
		t.Fatalf("halted=%v a=%s b=%s", g.IsHalted(), a.State, b.State)
	}
}

func TestWP8aStatusUnavailableEscalatesAfterConsecutiveMisses(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-m1", "wp8a-mi")); err != nil {
		t.Fatal(err)
	}
	healthy := false
	port.queryFn = func(_ context.Context, cid, orgNo, ordID string, _ timeline.Date) (OrderReport, error) {
		if healthy {
			return OrderReport{ClientOrderID: cid, BrokerOrgNo: orgNo, BrokerOrderID: ordID, State: StateAcked}, nil
		}
		return OrderReport{}, fmt.Errorf("%w: daily_ccld status=503", ErrStatusUnavailable)
	}
	date := timeline.MakeDate(2026, 12, 21)
	for i := 0; i < maxConsecutiveStatusMisses-1; i++ {
		if _, err := g.SyncWorkingOrders(context.Background(), date); !errors.Is(err, ErrStatusUnavailable) {
			t.Fatalf("miss %d: expected ErrStatusUnavailable, got %v", i+1, err)
		}
	}
	healthy = true
	if _, err := g.SyncWorkingOrders(context.Background(), date); err != nil {
		t.Fatalf("healthy sync failed: %v", err)
	}
	healthy = false
	for i := 0; i < maxConsecutiveStatusMisses-1; i++ {
		_, _ = g.SyncWorkingOrders(context.Background(), date)
	}
	if e, _ := g.Order("wp8a-m1"); g.IsHalted() || e.State != StateAcked {
		t.Fatalf("a successful query must reset the miss count: halted=%v state=%s", g.IsHalted(), e.State)
	}
	_, err := g.SyncWorkingOrders(context.Background(), date)
	e, _ := g.Order("wp8a-m1")
	if !errors.Is(err, ErrStatusUnavailable) || !g.IsHalted() || e.State != StateUnknown {
		t.Fatalf("%d consecutive misses must escalate to Unknown+HALT: err=%v halted=%v state=%s", maxConsecutiveStatusMisses, err, g.IsHalted(), e.State)
	}
	kinds := wp8aWALKinds(wal)
	if len(kinds) != 4 || kinds[2] != "TIMEOUT/Unknown" || kinds[3][:5] != "HALT/" {
		t.Fatalf("only the escalation may be journaled, as TIMEOUT/Unknown then HALT, got %v", kinds)
	}
}

func TestWP8aSyncWithDeadContextNeverCountsMisses(t *testing.T) {
	port, g, wal := wp8aTwoAckedOrders(t)
	defer func() { _ = wal.Close() }()
	before := len(wal.Records())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 2*maxConsecutiveStatusMisses; i++ {
		if _, err := g.SyncWorkingOrders(ctx, timeline.MakeDate(2026, 12, 21)); !errors.Is(err, context.Canceled) {
			t.Fatalf("sync %d: expected context.Canceled, got %v", i, err)
		}
	}
	a, _ := g.Order("wp8a-a")
	b, _ := g.Order("wp8a-b")
	if g.IsHalted() || a.State != StateAcked || b.State != StateAcked || port.queryCalls != 0 || len(wal.Records()) != before {
		t.Fatalf("a dead caller context must not query, count misses or halt: halted=%v a=%s b=%s queries=%d wal=%v", g.IsHalted(), a.State, b.State, port.queryCalls, wp8aWALKinds(wal))
	}
	if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-c", "wp8a-ci")); !errors.Is(err, ErrStatusUnconfirmed) {
		t.Fatalf("orders left unqueried must gate new entries, got %v", err)
	}
}

func TestWP8aUnconfirmedStatusGatesEntryDispatchUntilCleanSync(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-g1", "wp8a-gi")); err != nil {
		t.Fatal(err)
	}
	healthy := false
	port.queryFn = func(_ context.Context, cid, orgNo, ordID string, _ timeline.Date) (OrderReport, error) {
		if healthy {
			return OrderReport{ClientOrderID: cid, BrokerOrgNo: orgNo, BrokerOrderID: ordID, State: StateAcked}, nil
		}
		return OrderReport{}, fmt.Errorf("%w: daily_ccld status=500", ErrStatusUnavailable)
	}
	date := timeline.MakeDate(2026, 12, 21)
	if _, err := g.SyncWorkingOrders(context.Background(), date); !errors.Is(err, ErrStatusUnavailable) {
		t.Fatalf("expected a transient sync failure, got %v", err)
	}
	submits := port.submitCalls
	walBefore := len(wal.Records())
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-g2", "wp8a-gi2"))
	if !errors.Is(err, ErrStatusUnconfirmed) || rep.State != 0 {
		t.Fatalf("entry dispatch must be refused while a working order status is unconfirmed: state=%s err=%v", rep.State, err)
	}
	if port.submitCalls != submits || len(wal.Records()) != walBefore || g.IsHalted() {
		t.Fatalf("the gate must not submit, journal or halt: submits=%d wal=%v halted=%v", port.submitCalls-submits, wp8aWALKinds(wal), g.IsHalted())
	}
	q, _ := fixed.QtyFromInt(5)
	held := wp8aLedger()
	held.Positions["000660"] = &ledger.Position{Symbol: "000660", Qty: q}
	exit := wp8aRequest(g, "wp8a-g3", "wp8a-gx")
	exit.Symbol = "000660"
	exit.Side = ledger.SideSell
	exit.Qty = q
	exit.ReduceOnly = true
	if rep, err := g.Dispatch(context.Background(), held, exit); err != nil || rep.State != StateAcked {
		t.Fatalf("reduce-only exits must pass the gate: %+v err=%v", rep, err)
	}
	healthy = true
	if _, err := g.SyncWorkingOrders(context.Background(), date); err != nil {
		t.Fatalf("clean sync failed: %v", err)
	}
	if rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-g4", "wp8a-gi2")); err != nil || rep.State != StateAcked {
		t.Fatalf("a clean sync must reopen entry dispatch: %+v err=%v", rep, err)
	}
}

func TestWP8aCanceledOrderWithPendingMissDoesNotKeepTheGateClosed(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-k1", "wp8a-ki")); err != nil {
		t.Fatal(err)
	}
	port.queryFn = func(context.Context, string, string, string, timeline.Date) (OrderReport, error) {
		return OrderReport{}, fmt.Errorf("%w: daily_ccld status=500", ErrStatusUnavailable)
	}
	date := timeline.MakeDate(2026, 12, 21)
	_, _ = g.SyncWorkingOrders(context.Background(), date)
	port.cancelFn = func(_ context.Context, req CancelRequest) (OrderReport, error) {
		return OrderReport{ClientOrderID: req.ClientOrderID, BrokerOrgNo: req.BrokerOrgNo, BrokerOrderID: req.BrokerOrderID, State: StateCanceled}, nil
	}
	if rep, err := g.CancelOrder(context.Background(), "wp8a-k1"); err != nil || rep.State != StateCanceled {
		t.Fatalf("cancel failed: %+v err=%v", rep, err)
	}
	if _, err := g.SyncWorkingOrders(context.Background(), date); err != nil {
		t.Fatalf("sync with no working orders must succeed, got %v", err)
	}
	if rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "wp8a-k2", "wp8a-ki2")); err != nil || rep.State != StateAcked {
		t.Fatalf("an order that left the working set must not keep the gate closed: %+v err=%v", rep, err)
	}
}

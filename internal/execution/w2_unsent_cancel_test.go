package execution

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestW2UnsentCancelKeepsFillsAndIsSentAgain(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aRequest(g, "w2-c1", "w2-ci")); err != nil {
		t.Fatal(err)
	}
	filled, _ := fixed.QtyFromInt(4)
	px, _ := fixed.PriceFromInt(50_000)
	port.queryFn = func(_ context.Context, cid, _, ordID string, _ timeline.Date) (OrderReport, error) {
		return OrderReport{ClientOrderID: cid, BrokerOrgNo: "01234", BrokerOrderID: ordID, State: StatePartiallyFilled, FilledQty: filled, AvgFillPrice: px}, nil
	}
	if _, err := g.SyncWorkingOrders(context.Background(), timeline.MakeDate(2026, 12, 21)); err != nil {
		t.Fatal(err)
	}
	port.cancelFn = func(context.Context, CancelRequest) (OrderReport, error) {
		return OrderReport{}, fmt.Errorf("%w: token: gateway unavailable", ErrOrderNotSent)
	}
	rep, err := g.CancelOrder(context.Background(), "w2-c1")
	if !errors.Is(err, ErrOrderNotSent) {
		t.Fatalf("expected the not-sent error back, got %v", err)
	}
	if rep.State != StatePendingCancel || rep.FilledQty != filled || rep.AvgFillPrice != px || g.IsHalted() {
		t.Fatalf("an unsent cancel must keep the order working with its fills: %+v halted=%v", rep, g.IsHalted())
	}
	wantWAL := []string{"PRE_SUBMIT/PendingNew", "REPORT/Acked", "POST_FILL/PartiallyFilled", "CANCEL_REQ/PendingCancel"}
	if got := wp8aWALKinds(wal); !slices.Equal(got, wantWAL) {
		t.Fatalf("an unsent cancel must not journal a timeout or a halt: got %v want %v", got, wantWAL)
	}
	port.cancelFn = nil
	rep, err = g.CancelOrder(context.Background(), "w2-c1")
	if err != nil || rep.State != StateCanceled || rep.FilledQty != filled || port.cancelCalls != 2 {
		t.Fatalf("the cancel must be sent again: %+v calls=%d err=%v", rep, port.cancelCalls, err)
	}
}

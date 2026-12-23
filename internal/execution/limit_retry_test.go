package execution

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func limitBuyRequest(g *GuardedExecutor, cid string, limitWon, qty int64) OrderRequest {
	req := wp8aRequest(g, cid, "limit-intent")
	req.Symbol, req.Market = "069500", instrument.MarketKRXETF
	req.Type = OrderLimit
	req.LimitPrice, _ = fixed.PriceFromInt(limitWon)
	req.ExpectedPrice, _ = fixed.PriceFromInt(limitWon - 200)
	req.Qty, _ = fixed.QtyFromInt(qty)
	return req
}

func TestARejectedLimitBuyIsRetriedAtAnotherLimitButNeverForMoreShares(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	port.submitFn = func(_ context.Context, req OrderRequest) (OrderReport, error) {
		return OrderReport{ClientOrderID: req.ClientOrderID, State: StateRejected}, fmt.Errorf("%w: APBK0919", ErrOrderRejected)
	}
	g, wal, _ := wp8aGuard(t, port)
	defer func() { _ = wal.Close() }()
	if _, err := g.Dispatch(context.Background(), wp8aLedger(), limitBuyRequest(g, "limit-1", 20_300, 10)); !errors.Is(err, ErrOrderRejected) {
		t.Fatalf("setup: %v", err)
	}
	port.submitFn = nil
	if _, err := g.Dispatch(context.Background(), wp8aLedger(), limitBuyRequest(g, "limit-2", 20_500, 11)); !errors.Is(err, ErrIntentConflict) {
		t.Fatalf("a retry for more shares than were approved must conflict, got %v", err)
	}
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), limitBuyRequest(g, "limit-3", 20_500, 10))
	if err != nil || rep.State != StateAcked {
		t.Fatalf("a retry whose limit alone moved must be sent: %+v err=%v", rep, err)
	}
	if e, _ := g.Order("limit-3"); e.LimitPrice.Ticks() != 20_500*fixed.Scale || e.Attempt != 1 {
		t.Fatalf("retry entry %+v", e)
	}
}

func TestALimitBuyWithAnUnknownOutcomeIsRestoredAndRetriedAtAFreshLimitAfterARestart(t *testing.T) {
	port := &scriptedPort{mode: ModePaper}
	port.submitFn = func(context.Context, OrderRequest) (OrderReport, error) {
		return OrderReport{}, fmt.Errorf("order-cash: %w", context.DeadlineExceeded)
	}
	port.queryFn = func(context.Context, string, string, string, timeline.Date) (OrderReport, error) {
		return OrderReport{}, ErrOrderNotFound
	}
	day := timeline.MakeDate(2026, 12, 21)
	g, wal, walPath := wp8aGuard(t, port)
	g.SetClock(func() timeline.UtcMicros { return day.KSTMarketCloseMicros() })
	if rep, err := g.Dispatch(context.Background(), wp8aLedger(), limitBuyRequest(g, "limit-1", 20_300, 10)); err == nil || rep.State != StateUnknown {
		t.Fatalf("setup: %+v err=%v", rep, err)
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}
	g, _ = w2Restart(t, port, walPath)
	if e, _ := g.Order("limit-1"); e.State != StateUnknown || e.Type != OrderLimit || e.LimitPrice.Ticks() != 20_300*fixed.Scale || e.RefPrice != e.LimitPrice {
		t.Fatalf("the restart must restore the unanswered limit order, got %+v", e)
	}
	if rep, err := g.ResolveUnknown(context.Background(), "limit-1", day, true); err != nil || rep.State != StatePendingNew {
		t.Fatalf("resolve: %+v err=%v", rep, err)
	}
	local := wp8aLedger()
	port.account = AccountState{Cash: local.Cash}
	if err := g.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatal(err)
	}
	if err := g.OperatorReset(day); err != nil {
		t.Fatal(err)
	}
	port.submitFn = nil
	rep, err := g.Dispatch(context.Background(), local, limitBuyRequest(g, "limit-2", 20_100, 10))
	if err != nil || rep.State != StateAcked {
		t.Fatalf("the intent must be sent again at the fresh limit: %+v err=%v", rep, err)
	}
}

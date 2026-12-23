package examples_test

import (
	"context"
	"testing"

	"github.com/KimSeogyu/parangsae/broker"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type acceptingPort struct {
	mode broker.Mode
	cash fixed.Cash
	sent []string
}

func (p *acceptingPort) Mode() broker.Mode { return p.mode }

func (p *acceptingPort) SubmitOrder(_ context.Context, req broker.OrderRequest) (broker.OrderReport, error) {
	p.sent = append(p.sent, req.ClientOrderID)
	return broker.OrderReport{ClientOrderID: req.ClientOrderID, BrokerOrderID: "B-" + req.ClientOrderID, State: broker.StateAcked}, nil
}

func (*acceptingPort) CancelOrder(context.Context, broker.CancelRequest) (broker.OrderReport, error) {
	return broker.OrderReport{}, nil
}

func (*acceptingPort) QueryOrder(context.Context, broker.QueryOrderRequest) (broker.OrderReport, error) {
	return broker.OrderReport{}, nil
}

func (p *acceptingPort) FetchAccountState(context.Context) (broker.AccountState, error) {
	return broker.AccountState{Cash: p.cash}, nil
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func executorWithoutLog(t *testing.T, port *acceptingPort) *broker.GuardedExecutor {
	t.Helper()
	limit := must[fixed.Notional](t)(fixed.NewNotional(100_000 * fixed.Scale))
	return must[*broker.GuardedExecutor](t)(broker.NewGuardedExecutor(port, broker.LiveSafetyFlags{
		Mode:            port.mode,
		ConfirmLive:     true,
		MaxOrderKRW:     limit,
		MaxDailyLossKRW: limit,
		StrategyName:    "documented_limits",
		AllowUnverified: true,
	}, nil))
}

func buyOneShare(t *testing.T, guard *broker.GuardedExecutor, id string) error {
	t.Helper()
	_, err := guard.Dispatch(context.Background(), nil, broker.OrderRequest{
		ClientOrderID: id,
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "069500",
		Market:        instrument.MarketKRXETF,
		Side:          strategy.SideBuy,
		Type:          broker.OrderLimit,
		TIF:           broker.TIFDay,
		Qty:           must[fixed.Qty](t)(fixed.NewQty(fixed.Scale)),
		LimitPrice:    must[fixed.Price](t)(fixed.NewPrice(30_000 * fixed.Scale)),
	})
	return err
}

func TestExecutorWithoutLogSendsAndOnlyLiveWaitsForReconciliation(t *testing.T) {
	cash := fixed.NewCash(1_000_000 * fixed.Scale)
	paper := &acceptingPort{mode: broker.ModePaper, cash: cash}
	if err := buyOneShare(t, executorWithoutLog(t, paper), "paper"); err != nil || len(paper.sent) != 1 {
		t.Errorf("paper order without a log or reconciliation: err=%v sent=%v, want it sent", err, paper.sent)
	}

	live := &acceptingPort{mode: broker.ModeLive, cash: cash}
	guard := executorWithoutLog(t, live)
	if err := buyOneShare(t, guard, "before"); err == nil || len(live.sent) != 0 {
		t.Fatalf("live order before reconciliation: err=%v sent=%v, want a refusal", err, live.sent)
	}
	if err := guard.Reconcile(context.Background(), ledger.New(cash, ledger.AccountingFIFO), 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		if err := buyOneShare(t, guard, id); err != nil {
			t.Errorf("live order %s after one reconciliation, without a log: %v", id, err)
		}
	}
	if len(live.sent) != 2 {
		t.Errorf("sent %v, want both live orders", live.sent)
	}
}

func TestDailyLossLimitTriggersOnlyOnReportedLosses(t *testing.T) {
	port := &acceptingPort{mode: broker.ModePaper}
	guard := executorWithoutLog(t, port)
	if err := buyOneShare(t, guard, "unreported"); err != nil {
		t.Fatal(err)
	}
	if guard.IsHalted() {
		t.Fatal("halted before any loss was reported")
	}
	if err := guard.AddDailyLoss(timeline.MakeDate(2024, 1, 2), fixed.NewCash(100_000*fixed.Scale)); err != nil {
		t.Fatal(err)
	}
	if err := buyOneShare(t, guard, "after"); err == nil || len(port.sent) != 1 {
		t.Errorf("order after the reported loss reached the limit: err=%v sent=%v, want a refusal", err, port.sent)
	}
}

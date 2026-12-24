package examples_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/broker"
	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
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
	lose bool
}

func (p *acceptingPort) Mode() broker.Mode { return p.mode }

func (p *acceptingPort) SubmitOrder(_ context.Context, req broker.OrderRequest) (broker.OrderReport, error) {
	p.sent = append(p.sent, req.ClientOrderID)
	if p.lose {
		return broker.OrderReport{}, errors.New("connection reset")
	}
	return broker.OrderReport{ClientOrderID: req.ClientOrderID, BrokerOrderID: "B-" + req.ClientOrderID, State: broker.StateAcked}, nil
}

func (*acceptingPort) CancelOrder(context.Context, broker.CancelRequest) (broker.OrderReport, error) {
	return broker.OrderReport{}, nil
}

func (*acceptingPort) QueryOrder(context.Context, broker.QueryOrderRequest) (broker.OrderReport, error) {
	return broker.OrderReport{State: broker.StateCanceled}, nil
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

func TestLostAnswerHaltsUntilResolvedReconciledAndReset(t *testing.T) {
	cash := fixed.NewCash(1_000_000 * fixed.Scale)
	port := &acceptingPort{mode: broker.ModePaper, cash: cash, lose: true}
	guard := executorWithoutLog(t, port)
	day := timeline.MakeDate(2024, 1, 2)
	if err := buyOneShare(t, guard, "lost"); err == nil || !guard.IsHalted() {
		t.Fatalf("lost answer: err=%v halted=%v, want an error and a halt", err, guard.IsHalted())
	}
	port.lose = false
	if err := buyOneShare(t, guard, "during"); err == nil || len(port.sent) != 1 {
		t.Fatalf("order during the halt: err=%v sent=%v, want a refusal", err, port.sent)
	}
	if _, err := guard.ResolveUnknown(context.Background(), "lost", day, false); err != nil {
		t.Fatal(err)
	}
	if err := guard.OperatorReset(day); err == nil || !guard.IsHalted() {
		t.Fatalf("reset before reconciliation: err=%v halted=%v, want a refusal", err, guard.IsHalted())
	}
	if err := guard.Reconcile(context.Background(), ledger.New(cash, ledger.AccountingFIFO), 0); err != nil {
		t.Fatal(err)
	}
	if err := guard.OperatorReset(day); err != nil {
		t.Fatal(err)
	}
	if err := buyOneShare(t, guard, "after"); err != nil || len(port.sent) != 2 {
		t.Errorf("order after the reset: err=%v sent=%v, want it sent", err, port.sent)
	}
}

type buyOnFirstBar struct{ ordered bool }

func (*buyOnFirstBar) Name() string { return "buy_on_first_bar" }

func (s *buyOnFirstBar) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	if s.ordered {
		return nil, nil
	}
	s.ordered = true
	return strategy.RebalanceWeights(ctx, map[string]float64{"SPY": 0.5})
}

func TestIntradayOrderFillsOnTheNextBarAlsoWithinTheSameDay(t *testing.T) {
	for name, tc := range map[string]struct {
		times    []string
		wantDate timeline.Date
		wantOpen int64
	}{
		"at the open": {
			times:    []string{"2024-01-02T09:30:00-05:00", "2024-01-02T10:30:00-05:00", "2024-01-03T09:30:00-05:00"},
			wantDate: timeline.MakeDate(2024, 1, 2),
			wantOpen: 200,
		},
		"pre-market bar": {
			times:    []string{"2024-01-02T08:30:00-05:00", "2024-01-02T09:30:00-05:00", "2024-01-03T09:30:00-05:00"},
			wantDate: timeline.MakeDate(2024, 1, 2),
			wantOpen: 200,
		},
		"US time without a zone": {
			times:    []string{"2024-01-02 09:30:00", "2024-01-02 10:30:00", "2024-01-03 09:30:00"},
			wantDate: timeline.MakeDate(2024, 1, 2),
			wantOpen: 200,
		},
	} {
		t.Run(name, func(t *testing.T) {
			csv := "date,open,high,low,close,volume\n" +
				tc.times[0] + ",100,100,100,100,1000000\n" +
				tc.times[1] + ",200,200,200,200,1000000\n" +
				tc.times[2] + ",300,300,300,300,1000000\n"
			stream, err := data.LoadOHLCVCSV(strings.NewReader(csv), "SPY", instrument.MarketUS)
			if err != nil {
				t.Fatal(err)
			}
			res, err := engine.Run(stream, &buyOnFirstBar{}, engine.DefaultConfig(instrument.MarketUS))
			if err != nil {
				t.Fatal(err)
			}
			fills := res.Fills()
			if len(fills) != 1 {
				t.Fatalf("got %d fills, want 1; rejected: %+v", len(fills), res.RejectedOrders())
			}
			if fills[0].Date != tc.wantDate || fills[0].Price.Ticks()/fixed.Scale != tc.wantOpen {
				t.Errorf("filled on %s at %d ticks, want %s at an open of %d", fills[0].Date.ISO(), fills[0].Price.Ticks(), tc.wantDate.ISO(), tc.wantOpen)
			}
		})
	}
}

type orderOnFirstFact struct {
	order strategy.Order
	sent  bool
}

func (*orderOnFirstFact) Name() string { return "order_on_first_fact" }

func (s *orderOnFirstFact) OnBar(*strategy.Context) ([]strategy.Order, error) {
	if s.sent {
		return nil, nil
	}
	s.sent = true
	return []strategy.Order{s.order}, nil
}

func factsOf(t *testing.T, stream *timeline.Stream) []timeline.Fact {
	t.Helper()
	last, ok := stream.LastAvailable()
	if !ok {
		t.Fatal("the stream has no facts")
	}
	var facts []timeline.Fact
	for _, sealed := range stream.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
		facts = append(facts, sealed.Value())
	}
	return facts
}

func TestTimeInForceOnIntradayBarsAndQuotes(t *testing.T) {
	bars := must[*timeline.Stream](t)(data.LoadOHLCVCSV(strings.NewReader("date,open,high,low,close,volume\n"+
		"2024-01-02 09:30:00,100,100,100,100,1000\n"+
		"2024-01-02 10:30:00,200,210,190,205,1000\n"+
		"2024-01-02 11:30:00,55,60,50,55,1000\n"), "SPY", instrument.MarketUS))
	quotes := must[*timeline.Stream](t)(data.LoadQuotesL1CSV(strings.NewReader("timestamp,bid_price,bid_qty,ask_price,ask_qty\n"+
		"2024-01-02 09:30:00,99,1,100,1\n"+
		"2024-01-02 09:31:00,99,1,100,1\n"+
		"2024-01-02 10:45:00,99,1,100,1\n"), "SPY", instrument.MarketUS))
	oneQuoteThenBars := must[*timeline.Stream](t)(timeline.NewStream(slices.Concat(factsOf(t, quotes)[:1], factsOf(t, bars))))
	quotesBetweenBars := must[*timeline.Stream](t)(timeline.NewStream(slices.Concat(factsOf(t, quotes), factsOf(t, bars))))
	market := must[strategy.Order](t)(strategy.MarketBuy("SPY", 1))
	limitAt60 := must[strategy.Order](t)(strategy.LimitBuy("SPY", 1, 60))
	for name, tc := range map[string]struct {
		stream     *timeline.Stream
		order      strategy.Order
		tif        strategy.TimeInForce
		wantPrice  int64
		wantReason string
	}{
		"day limit order ends after one bar":                     {stream: bars, order: limitAt60, tif: strategy.TIFDay, wantReason: "limit_not_reached"},
		"GTC limit order waits for a later bar":                  {stream: bars, order: limitAt60, tif: strategy.TIFGTC, wantPrice: 55},
		"MOO order takes the next bar's open":                    {stream: bars, order: market, tif: strategy.TIFMOO, wantPrice: 200},
		"MOC order takes the next bar's close":                   {stream: bars, order: market, tif: strategy.TIFMOC, wantPrice: 205},
		"MOO order is rejected on quotes":                        {stream: quotes, order: market, tif: strategy.TIFMOO, wantReason: "unsupported_book_tif"},
		"MOC order is rejected on quotes":                        {stream: quotes, order: market, tif: strategy.TIFMOC, wantReason: "unsupported_book_tif"},
		"MOO order after a quote takes the next bar's open":      {stream: oneQuoteThenBars, order: market, tif: strategy.TIFMOO, wantPrice: 200},
		"MOC order after a quote takes the next bar's close":     {stream: oneQuoteThenBars, order: market, tif: strategy.TIFMOC, wantPrice: 205},
		"MOO order is rejected on a quote before the next bar":   {stream: quotesBetweenBars, order: market, tif: strategy.TIFMOO, wantReason: "unsupported_book_tif"},
		"day limit order ends after one bar between quotes":      {stream: quotesBetweenBars, order: limitAt60, tif: strategy.TIFDay, wantReason: "limit_not_reached"},
		"day limit order stays open while there are only quotes": {stream: quotes, order: limitAt60, tif: strategy.TIFDay},
		"day market order fills on a later quote":                {stream: quotes, order: market, tif: strategy.TIFDay, wantPrice: 100},
	} {
		t.Run(name, func(t *testing.T) {
			order := tc.order
			order.TIF = tc.tif
			res, err := engine.Run(tc.stream, &orderOnFirstFact{order: order}, engine.DefaultConfig(instrument.MarketUS))
			if err != nil {
				t.Fatal(err)
			}
			var price int64
			for _, fill := range res.Fills() {
				price = fill.Price.Ticks() / fixed.Scale
			}
			var reason string
			for _, rejected := range res.RejectedOrders() {
				reason = rejected.Reason
			}
			if price != tc.wantPrice || reason != tc.wantReason {
				t.Errorf("filled at %d, rejected for %q; want %d and %q", price, reason, tc.wantPrice, tc.wantReason)
			}
		})
	}
}

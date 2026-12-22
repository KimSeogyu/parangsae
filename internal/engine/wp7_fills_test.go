package engine

import (
	"testing"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func wp7P(t *testing.T, won int64) fixed.Price {
	t.Helper()
	p, err := fixed.PriceFromInt(won)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func wp7Q(t *testing.T, n int64) fixed.Qty {
	t.Helper()
	q, err := fixed.QtyFromInt(n)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func wp7Bar(t *testing.T, d timeline.Date, sym string, mkt instrument.Market, o, h, l, c, prev, vol int64) timeline.Fact {
	t.Helper()
	av := d.KSTMarketCloseMicros()
	return timeline.Fact{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(av), Available: timeline.NewAvailableTs(av), Received: timeline.NewReceivedTs(av)},
		Symbol: sym,
		Kind:   timeline.FactBar,
		Payload: pit.MarketBar{
			Date: d, Symbol: sym, Market: mkt,
			RawOpen: wp7P(t, o), RawHigh: wp7P(t, h), RawLow: wp7P(t, l), RawClose: wp7P(t, c), PrevClose: wp7P(t, prev),
			Volume: wp7Q(t, vol), VerifiedRaw: true,
		},
	}
}

func wp7Reasons(res *RunResult) map[string]string {
	out := make(map[string]string, len(res.RejectedOrders))
	for _, r := range res.RejectedOrders {
		out[r.ClientOrderID] = r.Reason
	}
	return out
}

func TestWP7ShortCollateralUsesEachSessionsOpenMarks(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.April, 1)
	d1 := timeline.MakeDate(2026, time.April, 2)
	d2 := timeline.MakeDate(2026, time.April, 3)
	d3 := timeline.MakeDate(2026, time.April, 6)
	kospi := instrument.MarketKRXKOSPI
	stream := mustStream(t, []timeline.Fact{
		wp7Bar(t, d0, "000660", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 1_000_000),
		wp7Bar(t, d0, "005930", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 1_000_000),
		wp7Bar(t, d1, "000660", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 1_000_000),
		wp7Bar(t, d1, "005930", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 1_000_000),
		wp7Bar(t, d2, "000660", kospi, 7_000, 10_000, 7_000, 10_000, 10_000, 1_000_000),
		wp7Bar(t, d2, "005930", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 1_000_000),
		wp7Bar(t, d3, "000660", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 1_000_000),
		wp7Bar(t, d3, "005930", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 1_000_000),
	})
	initCash, _ := fixed.CashFromInt(1_002_000)
	cfg := RunConfig{
		Mode:               execution.ModeBacktest,
		InitialCash:        initCash,
		Costs:              instrument.CostSchedule{Explicit: true, Market: kospi, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1)},
		FillDelayBars:      1,
		AllowShort:         true,
		ShortCollateralBps: fixed.NewBps(10_500),
	}
	shortReq := func(id string) execution.OrderRequest {
		return execution.OrderRequest{ClientOrderID: id, Symbol: "005930", Market: kospi, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: wp7Q(t, 80), LocateID: "LOC-" + id}
	}
	strat := &funcStrat{
		name: "wp7_open_mark_collateral",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			switch ctx.Date() {
			case d0:
				return []execution.OrderRequest{{ClientOrderID: "long", Symbol: "000660", Market: kospi, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: wp7Q(t, 100)}}, nil
			case d1:
				return []execution.OrderRequest{shortReq("short-gap-down")}, nil
			case d2:
				return []execution.OrderRequest{shortReq("short-recovered")}, nil
			}
			return nil, nil
		},
	}
	res, err := Run(stream, strat, cfg)
	if err != nil || res.ConservationErr != nil {
		t.Fatalf("run err=%v cons=%v", err, res.ConservationErr)
	}
	reasons := wp7Reasons(res)
	if got := reasons["short-gap-down"]; got != ledger.ErrInsufficientMargin.Error() {
		t.Fatalf("short opened at the open while the long gapped down 30%% must fail collateral on open marks, got %q (fills=%+v)", got, res.Fills)
	}
	if _, rejected := reasons["short-recovered"]; rejected {
		t.Fatalf("short opened after the long recovered must pass collateral, got rejections %+v", res.RejectedOrders)
	}
	var shortFills int
	for _, f := range res.Fills {
		if f.Symbol == "005930" && f.Side == ledger.SideSell {
			shortFills++
			if f.Date != d3 || f.Qty != wp7Q(t, 80) {
				t.Fatalf("unexpected short fill %+v", f)
			}
		}
	}
	if shortFills != 1 {
		t.Fatalf("expected exactly one short fill on %s, got %d (fills=%+v)", d3.ISO(), shortFills, res.Fills)
	}
}

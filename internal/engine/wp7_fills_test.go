package engine

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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

func TestWP7ZeroParticipationCapNeverFillsBeyondBarVolume(t *testing.T) {
	d0 := timeline.MakeDate(2024, time.September, 25)
	d1 := timeline.MakeDate(2024, time.September, 26)
	d2 := timeline.MakeDate(2024, time.September, 27)
	kosdaq := instrument.MarketKRXKOSDAQ
	stream := mustStream(t, []timeline.Fact{
		wp7Bar(t, d0, "950110", kosdaq, 4_000, 4_000, 4_000, 4_000, 4_000, 10_000),
		wp7Bar(t, d1, "950110", kosdaq, 4_000, 4_100, 3_950, 4_050, 4_000, 400),
		wp7Bar(t, d2, "950110", kosdaq, 4_050, 4_100, 4_000, 4_050, 4_050, 400),
	})
	initCash, _ := fixed.CashFromInt(100_000_000)
	cfg := RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         instrument.DefaultKRXSchedule(kosdaq),
		FillDelayBars: 1,
	}
	run := func(t *testing.T, reqs ...execution.OrderRequest) *RunResult {
		t.Helper()
		res, err := Run(stream, &funcStrat{
			name: "wp7_volume_cap",
			fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if ctx.Date() == d0 {
					return reqs, nil
				}
				return nil, nil
			},
		}, cfg)
		if err != nil || res.ConservationErr != nil {
			t.Fatalf("run err=%v cons=%v", err, res.ConservationErr)
		}
		return res
	}
	filledOn := func(res *RunResult, d timeline.Date) int64 {
		var total int64
		for _, f := range res.Fills {
			if f.Date == d {
				total += f.Qty.Ticks()
			}
		}
		return total
	}

	t.Run("market_order_larger_than_bar_volume", func(t *testing.T) {
		res := run(t, execution.OrderRequest{ClientOrderID: "buy-612", Symbol: "950110", Market: kosdaq, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: wp7Q(t, 612)})
		if got := filledOn(res, d1); got != 400*fixed.Scale {
			t.Fatalf("cap=0 must still cap at 100%% of bar volume 400, filled %s shares (fills=%+v)", fixed.FormatDecimal(got), res.Fills)
		}
		if got := wp7Reasons(res)["buy-612"]; got != "partial_fill_participation_cap" {
			t.Fatalf("unfilled remainder must be reported like the participation-cap path, got %q", got)
		}
	})

	t.Run("orders_on_same_bar_share_volume", func(t *testing.T) {
		res := run(t,
			execution.OrderRequest{ClientOrderID: "first-300", Symbol: "950110", Market: kosdaq, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: wp7Q(t, 300)},
			execution.OrderRequest{ClientOrderID: "second-300", Symbol: "950110", Market: kosdaq, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: wp7Q(t, 300)},
		)
		if got := filledOn(res, d1); got != 400*fixed.Scale {
			t.Fatalf("cumulative fills on one bar must not exceed its volume 400, filled %s shares (fills=%+v)", fixed.FormatDecimal(got), res.Fills)
		}
		reasons := wp7Reasons(res)
		if _, rejected := reasons["first-300"]; rejected {
			t.Fatalf("first order fits in bar volume and must fill fully, got %+v", res.RejectedOrders)
		}
		if got := reasons["second-300"]; got != "partial_fill_participation_cap" {
			t.Fatalf("second order must partially fill the remaining 100 shares, got %q", got)
		}
	})

	t.Run("gtc_remainder_carries_to_next_bar", func(t *testing.T) {
		res := run(t, execution.OrderRequest{ClientOrderID: "gtc-612", Symbol: "950110", Market: kosdaq, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFGTC, Qty: wp7Q(t, 612), LimitPrice: wp7P(t, 4_100)})
		if got := filledOn(res, d1); got != 400*fixed.Scale {
			t.Fatalf("GTC must fill at most bar volume 400 on %s, filled %s", d1.ISO(), fixed.FormatDecimal(got))
		}
		if got := filledOn(res, d2); got != 212*fixed.Scale {
			t.Fatalf("GTC remainder 212 must fill on %s, filled %s", d2.ISO(), fixed.FormatDecimal(got))
		}
		if len(res.RejectedOrders) != 0 {
			t.Fatalf("GTC remainder must stay queued, not be rejected: %+v", res.RejectedOrders)
		}
	})
}

func TestWP7ZeroParticipationCapLimitsAutoCoverToBarVolume(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.April, 1)
	d1 := timeline.MakeDate(2026, time.April, 2)
	d2 := timeline.MakeDate(2026, time.April, 3)
	d3 := timeline.MakeDate(2026, time.April, 15)
	kospi := instrument.MarketKRXKOSPI
	stream := mustStream(t, []timeline.Fact{
		wp7Bar(t, d0, "005930", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000),
		wp7Bar(t, d1, "005930", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000),
		wp7Bar(t, d2, "005930", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 10_000),
		wp7Bar(t, d3, "005930", kospi, 10_000, 10_000, 10_000, 10_000, 10_000, 40),
	})
	initCash, _ := fixed.CashFromInt(5_000_000)
	res, err := Run(stream, &funcStrat{
		name: "wp7_auto_cover_volume",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{{ClientOrderID: "short-100", Symbol: "005930", Market: kospi, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: wp7Q(t, 100), LocateID: "LOC-1"}}, nil
			}
			return nil, nil
		},
	}, RunConfig{
		Mode:               execution.ModeBacktest,
		InitialCash:        initCash,
		Costs:              instrument.DefaultKRXSchedule(kospi),
		FillDelayBars:      1,
		AllowShort:         true,
		ShortCollateralBps: fixed.NewBps(10_500),
		ShortMaturityDays:  5,
	})
	if err != nil || res.ConservationErr != nil {
		t.Fatalf("run err=%v cons=%v", err, res.ConservationErr)
	}
	var covered int64
	for _, f := range res.Fills {
		if f.Date == d3 && f.Side == ledger.SideBuy {
			covered += f.Qty.Ticks()
		}
	}
	if covered != 40*fixed.Scale {
		t.Fatalf("auto-cover with cap=0 must stop at bar volume 40, covered %s (fills=%+v)", fixed.FormatDecimal(covered), res.Fills)
	}
}

func TestWP7MOCAtLimitLockedCloseIsRejected(t *testing.T) {
	d0 := timeline.MakeDate(2024, time.June, 12)
	d1 := timeline.MakeDate(2024, time.June, 13)
	d2 := timeline.MakeDate(2024, time.June, 14)
	kosdaq := instrument.MarketKRXKOSDAQ
	kospi := instrument.MarketKRXKOSPI
	initCash, _ := fixed.CashFromInt(100_000_000)
	run := func(t *testing.T, facts []timeline.Fact, mkt instrument.Market, orders map[timeline.Date][]execution.OrderRequest) *RunResult {
		t.Helper()
		res, err := Run(mustStream(t, facts), &funcStrat{
			name: "wp7_moc_limit_lock",
			fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				return orders[ctx.Date()], nil
			},
		}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(mkt), FillDelayBars: 1})
		if err != nil || res.ConservationErr != nil {
			t.Fatalf("run err=%v cons=%v", err, res.ConservationErr)
		}
		return res
	}
	mocBuy := func(id string, qty int64) execution.OrderRequest {
		return execution.OrderRequest{ClientOrderID: id, Symbol: "260970", Market: kosdaq, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFMOC, Qty: wp7Q(t, qty)}
	}

	t.Run("buy_moc_at_limit_up_close", func(t *testing.T) {
		res := run(t, []timeline.Fact{
			wp7Bar(t, d0, "260970", kosdaq, 36_000, 36_300, 35_800, 36_050, 36_000, 100_000),
			wp7Bar(t, d1, "260970", kosdaq, 37_900, 46_850, 37_450, 46_850, 36_050, 1_000_000),
		}, kosdaq, map[timeline.Date][]execution.OrderRequest{d0: {
			mocBuy("moc-buy-41", 41),
			{ClientOrderID: "open-buy-10", Symbol: "260970", Market: kosdaq, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: wp7Q(t, 10)},
		}})
		if got := wp7Reasons(res)["moc-buy-41"]; got != "limit_up_lock" {
			t.Fatalf("buy MOC at a close locked at limit-up 46,850 must be rejected as limit_up_lock, got %q (fills=%+v)", got, res.Fills)
		}
		limitUp := wp7P(t, 46_850)
		for _, f := range res.Fills {
			if f.Price.Ticks() > limitUp.Ticks() {
				t.Fatalf("fill above the legal limit-up price 46,850: %+v", f)
			}
		}
		if len(res.Fills) != 1 || res.Fills[0].Qty != wp7Q(t, 10) || res.Fills[0].Date != d1 {
			t.Fatalf("the opening market buy is not a closing-auction order and must still fill once, got %+v", res.Fills)
		}
	})

	t.Run("buy_moc_one_tick_below_limit_up_fills", func(t *testing.T) {
		res := run(t, []timeline.Fact{
			wp7Bar(t, d0, "260970", kosdaq, 36_000, 36_300, 35_800, 36_050, 36_000, 100_000),
			wp7Bar(t, d1, "260970", kosdaq, 37_900, 46_850, 37_450, 46_800, 36_050, 1_000_000),
		}, kosdaq, map[timeline.Date][]execution.OrderRequest{d0: {mocBuy("moc-buy-41", 41)}})
		if len(res.RejectedOrders) != 0 || len(res.Fills) != 1 || res.Fills[0].Qty != wp7Q(t, 41) {
			t.Fatalf("buy MOC closing one tick below limit-up must fill, fills=%+v rejected=%+v", res.Fills, res.RejectedOrders)
		}
	})

	t.Run("sell_moc_at_limit_down_close", func(t *testing.T) {
		res := run(t, []timeline.Fact{
			wp7Bar(t, d0, "010130", kospi, 1_540_000, 1_540_000, 1_540_000, 1_540_000, 1_540_000, 100_000),
			wp7Bar(t, d1, "010130", kospi, 1_540_000, 1_550_000, 1_530_000, 1_543_000, 1_540_000, 100_000),
			wp7Bar(t, d2, "010130", kospi, 1_486_000, 1_519_000, 1_081_000, 1_081_000, 1_543_000, 100_000),
		}, kospi, map[timeline.Date][]execution.OrderRequest{
			d0: {{ClientOrderID: "buy-10", Symbol: "010130", Market: kospi, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: wp7Q(t, 10)}},
			d1: {{ClientOrderID: "moc-sell-10", Symbol: "010130", Market: kospi, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFMOC, Qty: wp7Q(t, 10), ReduceOnly: true}},
		})
		if got := wp7Reasons(res)["moc-sell-10"]; got != "limit_down_lock" {
			t.Fatalf("sell MOC at a close locked at limit-down 1,081,000 must be rejected as limit_down_lock, got %q (fills=%+v)", got, res.Fills)
		}
		if pos := res.FinalLedger.Positions["010130"]; pos == nil || pos.Qty != wp7Q(t, 10) {
			t.Fatalf("rejected MOC sell must leave the 10-share position open, got %+v", pos)
		}
	})
}

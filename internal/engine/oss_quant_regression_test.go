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

func ossP(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
func ossQ(v int64) fixed.Qty   { x, _ := fixed.QtyFromInt(v); return x }
func ossBarFact(bar pit.MarketBar) timeline.Fact {
	ts := BarOpenMicros(bar)
	if bar.BarStartUs == 0 {
		if bar.Market == instrument.MarketUS {
			ts = bar.Date.USMarketOpenMicros() + 390*60*1_000_000
		} else {
			ts = bar.Date.KSTMarketCloseMicros()
		}
	}
	return timeline.Fact{
		Kind:   timeline.FactBar,
		Symbol: bar.Symbol,
		TS: timeline.Timestamps{
			Event:     timeline.NewEventTs(ts),
			Available: timeline.NewAvailableTs(ts),
			Received:  timeline.NewReceivedTs(ts),
		},
		Payload: bar,
	}
}

func TestOSSNautilus4106ReduceOnlyNeverOpensPhantomShort(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.June, 1)
	d1 := timeline.MakeDate(2026, time.June, 2)
	d2 := timeline.MakeDate(2026, time.June, 3)
	d3 := timeline.MakeDate(2026, time.June, 4)
	d4 := timeline.MakeDate(2026, time.June, 5)
	mk := func(d timeline.Date, px int64) timeline.Fact {
		return ossBarFact(pit.MarketBar{
			Date: d, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
			RawOpen: ossP(px), RawHigh: ossP(px + 100), RawLow: ossP(px - 100), RawClose: ossP(px), PrevClose: ossP(px),
			Volume: ossQ(10_000), VerifiedRaw: true,
		})
	}
	stream, err := timeline.NewStream([]timeline.Fact{mk(d0, 50_000), mk(d1, 50_000), mk(d2, 50_000), mk(d3, 50_000), mk(d4, 50_000)})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	res, err := Run(stream, &scriptedStrat{
		name: "nautilus_4106",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			switch ctx.Date() {
			case d0:
				return []execution.OrderRequest{
					{ClientOrderID: "ro-flat", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: ossQ(10), ReduceOnly: true},
					{ClientOrderID: "open-long", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: ossQ(70)},
				}, nil
			case d1:
				return []execution.OrderRequest{
					{ClientOrderID: "ro-ok", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: ossQ(21), ReduceOnly: true},
				}, nil
			case d2:
				return []execution.OrderRequest{
					{ClientOrderID: "ro-excess", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: ossQ(60), ReduceOnly: true},
				}, nil
			case d3:
				return []execution.OrderRequest{
					{ClientOrderID: "ro-buy-no-short", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: ossQ(5), ReduceOnly: true},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1, AllowShort: true, ShortCollateralBps: fixed.NewBps(10_500), ShortMaturityDays: 90,
	})
	if err != nil || res.ConservationErr != nil {
		t.Fatalf("err=%v cons=%v", err, res.ConservationErr)
	}
	if len(res.FinalLedger.ShortPositions) != 0 {
		t.Fatalf("phantom short opened: %+v", res.FinalLedger.ShortPositions)
	}
	if res.FinalLedger.Positions["005930"].Qty != ossQ(49) {
		t.Fatalf("expected long qty=49, got %+v", res.FinalLedger.Positions["005930"])
	}
	rej := make(map[string]string)
	for _, r := range res.RejectedOrders {
		rej[r.ClientOrderID] = r.Reason
	}
	if rej["ro-flat"] != "reduce_only_no_position" || rej["ro-excess"] != "reduce_only_exceeds_position" || rej["ro-buy-no-short"] != "reduce_only_no_short" {
		t.Fatalf("unexpected reject reasons: %+v", rej)
	}
}

func TestOSSLean10368UnverifiedHaltedAndVIBarNeverTriggersStopOrLimit(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.June, 1)
	d1 := timeline.MakeDate(2026, time.June, 2)
	d2 := timeline.MakeDate(2026, time.June, 3)
	costs := instrument.CostSchedule{Explicit: true, Market: instrument.MarketKRXKOSPI, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1), SlippageBps: fixed.NewBps(0)}
	initCash, _ := fixed.CashFromInt(10_000_000)

	cases := []struct {
		name       string
		defectBar  pit.MarketBar
		wantReject string
		wantFillD2 bool
	}{
		{
			name:       "unverified_raw",
			defectBar:  pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(110_000), RawHigh: ossP(110_000), RawLow: ossP(110_000), RawClose: ossP(110_000), PrevClose: ossP(100_000), Volume: ossQ(10), VerifiedRaw: false},
			wantReject: "unverified_raw_price",
		},
		{
			name:       "invalid_ohlc",
			defectBar:  pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(110_000), RawHigh: ossP(105_000), RawLow: ossP(112_000), RawClose: ossP(110_000), PrevClose: ossP(100_000), Volume: ossQ(10_000), VerifiedRaw: true},
			wantReject: "invalid_ohlc",
		},
		{
			name:       "halted",
			defectBar:  pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(110_000), RawHigh: ossP(110_000), RawLow: ossP(110_000), RawClose: ossP(110_000), PrevClose: ossP(100_000), Volume: ossQ(10_000), IsHalted: true, VerifiedRaw: true},
			wantFillD2: true,
		},
		{
			name:       "zero_vol",
			defectBar:  pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(110_000), RawHigh: ossP(110_000), RawLow: ossP(110_000), RawClose: ossP(110_000), PrevClose: ossP(100_000), Volume: ossQ(0), VerifiedRaw: true},
			wantFillD2: true,
		},
		{
			name:       "vi_halt",
			defectBar:  pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(110_000), RawHigh: ossP(110_000), RawLow: ossP(110_000), RawClose: ossP(110_000), PrevClose: ossP(100_000), Volume: ossQ(10_000), IsVITriggered: true, VerifiedRaw: true},
			wantFillD2: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream, err := timeline.NewStream([]timeline.Fact{
				ossBarFact(pit.MarketBar{Date: d0, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(100_000), RawHigh: ossP(100_500), RawLow: ossP(99_500), RawClose: ossP(100_000), PrevClose: ossP(100_000), Volume: ossQ(10_000), VerifiedRaw: true}),
				ossBarFact(tc.defectBar),
				ossBarFact(pit.MarketBar{Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(106_000), RawHigh: ossP(107_000), RawLow: ossP(105_000), RawClose: ossP(106_000), PrevClose: ossP(100_000), Volume: ossQ(10_000), VerifiedRaw: true}),
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := Run(stream, &scriptedStrat{
				name: "lean_10368_" + tc.name,
				fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
					if ctx.Date() == d0 {
						return []execution.OrderRequest{
							{ClientOrderID: "stop-off", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderStop, TIF: execution.TIFGTC, Qty: ossQ(5), StopPrice: ossP(105_000)},
						}, nil
					}
					return nil, nil
				},
			}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs, FillDelayBars: 1})
			if err != nil || res.ConservationErr != nil {
				t.Fatalf("err=%v cons=%v", err, res.ConservationErr)
			}
			if tc.wantFillD2 {
				if len(res.RejectedOrders) != 0 {
					t.Fatalf("expected no reject on %s bar, got %+v", tc.name, res.RejectedOrders)
				}
				if len(res.Fills) != 1 || res.Fills[0].Date != d2 || res.Fills[0].Price != ossP(106_000) {
					t.Fatalf("expected single clean d2 fill at max(open=106000,stop=105000), got %+v", res.Fills)
				}
			} else {
				if len(res.Fills) != 0 {
					t.Fatalf("expected 0 fills on %s bar, got %+v", tc.name, res.Fills)
				}
				if len(res.RejectedOrders) != 1 || res.RejectedOrders[0].Date != d1 || res.RejectedOrders[0].Reason != tc.wantReject {
					t.Fatalf("expected d1 reject %q, got %+v", tc.wantReject, res.RejectedOrders)
				}
			}
		})
	}
}

func TestOSSLeanStopLimitTwoPhaseTriggerPersistsAcrossBars(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.June, 1)
	d1 := timeline.MakeDate(2026, time.June, 2)
	d2 := timeline.MakeDate(2026, time.June, 3)
	d3 := timeline.MakeDate(2026, time.June, 4)
	mk := func(d timeline.Date, sym string, px int64) timeline.Fact {
		return ossBarFact(pit.MarketBar{
			Date: d, Symbol: sym, Market: instrument.MarketUS,
			RawOpen: ossP(px), RawHigh: ossP(px), RawLow: ossP(px), RawClose: ossP(px), PrevClose: ossP(px),
			Volume: ossQ(10_000), VerifiedRaw: true,
		})
	}
	mkDec := func(d timeline.Date, sym, px string) timeline.Fact {
		tks, _ := fixed.ParseDecimal(px)
		pr, _ := fixed.NewPrice(tks)
		return ossBarFact(pit.MarketBar{
			Date: d, Symbol: sym, Market: instrument.MarketUS,
			RawOpen: pr, RawHigh: pr, RawLow: pr, RawClose: pr, PrevClose: pr,
			Volume: ossQ(10_000), VerifiedRaw: true,
		})
	}
	buyStopTks, _ := fixed.ParseDecimal("101.50")
	buyLimitTks, _ := fixed.ParseDecimal("101.75")
	buyStop, _ := fixed.NewPrice(buyStopTks)
	buyLimit, _ := fixed.NewPrice(buyLimitTks)

	buyStream, err := timeline.NewStream([]timeline.Fact{
		mk(d0, "SPY", 100),
		mk(d1, "SPY", 100),
		mk(d2, "SPY", 102),
		mkDec(d3, "SPY", "101.00"),
	})
	if err != nil {
		t.Fatal(err)
	}
	costs := instrument.CostSchedule{Explicit: true, Market: instrument.MarketUS, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1), SlippageBps: fixed.NewBps(0)}
	initCash, _ := fixed.CashFromInt(100_000)

	buyRes, err := Run(buyStream, &scriptedStrat{
		name: "lean_stoplimit_buy",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{
					{ClientOrderID: "sl-buy", Symbol: "SPY", Market: instrument.MarketUS, Side: ledger.SideBuy, Type: execution.OrderStopLimit, TIF: execution.TIFGTC, Qty: ossQ(100), StopPrice: buyStop, LimitPrice: buyLimit},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs, FillDelayBars: 1})
	if err != nil || buyRes.ConservationErr != nil {
		t.Fatalf("buy stop-limit err=%v cons=%v", err, buyRes.ConservationErr)
	}
	if len(buyRes.Fills) != 1 || buyRes.Fills[0].Date != d3 || buyRes.Fills[0].Price != ossP(101) {
		t.Fatalf("expected persisted buy stop-limit fill on d3 at 101.00 (below stop & limit after d2 trigger), got fills=%+v rej=%+v", buyRes.Fills, buyRes.RejectedOrders)
	}

	sellStream, err := timeline.NewStream([]timeline.Fact{
		mk(d0, "SPY", 102),
		mk(d1, "SPY", 102),
		mk(d2, "SPY", 101),
		mkDec(d3, "SPY", "101.80"),
	})
	if err != nil {
		t.Fatal(err)
	}
	sellRes, err := Run(sellStream, &scriptedStrat{
		name: "lean_stoplimit_sell",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			switch ctx.Date() {
			case d0:
				return []execution.OrderRequest{
					{ClientOrderID: "seed-long", Symbol: "SPY", Market: instrument.MarketUS, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: ossQ(100)},
					{ClientOrderID: "sl-sell", Symbol: "SPY", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderStopLimit, TIF: execution.TIFGTC, Qty: ossQ(100), StopPrice: buyLimit, LimitPrice: buyStop},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs, FillDelayBars: 1})
	if err != nil || sellRes.ConservationErr != nil {
		t.Fatalf("sell stop-limit err=%v cons=%v", err, sellRes.ConservationErr)
	}
	if len(sellRes.Fills) != 2 || sellRes.Fills[1].Date != d3 || sellRes.Fills[1].Price.Ticks() != 101_80000000 {
		t.Fatalf("expected persisted sell stop-limit fill on d3 at 101.80 (above stop & limit after d2 trigger), got fills=%+v rej=%+v", sellRes.Fills, sellRes.RejectedOrders)
	}
}

func TestOSSZipline332AndPR350ReverseSplitOnGTCAndPartialFillOrder(t *testing.T) {
	d0 := timeline.MakeDate(2025, time.May, 30)
	d1 := timeline.MakeDate(2025, time.June, 2)
	d2 := timeline.MakeDate(2025, time.June, 3)
	d3 := timeline.MakeDate(2025, time.June, 4)

	mulnStream, err := timeline.NewStream([]timeline.Fact{
		ossBarFact(pit.MarketBar{Date: d0, Symbol: "MULN", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(1), RawHigh: ossP(1), RawLow: ossP(1), RawClose: ossP(1), PrevClose: ossP(1), Volume: ossQ(10_000), VerifiedRaw: true}),
		{
			Kind: timeline.FactCorpAction, Symbol: "MULN",
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(d1.KSTMarketOpenMicros() - 1000), Available: timeline.NewAvailableTs(d1.KSTMarketOpenMicros() - 1000)},
			Payload: ledger.CorpAction{Date: d1, Symbol: "MULN", Market: instrument.MarketKRXKOSPI, Kind: ledger.CorpSplit, Num: 1, Den: 100, CashPerShare: ossP(40)},
		},
		ossBarFact(pit.MarketBar{Date: d1, Symbol: "MULN", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(40), RawHigh: ossP(40), RawLow: ossP(40), RawClose: ossP(40), PrevClose: ossP(40), Volume: ossQ(10_000), VerifiedRaw: true}),
		{
			Kind: timeline.FactCorpAction, Symbol: "MULN",
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketOpenMicros() - 1000), Available: timeline.NewAvailableTs(d2.KSTMarketOpenMicros() - 1000)},
			Payload: ledger.CorpAction{Date: d2, Symbol: "MULN", Market: instrument.MarketKRXKOSPI, Kind: ledger.CorpDelist, CashPerShare: ossP(0)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	krxCosts := instrument.CostSchedule{Explicit: true, Market: instrument.MarketKRXKOSPI, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1), SlippageBps: fixed.NewBps(0)}
	initCash, _ := fixed.CashFromInt(100_000)

	mulnRes, err := Run(mulnStream, &scriptedStrat{
		name: "zipline_332_muln",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{
					{ClientOrderID: "zombie-short", Symbol: "MULN", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderLimit, TIF: execution.TIFGTC, Qty: ossQ(9), LimitPrice: ossP(1), LocateID: "NSDS-M"},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: krxCosts, FillDelayBars: 1, AllowShort: true, ShortCollateralBps: fixed.NewBps(10_500), ShortMaturityDays: 90})
	if err != nil || mulnRes.ConservationErr != nil {
		t.Fatalf("muln err=%v cons=%v", err, mulnRes.ConservationErr)
	}
	if len(mulnRes.Fills) != 0 {
		t.Fatalf("zipline #332 zombie order filled after 1:100 reverse split: %+v", mulnRes.Fills)
	}
	foundZeroCancel := false
	for _, r := range mulnRes.RejectedOrders {
		if r.ClientOrderID == "zombie-short" && r.Reason == "canceled_corp_split_zero_qty" {
			foundZeroCancel = true
		}
	}
	if !foundZeroCancel {
		t.Fatalf("expected canceled_corp_split_zero_qty on MULN zombie order, got %+v", mulnRes.RejectedOrders)
	}

	usCosts := instrument.CostSchedule{Explicit: true, Market: instrument.MarketUS, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1), SlippageBps: fixed.NewBps(0)}
	usSplitStream, err := timeline.NewStream([]timeline.Fact{
		ossBarFact(pit.MarketBar{Date: d0, Symbol: "MULN", Market: instrument.MarketUS, RawOpen: ossP(1), RawHigh: ossP(1), RawLow: ossP(1), RawClose: ossP(1), PrevClose: ossP(1), Volume: ossQ(10_000), VerifiedRaw: true}),
		{
			Kind: timeline.FactCorpAction, Symbol: "MULN",
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(d1.USMarketOpenMicros() - 1000), Available: timeline.NewAvailableTs(d1.USMarketOpenMicros() - 1000)},
			Payload: ledger.CorpAction{Date: d1, Symbol: "MULN", Market: instrument.MarketUS, Kind: ledger.CorpSplit, Num: 1, Den: 100, CashPerShare: ossP(40)},
		},
		ossBarFact(pit.MarketBar{Date: d1, Symbol: "MULN", Market: instrument.MarketUS, RawOpen: ossP(40), RawHigh: ossP(40), RawLow: ossP(40), RawClose: ossP(40), PrevClose: ossP(40), Volume: ossQ(10_000), VerifiedRaw: true}),
		ossBarFact(pit.MarketBar{Date: d2, Symbol: "MULN", Market: instrument.MarketUS, RawOpen: ossP(100), RawHigh: ossP(100), RawLow: ossP(100), RawClose: ossP(100), PrevClose: ossP(40), Volume: ossQ(10_000), VerifiedRaw: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	usSplitRes, err := Run(usSplitStream, &scriptedStrat{
		name: "zipline_332_us_frac",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{
					{ClientOrderID: "us-frac-short", Symbol: "MULN", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderLimit, TIF: execution.TIFGTC, Qty: ossQ(9), LimitPrice: ossP(1), LocateID: "NSDS-U"},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: usCosts, FillDelayBars: 1, AllowShort: true, ShortCollateralBps: fixed.NewBps(10_500), ShortMaturityDays: 90})
	if err != nil || usSplitRes.ConservationErr != nil {
		t.Fatalf("us split err=%v cons=%v", err, usSplitRes.ConservationErr)
	}
	if len(usSplitRes.RejectedOrders) != 0 {
		t.Fatalf("expected no rejections on US reverse-split order, got %+v", usSplitRes.RejectedOrders)
	}
	if len(usSplitRes.Fills) != 1 || usSplitRes.Fills[0].Date != d2 || usSplitRes.Fills[0].Qty.Ticks() != 9_000_000 || usSplitRes.Fills[0].Price != ossP(100) {
		t.Fatalf("expected US 1:100 reverse-split fill on d2 qty=0.09 price=100, got %+v", usSplitRes.Fills)
	}

	pfStream, err := timeline.NewStream([]timeline.Fact{
		ossBarFact(pit.MarketBar{Date: d0, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(1_000), RawHigh: ossP(1_000), RawLow: ossP(1_000), RawClose: ossP(1_000), PrevClose: ossP(1_000), Volume: ossQ(100), VerifiedRaw: true}),
		ossBarFact(pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(1_000), RawHigh: ossP(1_000), RawLow: ossP(1_000), RawClose: ossP(1_000), PrevClose: ossP(1_000), Volume: ossQ(100), VerifiedRaw: true}),
		{
			Kind: timeline.FactCorpAction, Symbol: "005930",
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketOpenMicros() - 1000), Available: timeline.NewAvailableTs(d2.KSTMarketOpenMicros() - 1000)},
			Payload: ledger.CorpAction{Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: ledger.CorpSplit, Num: 1, Den: 10, CashPerShare: ossP(10_000)},
		},
		ossBarFact(pit.MarketBar{Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(10_000), RawHigh: ossP(10_000), RawLow: ossP(10_000), RawClose: ossP(10_000), PrevClose: ossP(10_000), Volume: ossQ(1_000), VerifiedRaw: true}),
		ossBarFact(pit.MarketBar{Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(10_000), RawHigh: ossP(10_000), RawLow: ossP(10_000), RawClose: ossP(10_000), PrevClose: ossP(10_000), Volume: ossQ(1_000), VerifiedRaw: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	pfRes, err := Run(pfStream, &scriptedStrat{
		name: "zipline_pr350_partial",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{
					{ClientOrderID: "gtc-pf", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFGTC, Qty: ossQ(20), LimitPrice: ossP(1_000)},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: krxCosts, FillDelayBars: 1, MaxParticipationBps: fixed.NewBps(900)})
	if err != nil || pfRes.ConservationErr != nil {
		t.Fatalf("partial-fill split err=%v cons=%v", err, pfRes.ConservationErr)
	}
	if len(pfRes.Fills) != 2 || pfRes.Fills[0].Qty != ossQ(9) || pfRes.Fills[1].Qty != ossQ(1) || pfRes.Fills[1].Price != ossP(10_000) {
		t.Fatalf("zipline PR #350 phantom extra share on partial-fill reverse split: fills=%+v rej=%+v", pfRes.Fills, pfRes.RejectedOrders)
	}

	offTickStream, err := timeline.NewStream([]timeline.Fact{
		ossBarFact(pit.MarketBar{Date: d0, Symbol: "000660", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(15_050), RawHigh: ossP(15_050), RawLow: ossP(15_050), RawClose: ossP(15_050), PrevClose: ossP(15_050), Volume: ossQ(1_000), VerifiedRaw: true}),
		{
			Kind: timeline.FactCorpAction, Symbol: "000660",
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(d1.KSTMarketOpenMicros() - 1000), Available: timeline.NewAvailableTs(d1.KSTMarketOpenMicros() - 1000)},
			Payload: ledger.CorpAction{Date: d1, Symbol: "000660", Market: instrument.MarketKRXKOSPI, Kind: ledger.CorpSplit, Num: 2, Den: 1},
		},
		ossBarFact(pit.MarketBar{Date: d1, Symbol: "000660", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(7_520), RawHigh: ossP(7_530), RawLow: ossP(7_510), RawClose: ossP(7_520), PrevClose: ossP(7_520), Volume: ossQ(1_000), VerifiedRaw: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	offRes, err := Run(offTickStream, &scriptedStrat{
		name: "split_off_tick",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{
					{ClientOrderID: "off-tick-gtc", Symbol: "000660", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFGTC, Qty: ossQ(10), LimitPrice: ossP(15_050)},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: krxCosts, FillDelayBars: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(offRes.Fills) != 0 || len(offRes.RejectedOrders) != 1 || offRes.RejectedOrders[0].Reason != "canceled_corp_split_off_tick" {
		t.Fatalf("expected off-tick split GTC cancel, got fills=%+v rej=%+v", offRes.Fills, offRes.RejectedOrders)
	}
}

func TestOSSZipline376CumulativeBarParticipationCap(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.June, 1)
	d1 := timeline.MakeDate(2026, time.June, 2)
	stream, err := timeline.NewStream([]timeline.Fact{
		ossBarFact(pit.MarketBar{Date: d0, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(10_000), RawHigh: ossP(10_000), RawLow: ossP(10_000), RawClose: ossP(10_000), PrevClose: ossP(10_000), Volume: ossQ(100), VerifiedRaw: true}),
		ossBarFact(pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(10_000), RawHigh: ossP(10_000), RawLow: ossP(10_000), RawClose: ossP(10_000), PrevClose: ossP(10_000), Volume: ossQ(100), VerifiedRaw: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	res, err := Run(stream, &scriptedStrat{
		name: "zipline_376",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{
					{ClientOrderID: "o1", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: ossQ(10)},
					{ClientOrderID: "o2", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: ossQ(10)},
				}, nil
			}
			return nil, nil
		},
	}, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1, MaxParticipationBps: fixed.NewBps(500)})
	if err != nil || res.ConservationErr != nil {
		t.Fatalf("err=%v cons=%v", err, res.ConservationErr)
	}
	var filledTotal int64
	for _, f := range res.Fills {
		filledTotal += f.Qty.Ticks()
	}
	if filledTotal != 5*fixed.Scale {
		t.Fatalf("zipline #376 bar participation exceeded 5%% cap: total=%d want=%d", filledTotal, 5*fixed.Scale)
	}
}

func TestOSSLean2762AndZipline367AndArrivalOrderInvariance(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.June, 1)
	dFri := timeline.MakeDate(2026, time.June, 5)
	dSat := timeline.MakeDate(2026, time.June, 6)
	dMon := timeline.MakeDate(2026, time.June, 8)
	dFriIntra := timeline.Fact{
		Kind:   timeline.FactBar,
		Symbol: "SPY",
		TS: timeline.Timestamps{
			Event:     timeline.NewEventTs(dFri.KSTMarketOpenMicros() + 45*60*1_000_000),
			Available: timeline.NewAvailableTs(dFri.KSTMarketOpenMicros() + 45*60*1_000_000),
		},
		Payload: pit.MarketBar{
			Date: dFri, Symbol: "SPY", Market: instrument.MarketKRXKOSPI,
			RawOpen: ossP(50_000), RawHigh: ossP(50_500), RawLow: ossP(49_500), RawClose: ossP(50_000), PrevClose: ossP(50_000),
			Volume: ossQ(10_000), VerifiedRaw: true,
		},
	}
	divFact := timeline.Fact{
		Kind:   timeline.FactCorpAction,
		Symbol: "005930",
		TS: timeline.Timestamps{
			Event:     timeline.NewEventTs(dSat.KSTDayStartMicros()),
			Available: timeline.NewAvailableTs(dSat.KSTDayStartMicros()),
		},
		Payload: ledger.CorpAction{Date: dSat, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: ledger.CorpCashDividend, CashPerShare: ossP(1_000)},
	}
	factsA := []timeline.Fact{
		ossBarFact(pit.MarketBar{Date: d0, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(50_000), RawHigh: ossP(50_000), RawLow: ossP(50_000), RawClose: ossP(50_000), PrevClose: ossP(50_000), Volume: ossQ(10_000), VerifiedRaw: true}),
		dFriIntra,
		ossBarFact(pit.MarketBar{Date: dFri, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(50_000), RawHigh: ossP(50_000), RawLow: ossP(50_000), RawClose: ossP(50_000), PrevClose: ossP(50_000), Volume: ossQ(10_000), VerifiedRaw: true}),
		divFact,
		ossBarFact(pit.MarketBar{Date: dMon, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: ossP(50_000), RawHigh: ossP(50_000), RawLow: ossP(50_000), RawClose: ossP(50_000), PrevClose: ossP(50_000), Volume: ossQ(10_000), VerifiedRaw: true}),
	}
	factsB := []timeline.Fact{factsA[4], factsA[2], factsA[3], factsA[0], factsA[1]}
	sA, err := timeline.NewStream(factsA)
	if err != nil {
		t.Fatal(err)
	}
	sB, err := timeline.NewStream(factsB)
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	costs := instrument.CostSchedule{Explicit: true, Market: instrument.MarketKRXKOSPI, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1), SlippageBps: fixed.NewBps(0)}
	strat := func() Strategy {
		return &scriptedStrat{
			name: "bitemporal_div",
			fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if ctx.Date() == d0 {
					return []execution.OrderRequest{
						{ClientOrderID: "buy-div", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: ossQ(10)},
					}, nil
				}
				if ctx.Date() == dFri && ctx.DecisionTime().Micros() == dFri.KSTMarketOpenMicros()+45*60*1_000_000 {
					return []execution.OrderRequest{
						{ClientOrderID: "stale-intra", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: ossQ(2)},
					}, nil
				}
				return nil, nil
			},
		}
	}
	rA, err := Run(sA, strat(), RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs, FillDelayBars: 1})
	if err != nil || rA.ConservationErr != nil {
		t.Fatalf("rA err=%v cons=%v", err, rA.ConservationErr)
	}
	rB, err := Run(sB, strat(), RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs, FillDelayBars: 1})
	if err != nil || rB.ConservationErr != nil {
		t.Fatalf("rB err=%v cons=%v", err, rB.ConservationErr)
	}
	wantDiv := int64(10*1_000) * fixed.Scale
	wantFee10 := int64(50) * fixed.Scale
	wantFee2 := int64(10) * fixed.Scale
	wantCash := initCash.Ticks() - (10*50_000+2*50_000)*fixed.Scale - wantFee10 - wantFee2 + wantDiv
	if rA.FinalLedger.DividendsEarned.Ticks() != wantDiv || rB.FinalLedger.DividendsEarned.Ticks() != wantDiv {
		t.Fatalf("zipline #367 holiday dividend mismatch: rA=%d rB=%d want=%d", rA.FinalLedger.DividendsEarned.Ticks(), rB.FinalLedger.DividendsEarned.Ticks(), wantDiv)
	}
	if rA.FinalLedger.Cash.Ticks() != wantCash || rB.FinalLedger.Cash.Ticks() != wantCash {
		t.Fatalf("cash mismatch: rA=%d rB=%d want=%d", rA.FinalLedger.Cash.Ticks(), rB.FinalLedger.Cash.Ticks(), wantCash)
	}
	if len(rA.Fills) != 2 || len(rB.Fills) != 2 || rA.Fills[0].Date != dFri || rA.Fills[1].Date != dMon || rB.Fills[0].Date != dFri || rB.Fills[1].Date != dMon {
		t.Fatalf("arrival order invariance or pre-submit guard failed: rA=%+v rB=%+v", rA.Fills, rB.Fills)
	}
}

func TestOSSKRXTickGridTransitions2023AndNXTSessionRules(t *testing.T) {
	preUnify := timeline.MakeDate(2023, time.January, 20)
	postUnify := timeline.MakeDate(2023, time.January, 25)
	preETF := timeline.MakeDate(2023, time.December, 8)
	postETF := timeline.MakeDate(2023, time.December, 11)

	if instrument.KRXTickSizeWon(1_500, instrument.MarketKRXKOSPI, preUnify) != 5 ||
		instrument.KRXTickSizeWon(15_000, instrument.MarketKRXKOSPI, preUnify) != 50 ||
		instrument.KRXTickSizeWon(150_000, instrument.MarketKRXKOSPI, preUnify) != 500 ||
		instrument.KRXTickSizeWon(150_000, instrument.MarketKRXKOSDAQ, preUnify) != 100 {
		t.Fatalf("pre-2023-01-25 KRX tick grid mismatch")
	}
	if instrument.KRXTickSizeWon(1_500, instrument.MarketKRXKOSPI, postUnify) != 1 ||
		instrument.KRXTickSizeWon(15_000, instrument.MarketKRXKOSPI, postUnify) != 10 ||
		instrument.KRXTickSizeWon(150_000, instrument.MarketKRXKOSPI, postUnify) != 100 ||
		instrument.KRXTickSizeWon(1_500, instrument.MarketKRXETF, postUnify) != 5 {
		t.Fatalf("post-2023-01-25 KRX tick grid mismatch (ETF must stay 5)")
	}
	if instrument.IsOnKRXTickGrid(ossP(1_853), instrument.MarketKRXETF, preETF) {
		t.Fatalf("expected 1853 KRW ETF off-tick before 2023-12-11")
	}
	if !instrument.IsOnKRXTickGrid(ossP(1_853), instrument.MarketKRXETF, postETF) ||
		instrument.IsOnKRXTickGrid(ossP(2_001), instrument.MarketKRXETF, postETF) {
		t.Fatalf("post-2023-12-11 ETF <2000 must be 1 KRW and >=2000 must be 5 KRW")
	}
	basePx, ok := instrument.KRXExRightsBasePrice(instrument.ExRightsRequest{PrevClose: ossP(20_000), IssuePrice: ossP(19_980), Num: 1, Den: 1, Market: instrument.MarketKRXKOSPI, ExDate: postUnify})
	if !ok || !instrument.IsOnKRXTickGrid(basePx, instrument.MarketKRXKOSPI, postUnify) {
		t.Fatalf("boundary ex-rights base price off tick grid: %v ok=%v", basePx, ok)
	}

	d := timeline.MakeDate(2026, time.June, 1)
	if instrument.NXTPreCloseMicros(d)-instrument.NXTPreOpenMicros(d) != 50*60*1_000_000 ||
		instrument.NXTAfterCloseMicros(d)-instrument.NXTAfterOpenMicros(d) != (4*3600+30*60)*1_000_000 {
		t.Fatalf("NXT session window duration mismatch")
	}
}

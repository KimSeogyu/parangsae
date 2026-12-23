package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestHardening_LiveFeedStateGatesFutureFactsAtDecision(t *testing.T) {
	d1 := timeline.MakeDate(2025, time.January, 2)
	d2 := timeline.MakeDate(2025, time.January, 3)
	av1 := timeline.NewAvailableTs(d1.KSTMarketCloseMicros())
	av2 := timeline.NewAvailableTs(d2.KSTMarketCloseMicros())
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }

	feed := NewLiveFeedState()
	pastFacts := []timeline.Fact{
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av1.Micros()), Available: av1}, Seq: 1, Symbol: "005930", Kind: timeline.FactBar, Payload: pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p(10_000), RawHigh: p(10_000), RawLow: p(10_000), RawClose: p(10_000), PrevClose: p(10_000), Volume: q(1000), VerifiedRaw: true}},
	}
	futureFacts := []timeline.Fact{
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av2.Micros()), Available: av2}, Seq: 2, Symbol: "005930", Kind: timeline.FactBar, Payload: pit.MarketBar{Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p(20_000), RawHigh: p(20_000), RawLow: p(20_000), RawClose: p(20_000), PrevClose: p(10_000), Volume: q(1000), VerifiedRaw: true}},
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av2.Micros()), Available: av2}, Seq: 3, Symbol: "005930", Kind: timeline.FactDisclosure, Payload: pit.DisclosureRecord{RceptNo: "FUT_DISC", StockCode: "005930", EventTs: timeline.NewEventTs(av2.Micros()), AvailableTs: av2}},
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av2.Micros()), Available: av2}, Seq: 4, Symbol: "005930", Kind: timeline.FactFundamental, Payload: pit.FundamentalRecord{Symbol: "005930", Metric: "OP", PeriodEnd: d2, ReportCode: "11011", FilingID: "FUT_FUND", Unit: pit.UnitKRW, Value: 999, AvailableTs: av2}},
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av2.Micros()), Available: av2}, Seq: 5, Symbol: "", Kind: timeline.FactSeries, Payload: pit.SeriesRecord{Date: d2, Series: "VKOSPI", Unit: pit.UnitIndex, Value: 3000, ScaleExp: -2, RevisionID: "fut", AvailableTs: av2}},
	}
	if err := feed.IngestFacts(append(pastFacts, futureFacts...)); err != nil {
		t.Fatal(err)
	}

	initCash, _ := fixed.CashFromInt(1_000_000)
	var leakedBar, leakedMark, leakedDisc, leakedFund, leakedSer bool
	strat := &funcStrat{
		name: "probe_future_leak",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if b, ok := ctx.LatestBar("005930"); ok && b.RawClose == p(20_000) {
				leakedBar = true
			}
			if m, ok := ctx.Mark("005930"); ok && m == p(20_000) {
				leakedMark = true
			}
			for _, d := range ctx.ActiveDisclosures() {
				if d.RceptNo == "FUT_DISC" {
					leakedDisc = true
				}
			}
			if _, ok := ctx.LatestFundamental("005930", "OP"); ok {
				leakedFund = true
			}
			if _, ok := ctx.LatestSeries("VKOSPI", ""); ok {
				leakedSer = true
			}
			return nil, nil
		},
	}
	if _, err := feed.InvokeStrategy(InvokeRequest{
		Strategy: strat,
		Ledger:   ledger.New(initCash, ledger.AccountingFIFO),
		Decision: timeline.NewDecisionTime(av1.Micros()),
		Date:     d1,
	}); err != nil {
		t.Fatal(err)
	}
	if leakedBar || leakedMark || leakedDisc || leakedFund || leakedSer {
		t.Fatalf("LiveFeedState leaked future facts: bar=%v mark=%v disc=%v fund=%v ser=%v", leakedBar, leakedMark, leakedDisc, leakedFund, leakedSer)
	}
}

func TestHardening_IsValidHoldoutFactBlocksPreHoldoutSmuggling(t *testing.T) {
	holdout := timeline.MakeDate(2025, time.January, 1)
	oldDate := timeline.MakeDate(2020, time.March, 15)
	holdDate := timeline.MakeDate(2025, time.January, 2)
	holdAv := timeline.NewAvailableTs(holdDate.KSTMarketCloseMicros())
	oldEv := timeline.NewEventTs(oldDate.KSTMarketCloseMicros())

	ancientFund := timeline.Fact{
		TS: timeline.Timestamps{Event: oldEv, Available: holdAv}, Seq: 1, Symbol: "005930", Kind: timeline.FactFundamental,
		Payload: pit.FundamentalRecord{Symbol: "005930", Metric: "REV", PeriodEnd: oldDate, ReportCode: "11011", FilingID: "OLD_F", Unit: pit.UnitKRW, Value: 100, AvailableTs: holdAv},
	}
	if ok, _ := IsValidHoldoutFact(ancientFund, holdout); ok {
		t.Fatalf("ancient 2020 fundamental must fail IsValidHoldoutFact")
	}

	ancientSer := timeline.Fact{
		TS: timeline.Timestamps{Event: oldEv, Available: holdAv}, Seq: 2, Symbol: "", Kind: timeline.FactSeries,
		Payload: pit.SeriesRecord{Date: oldDate, Series: "CPI", Unit: pit.UnitIndex, Value: 100, AvailableTs: holdAv},
	}
	if ok, _ := IsValidHoldoutFact(ancientSer, holdout); ok {
		t.Fatalf("ancient 2020 series must fail IsValidHoldoutFact")
	}

	smuggledDisc := timeline.Fact{
		TS: timeline.Timestamps{Event: timeline.NewEventTs(holdAv.Micros()), Available: holdAv}, Seq: 3, Symbol: "005930", Kind: timeline.FactDisclosure,
		Payload: pit.DisclosureRecord{
			RceptNo: "20200315000001", StockCode: "005930", EventTs: oldEv, AvailableTs: holdAv,
			Payload: event.ParsedDisclosure{RceptNo: "20200315000001", StockCode: "005930", EventDate: oldDate, AvailableTs: holdAv},
		},
	}
	if ok, _ := IsValidHoldoutFact(smuggledDisc, holdout); ok {
		t.Fatalf("pre-holdout disclosure payload must fail IsValidHoldoutFact")
	}
}

func TestHardening_HoldoutSessionSingleUse(t *testing.T) {
	d1 := timeline.MakeDate(2025, time.January, 2)
	p10k, _ := fixed.PriceFromInt(10_000)
	q100, _ := fixed.QtyFromInt(100)
	av := timeline.NewAvailableTs(d1.KSTMarketCloseMicros())
	stream, err := timeline.NewStream([]timeline.Fact{{
		TS: timeline.Timestamps{Event: timeline.NewEventTs(av.Micros()), Available: av}, Seq: 1, Symbol: "005930", Kind: timeline.FactBar,
		Payload: pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p10k, RawLow: p10k, RawClose: p10k, PrevClose: p10k, Volume: q100, VerifiedRaw: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := NewHoldoutUnlockToken("prereg-single", "H-single")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := tok.OpenSession("prereg-single", "H-single")
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	initCash, _ := fixed.CashFromInt(1_000_000)
	cfg := RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash,
		Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
		HoldoutStart: timeline.MakeDate(2025, time.January, 1),
	}
	cfg.AuthorizeHoldout(sess)
	noop := &funcStrat{name: "noop", fn: func(*CausalContext) ([]execution.OrderRequest, error) { return nil, nil }}
	if _, err := Run(stream, noop, cfg); err != nil {
		t.Fatalf("first holdout run failed: %v", err)
	}
	if _, err := Run(stream, noop, cfg); !errors.Is(err, ErrHoldoutTokenUsed) {
		t.Fatalf("expected ErrHoldoutTokenUsed on second Run of HoldoutSession, got %v", err)
	}
}

func TestHardening_AutoCoverRespectsParticipationCapAndKRXUptickZeroPrevClose(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.April, 1)
	d1 := timeline.MakeDate(2026, time.April, 2)
	d2 := timeline.MakeDate(2026, time.April, 3)
	d3 := timeline.MakeDate(2026, time.April, 15)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	mkBar := func(seq uint64, d timeline.Date, sym string, open, closePx, prevClose, vol int64) timeline.Fact {
		av := d.KSTMarketCloseMicros()
		hi := max(open, closePx)
		lo := min(open, closePx)
		return timeline.Fact{
			TS: timeline.Timestamps{Event: timeline.NewEventTs(av), Available: timeline.NewAvailableTs(av)}, Seq: seq, Symbol: sym, Kind: timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI,
				RawOpen: p(open), RawHigh: p(hi), RawLow: p(lo), RawClose: p(closePx), PrevClose: p(prevClose), Volume: q(vol), VerifiedRaw: true,
			},
		}
	}

	stream, err := timeline.NewStream([]timeline.Fact{
		mkBar(1, d0, "005930", 10_000, 10_000, 10_000, 10_000),
		mkBar(2, d1, "005930", 9_000, 9_500, 0, 10_000),
		mkBar(3, d2, "005930", 10_000, 10_000, 9_500, 10_000),
		mkBar(4, d3, "005930", 10_000, 10_000, 10_000, 10),
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(5_000_000)
	cfg := RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1000),
		AllowShort:          true,
		ShortCollateralBps:  fixed.NewBps(10_500),
		ShortMaturityDays:   5,
	}
	strat := &funcStrat{
		name: "short_cap_uptick",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d0 {
				return []execution.OrderRequest{{
					ClientOrderID: "downtick-zero-prev", Symbol: "005930", Market: instrument.MarketKRXKOSPI,
					Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(10), LocateID: "L1",
				}}, nil
			}
			if ctx.Date() == d1 {
				return []execution.OrderRequest{{
					ClientOrderID: "open-short-100", Symbol: "005930", Market: instrument.MarketKRXKOSPI,
					Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(100), LocateID: "L2",
				}}, nil
			}
			return nil, nil
		},
	}
	res, err := Run(stream, strat, cfg)
	if err != nil {
		t.Fatal(err)
	}
	rej := make(map[string]string)
	for _, r := range res.RejectedOrders {
		rej[r.ClientOrderID] = r.Reason
	}
	if rej["downtick-zero-prev"] != "uptick_rule_violation" {
		t.Fatalf("expected uptick_rule_violation when PrevClose=0 and RawOpen<priorClose, got %q (%+v)", rej["downtick-zero-prev"], res.RejectedOrders)
	}
	var autoCoverQty int64
	for _, f := range res.Fills {
		if f.Date == d3 && f.Side == ledger.SideBuy {
			autoCoverQty += f.Qty.Ticks()
		}
	}
	if autoCoverQty != 1*fixed.Scale {
		t.Fatalf("auto-cover must cap at 10%% of vol=10 (1 share), got %d ticks", autoCoverQty)
	}
}

func TestHardening_UnverifiedBarDoesNotCorruptMidRunEquityAndSameTsBarsPreserveFirst(t *testing.T) {
	d1 := timeline.MakeDate(2025, time.January, 2)
	d2 := timeline.MakeDate(2025, time.January, 3)
	d3 := timeline.MakeDate(2025, time.January, 6)
	d4 := timeline.MakeDate(2025, time.January, 7)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }

	av1 := d1.KSTMarketCloseMicros()
	av2 := d2.KSTMarketCloseMicros()
	av3 := d3.KSTMarketCloseMicros()
	av4 := d4.KSTMarketCloseMicros()

	stream, err := timeline.NewStream([]timeline.Fact{
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av1), Available: timeline.NewAvailableTs(av1)}, Seq: 1, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p(10_000), RawHigh: p(10_000), RawLow: p(10_000), RawClose: p(10_000), PrevClose: p(10_000), Volume: q(1000), VerifiedRaw: true}},
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av2), Available: timeline.NewAvailableTs(av2)}, Seq: 2, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p(10_000), RawHigh: p(10_000), RawLow: p(10_000), RawClose: p(10_000), PrevClose: p(10_000), Volume: q(1000), VerifiedRaw: true}},
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av2), Available: timeline.NewAvailableTs(av2)}, Seq: 3, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p(50_000), RawHigh: p(50_000), RawLow: p(50_000), RawClose: p(10_000), PrevClose: p(10_000), Volume: q(1000), VerifiedRaw: true}},
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av3), Available: timeline.NewAvailableTs(av3)}, Seq: 4, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p(50_000), RawHigh: p(50_000), RawLow: p(50_000), RawClose: p(50_000), PrevClose: p(10_000), Volume: q(0), IsHalted: true, VerifiedRaw: false}},
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av4), Available: timeline.NewAvailableTs(av4)}, Seq: 5, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{Date: d4, Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawOpen: p(10_000), RawHigh: p(10_000), RawLow: p(10_000), RawClose: p(10_000), PrevClose: p(10_000), Volume: q(1000), VerifiedRaw: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	strat := &funcStrat{
		name: "buy_d1",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d1 {
				return []execution.OrderRequest{{
					ClientOrderID: "buy1", Symbol: "005930", Market: instrument.MarketKRXKOSPI,
					Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(100),
				}}, nil
			}
			return nil, nil
		},
	}
	res, err := Run(stream, strat, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash,
		Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fills) != 1 || res.Fills[0].Price.Ticks() > 11_000*fixed.Scale {
		t.Fatalf("expected fill against first same-ts bar (open=10000), got %+v", res.Fills)
	}
	if res.EquityCurve[2].Equity.Ticks() > 10_500_000*fixed.Scale {
		t.Fatalf("unverified halted bar RawClose=50000 corrupted EquityCurve[2]=%s", fixed.FormatDecimal(res.EquityCurve[2].Equity.Ticks()))
	}
}

func TestHardening_ShortCollateralOpenMarks_USSplit_EntitlementSplit_StopLimit_LockedQty(t *testing.T) {
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }

	t.Run("short_collateral_uses_open_marks_not_stale_preclose", func(t *testing.T) {
		d1 := timeline.MakeDate(2026, time.January, 5)
		d2 := timeline.MakeDate(2026, time.January, 6)
		d3 := timeline.MakeDate(2026, time.January, 7)
		mkUS := func(seq uint64, d timeline.Date, sym string, open, closePx int64) timeline.Fact {
			av := d.USMarketCloseMicros()
			return timeline.Fact{
				TS: timeline.Timestamps{Event: timeline.NewEventTs(av), Available: timeline.NewAvailableTs(av)}, Seq: seq, Symbol: sym, Kind: timeline.FactBar,
				Payload: pit.MarketBar{
					Date: d, Symbol: sym, Market: instrument.MarketUS,
					RawOpen: p(open), RawHigh: p(max(open, closePx)), RawLow: p(min(open, closePx)), RawClose: p(closePx), PrevClose: p(open),
					Volume: q(100_000), VerifiedRaw: true,
				},
			}
		}
		stream, err := timeline.NewStream([]timeline.Fact{
			mkUS(1, d1, "LONG_A", 100, 100),
			mkUS(2, d1, "SHORT_B", 100, 100),
			mkUS(3, d2, "LONG_A", 100, 100),
			mkUS(4, d2, "SHORT_B", 100, 100),
			mkUS(5, d3, "LONG_A", 10, 10),
			mkUS(6, d3, "SHORT_B", 100, 100),
		})
		if err != nil {
			t.Fatal(err)
		}
		initCash, _ := fixed.CashFromInt(1_000)
		strat := &funcStrat{
			name: "stale_coll_probe",
			fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if ctx.Date() == d1 {
					return []execution.OrderRequest{{
						ClientOrderID: "buy-long", Symbol: "LONG_A", Market: instrument.MarketUS,
						Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(9),
					}}, nil
				}
				if ctx.Date() == d2 {
					return []execution.OrderRequest{{
						ClientOrderID: "open-short", Symbol: "SHORT_B", Market: instrument.MarketUS,
						Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(9), LocateID: "L-US",
					}}, nil
				}
				return nil, nil
			},
		}
		res, err := Run(stream, strat, RunConfig{
			Mode: execution.ModeBacktest, InitialCash: initCash,
			Costs: instrument.DefaultKRXSchedule(instrument.MarketUS), FillDelayBars: 1,
			AllowShort: true, ShortCollateralBps: fixed.NewBps(10_500),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.FinalLedger.ShortPositions) != 0 {
			t.Fatalf("under-collateralized short opened via stale preCloseMarks: %+v", res.FinalLedger.ShortPositions)
		}
	})

	t.Run("us_split_reduce_only_and_stoplimit_non_inversion", func(t *testing.T) {
		d1 := timeline.MakeDate(2026, time.January, 5)
		d2 := timeline.MakeDate(2026, time.January, 6)
		d3 := timeline.MakeDate(2026, time.January, 7)
		d4 := timeline.MakeDate(2026, time.January, 8)
		mkUS := func(seq uint64, d timeline.Date, sym string, px int64) timeline.Fact {
			av := d.USMarketCloseMicros()
			return timeline.Fact{
				TS: timeline.Timestamps{Event: timeline.NewEventTs(av), Available: timeline.NewAvailableTs(av)}, Seq: seq, Symbol: sym, Kind: timeline.FactBar,
				Payload: pit.MarketBar{
					Date: d, Symbol: sym, Market: instrument.MarketUS,
					RawOpen: p(px), RawHigh: p(px), RawLow: p(px), RawClose: p(px), PrevClose: p(px),
					Volume: q(100_000), VerifiedRaw: true,
				},
			}
		}
		splitTs := d3.USMarketOpenMicros() - 1
		stream, err := timeline.NewStream([]timeline.Fact{
			mkUS(1, d1, "US_A", 100),
			mkUS(2, d2, "US_A", 100),
			{
				TS: timeline.Timestamps{Event: timeline.NewEventTs(splitTs), Available: timeline.NewAvailableTs(splitTs)}, Seq: 3, Symbol: "US_A", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d3, Symbol: "US_A", Market: instrument.MarketUS, Kind: ledger.CorpSplit, Num: 3, Den: 2, CashPerShare: p(66)},
			},
			mkUS(4, d3, "US_A", 66),
			mkUS(5, d4, "US_A", 66),
		})
		if err != nil {
			t.Fatal(err)
		}
		initCash, _ := fixed.CashFromInt(10_000)
		strat := &funcStrat{
			name: "us_split_ro",
			fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if ctx.Date() == d1 {
					return []execution.OrderRequest{{
						ClientOrderID: "b5", Symbol: "US_A", Market: instrument.MarketUS,
						Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(5),
					}}, nil
				}
				if ctx.Date() == d2 {
					return []execution.OrderRequest{{
						ClientOrderID: "s5-ro", Symbol: "US_A", Market: instrument.MarketUS,
						Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(5), ReduceOnly: true,
					}}, nil
				}
				return nil, nil
			},
		}
		res, err := Run(stream, strat, RunConfig{
			Mode: execution.ModeBacktest, InitialCash: initCash,
			Costs: instrument.DefaultKRXSchedule(instrument.MarketUS), FillDelayBars: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Fills) != 2 || len(res.FinalLedger.Positions) != 0 {
			t.Fatalf("expected US ReduceOnly sell to succeed across 3:2 split, fills=%+v rej=%+v", res.Fills, res.RejectedOrders)
		}

		slStream, err := timeline.NewStream([]timeline.Fact{
			mkUS(1, d1, "US_SL", 90),
			{
				TS: timeline.Timestamps{Event: timeline.NewEventTs(d2.USMarketOpenMicros() - 1), Available: timeline.NewAvailableTs(d2.USMarketOpenMicros() - 1)}, Seq: 2, Symbol: "US_SL", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d2, Symbol: "US_SL", Market: instrument.MarketUS, Kind: ledger.CorpSplit, Num: 3, Den: 1},
			},
			{
				TS: timeline.Timestamps{Event: timeline.NewEventTs(d2.USMarketCloseMicros()), Available: timeline.NewAvailableTs(d2.USMarketCloseMicros())}, Seq: 3, Symbol: "US_SL", Kind: timeline.FactBar,
				Payload: pit.MarketBar{
					Date: d2, Symbol: "US_SL", Market: instrument.MarketUS,
					RawOpen: p(30), RawHigh: p(35), RawLow: p(30), RawClose: p(34), PrevClose: p(30),
					Volume: q(100_000), VerifiedRaw: true,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		slStrat := &funcStrat{
			name: "us_sl_split",
			fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if ctx.Date() == d1 {
					return []execution.OrderRequest{{
						ClientOrderID: "sl1", Symbol: "US_SL", Market: instrument.MarketUS,
						Side: ledger.SideBuy, Type: execution.OrderStopLimit, Qty: q(3),
						StopPrice: p(100), LimitPrice: p(100),
					}}, nil
				}
				return nil, nil
			},
		}
		slRes, err := Run(slStream, slStrat, RunConfig{
			Mode: execution.ModeBacktest, InitialCash: initCash,
			Costs: instrument.DefaultKRXSchedule(instrument.MarketUS), FillDelayBars: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(slRes.Fills) != 1 {
			t.Fatalf("Buy OrderStopLimit inverted on 3:1 split: fills=%+v rej=%+v", slRes.Fills, slRes.RejectedOrders)
		}
	})

	t.Run("entitlement_subprice_split_adjusted_and_position_copies_locked_qty", func(t *testing.T) {
		d1 := timeline.MakeDate(2026, time.January, 5)
		d2 := timeline.MakeDate(2026, time.January, 6)
		d3 := timeline.MakeDate(2026, time.January, 7)
		d4 := timeline.MakeDate(2026, time.January, 8)
		mkKR := func(seq uint64, d timeline.Date, px int64) timeline.Fact {
			av := d.KSTMarketCloseMicros()
			return timeline.Fact{
				TS: timeline.Timestamps{Event: timeline.NewEventTs(av), Available: timeline.NewAvailableTs(av)}, Seq: seq, Symbol: "AAA", Kind: timeline.FactBar,
				Payload: pit.MarketBar{
					Date: d, Symbol: "AAA", Market: instrument.MarketKRXKOSPI,
					RawOpen: p(px), RawHigh: p(px), RawLow: p(px), RawClose: p(px), PrevClose: p(px),
					Volume: q(100_000), VerifiedRaw: true,
				},
			}
		}
		stream, err := timeline.NewStream([]timeline.Fact{
			mkKR(1, d1, 10_000),
			mkKR(2, d2, 10_000),
			{
				TS: timeline.Timestamps{Event: timeline.NewEventTs(d3.KSTMarketOpenMicros() - 2), Available: timeline.NewAvailableTs(d3.KSTMarketOpenMicros() - 2)}, Seq: 3, Symbol: "AAA", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d3, Symbol: "AAA", Market: instrument.MarketKRXKOSPI, Kind: ledger.CorpRightsEntitlement, Num: 1, Den: 1, CashPerShare: p(5_000), EntitlementSymbol: "AAA-R"},
			},
			{
				TS: timeline.Timestamps{Event: timeline.NewEventTs(d3.KSTMarketOpenMicros() - 1), Available: timeline.NewAvailableTs(d3.KSTMarketOpenMicros() - 1)}, Seq: 4, Symbol: "AAA", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d3, Symbol: "AAA", Market: instrument.MarketKRXKOSPI, Kind: ledger.CorpSplit, Num: 1, Den: 2},
			},
			mkKR(5, d3, 20_000),
			{
				TS: timeline.Timestamps{Event: timeline.NewEventTs(d4.KSTMarketOpenMicros() - 1), Available: timeline.NewAvailableTs(d4.KSTMarketOpenMicros() - 1)}, Seq: 6, Symbol: "AAA", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d4, Symbol: "AAA", Market: instrument.MarketKRXKOSPI, Kind: ledger.CorpAppraisalLock, Num: 1, Den: 2},
			},
			mkKR(7, d4, 20_000),
		})
		if err != nil {
			t.Fatal(err)
		}
		initCash, _ := fixed.CashFromInt(1_000_000)
		var sawLocked int64
		strat := &funcStrat{
			name: "ent_and_locked",
			fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if ctx.Date() == d1 {
					return []execution.OrderRequest{{
						ClientOrderID: "buy-aaa", Symbol: "AAA", Market: instrument.MarketKRXKOSPI,
						Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(20),
					}}, nil
				}
				if ctx.Date() == d4 {
					if pos, ok := ctx.Position("AAA"); ok {
						sawLocked = pos.LockedQty.Ticks()
					}
				}
				return nil, nil
			},
		}
		res, err := Run(stream, strat, RunConfig{
			Mode: execution.ModeBacktest, InitialCash: initCash,
			Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Marks["AAA-R"].Ticks(); got != 10_000*fixed.Scale {
			t.Fatalf("entitlement subPrice not split-adjusted on 1:2 reverse split: got mark=%d want %d", got, 10_000*fixed.Scale)
		}
		if sawLocked != 5*fixed.Scale {
			t.Fatalf("CausalContext.Position dropped LockedQty: got %d want %d", sawLocked, 5*fixed.Scale)
		}
	})
}

func TestR2_02_EngineNotionalMatchesLedgerCeilFloorAndFees(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.January, 5)
	d2 := timeline.MakeDate(2026, time.January, 6)
	d3 := timeline.MakeDate(2026, time.January, 7)
	d4 := timeline.MakeDate(2026, time.January, 8)
	pBuy, _ := fixed.NewPrice(1000)
	pSell, _ := fixed.NewPrice(100_000_000)
	qFrac, _ := fixed.NewQty(1000)
	qVol, _ := fixed.QtyFromInt(1_000_000)

	makeBar := func(d timeline.Date, px fixed.Price, seq uint64) timeline.Fact {
		av := timeline.NewAvailableTs(d.KSTMarketCloseMicros())
		return timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(av.Micros()), Available: av},
			Seq:    seq,
			Symbol: "MICRO",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: "MICRO", Market: instrument.MarketUS,
				RawOpen: px, RawHigh: px, RawLow: px, RawClose: px, PrevClose: px,
				Volume: qVol, VerifiedRaw: true,
			},
		}
	}
	stream, err := timeline.NewStream([]timeline.Fact{
		makeBar(d1, pBuy, 1),
		makeBar(d2, pBuy, 2),
		makeBar(d3, pSell, 3),
		makeBar(d4, pSell, 4),
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(1000)
	costs := instrument.CostSchedule{
		Market:    instrument.MarketUS,
		BuyFeeBps: fixed.NewBps(500),
		Explicit:  true,
	}
	strat := &scriptedStrat{
		name: "r2_02_micro_us",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d1 {
				return []execution.OrderRequest{{
					ClientOrderID: "b1", Symbol: "MICRO", Market: instrument.MarketUS,
					Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qFrac,
				}}, nil
			}
			if ctx.Date() == d2 {
				return []execution.OrderRequest{{
					ClientOrderID: "s1", Symbol: "MICRO", Market: instrument.MarketUS,
					Side: ledger.SideSell, Type: execution.OrderMarket, Qty: qFrac,
				}}, nil
			}
			return nil, nil
		},
	}
	res, err := Run(stream, strat, RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         costs,
		FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fills) != 2 {
		t.Fatalf("expected 2 fills, got %d (rej=%+v)", len(res.Fills), res.RejectedOrders)
	}
	if res.Fills[0].Fee.Ticks() <= 0 {
		t.Fatalf("500bps BuyFeeBps must produce positive fee on US fractional buy, got %d", res.Fills[0].Fee.Ticks())
	}
	if len(res.TradePnLs) != 1 {
		t.Fatalf("expected 1 closed TradePnL, got %+v", res.TradePnLs)
	}
	ledgerPnL := res.FinalLedger.Cash.Ticks() - initCash.Ticks()
	if ledgerPnL != res.TradePnLs[0].NetPnL.Ticks() {
		t.Fatalf("ledger PnL (%d) != engine TradePnLs[0] (%d)", ledgerPnL, res.TradePnLs[0].NetPnL.Ticks())
	}
}

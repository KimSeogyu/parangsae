package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func bbPrice(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
func bbQty(v int64) fixed.Qty     { x, _ := fixed.QtyFromInt(v); return x }
func bbTS(ev, av timeline.UtcMicros) timeline.Timestamps {
	return timeline.Timestamps{
		Event:     timeline.NewEventTs(ev),
		Available: timeline.NewAvailableTs(av),
		Received:  timeline.NewReceivedTs(av),
	}
}

func bbDailyBars(sym string, mkt instrument.Market, start timeline.Date, n int, pxFn func(i int) (open, closePx, prevClose int64)) []timeline.Fact {
	out := make([]timeline.Fact, 0, n)
	d := start
	for i := 0; i < n; i++ {
		if i > 0 {
			d = instrument.AddKRXTradingDays(d, 1)
		}
		o, c, pc := pxFn(i)
		av := d.KSTMarketCloseMicros()
		out = append(out, timeline.Fact{
			Kind:   timeline.FactBar,
			Symbol: sym,
			TS:     bbTS(av, av),
			Payload: pit.MarketBar{
				Symbol: sym, Market: mkt, Date: d,
				RawOpen: bbPrice(o), RawHigh: bbPrice(max(o, c) + 500), RawLow: bbPrice(min(o, c) - 500), RawClose: bbPrice(c), PrevClose: bbPrice(pc),
				Volume: bbQty(1_000_000), VerifiedRaw: true,
			},
		})
	}
	return out
}

func TestBlackboxAll12StrategiesNonHollowCourtP1P2(t *testing.T) {
	t.Parallel()
	start := timeline.MakeDate(2026, time.January, 2)
	d1 := instrument.AddKRXTradingDays(start, 1)
	d2 := instrument.AddKRXTradingDays(start, 2)
	d15 := instrument.AddKRXTradingDays(start, 15)
	initCash, _ := fixed.CashFromInt(50_000_000)

	etfBars := append(
		bbDailyBars("069500", instrument.MarketKRXETF, start, 30, func(i int) (int64, int64, int64) {
			return int64(20_000 + max(0, i-1)*200), int64(20_000 + i*200), int64(20_000 + max(0, i-1)*200)
		}),
		bbDailyBars("114800", instrument.MarketKRXETF, start, 30, func(i int) (int64, int64, int64) {
			return int64(30_000 - max(0, i-1)*100), int64(30_000 - i*100), int64(30_000 - max(0, i-1)*100)
		})...,
	)
	var regimeSeries []timeline.Fact
	for i := 0; i < 30; i++ {
		d := instrument.AddKRXTradingDays(start, i)
		av := d.KSTMarketCloseMicros()
		for _, s := range []struct {
			name string
			unit pit.MetricUnit
			exp  int8
			val  int64
		}{{"VKOSPI", pit.UnitIndex, -2, 1800}, {"USDKRW", pit.UnitIndex, -2, 133000}, {"KR_3Y_YIELD", pit.UnitBps, 0, 350}} {
			regimeSeries = append(regimeSeries, timeline.Fact{
				Kind: timeline.FactSeries, TS: bbTS(av, av),
				Payload: pit.SeriesRecord{Date: d, Series: s.name, Unit: s.unit, Value: s.val, ScaleExp: s.exp, RevisionID: "eod", AvailableTs: timeline.NewAvailableTs(av)},
			})
		}
	}
	stockBars := bbDailyBars("005930", instrument.MarketKRXKOSPI, start, 30, func(i int) (int64, int64, int64) {
		return 50_000, 50_000, 50_000
	})
	pairBars := append(
		bbDailyBars("005930", instrument.MarketKRXKOSPI, start, 30, func(i int) (int64, int64, int64) {
			prev := int64(50_000 + max(0, i-1)*1_000)
			return prev, int64(50_000 + i*1_000), prev
		}),
		bbDailyBars("000660", instrument.MarketKRXKOSPI, start, 30, func(i int) (int64, int64, int64) {
			prev := int64(50_000 - max(0, i-1)*500)
			return prev, int64(50_000 - i*500), prev
		})...,
	)
	nxtBars := []timeline.Fact{
		{
			Kind: timeline.FactBar, Symbol: "005930", TS: bbTS(start.KSTMarketCloseMicros(), start.KSTMarketCloseMicros()),
			Payload: pit.MarketBar{
				Symbol: "005930", Market: instrument.MarketKRXKOSPI, Session: instrument.SessionNXTAfter, Date: start,
				RawOpen: bbPrice(50_000), RawHigh: bbPrice(51_500), RawLow: bbPrice(49_500), RawClose: bbPrice(51_000), PrevClose: bbPrice(50_000),
				Volume: bbQty(1_000_000), VerifiedRaw: true,
			},
		},
		{
			Kind: timeline.FactBar, Symbol: "005930", TS: bbTS(d1.KSTMarketCloseMicros(), d1.KSTMarketCloseMicros()),
			Payload: pit.MarketBar{
				Symbol: "005930", Market: instrument.MarketKRXKOSPI, Session: instrument.SessionNXTAfter, Date: d1,
				RawOpen: bbPrice(50_500), RawHigh: bbPrice(51_500), RawLow: bbPrice(50_000), RawClose: bbPrice(51_000), PrevClose: bbPrice(51_000),
				Volume: bbQty(1_000_000), VerifiedRaw: true,
			},
		},
	}

	discFact := func(d timeline.Date, rcept string, payload any) timeline.Fact {
		av := d.KSTMarketCloseMicros()
		return timeline.Fact{
			Kind:   timeline.FactDisclosure,
			Symbol: "005930",
			TS:     bbTS(d.KSTDayStartMicros(), av),
			Payload: pit.DisclosureRecord{
				RceptNo: rcept, StockCode: "005930", ReportName: "bb",
				EventTs: timeline.NewEventTs(d.KSTDayStartMicros()), AvailableTs: timeline.NewAvailableTs(av),
				Payload: payload,
			},
		}
	}

	mkFlow := func(d timeline.Date, series string, val int64) timeline.Fact {
		av := d.KSTMarketCloseMicros()
		return timeline.Fact{
			Kind:   timeline.FactSeries,
			Symbol: "005930",
			TS:     bbTS(d.KSTDayStartMicros(), av),
			Payload: pit.SeriesRecord{
				Date: d, Series: series, Symbol: "005930", Unit: pit.UnitKRW, Value: val, AvailableTs: timeline.NewAvailableTs(av),
			},
		}
	}

	cases := []struct {
		name  string
		mkt   instrument.Market
		short bool
		facts []timeline.Fact
	}{
		{
			name: "tender", mkt: instrument.MarketKRXKOSPI,
			facts: append(append([]timeline.Fact(nil), stockBars...), discFact(start, "20260102000001", tender.OfferDoc{
				RceptNo: "20260102000001", RceptDate: start, StockCode: "005930",
				OfferPrice: bbPrice(55_000), StartDate: start, EndDate: d15,
				IsCash: true, Condition: tender.ConditionUnconditionalFull,
			})),
		},
		{
			name: "rights", mkt: instrument.MarketKRXKOSPI,
			facts: append(append([]timeline.Fact(nil), stockBars...), discFact(start, "20260102000002", rights.RightsOfferingDoc{
				RceptNo: "20260102000002", RceptDate: start, StockCode: "005930",
				NewShares: bbQty(1000), IssuePrice: bbPrice(40_000), RecordDate: d2, ExRightsDate: d1,
				Method: rights.MethodShareholderAllotment, DiscountBps: fixed.NewBps(2_000),
			})),
		},
		{name: "etf_cta", mkt: instrument.MarketKRXETF, facts: etfBars},
		{name: "etf_risk_parity", mkt: instrument.MarketKRXETF, facts: etfBars},
		{name: "regime_switch", mkt: instrument.MarketKRXETF, facts: append(append([]timeline.Fact(nil), etfBars...), regimeSeries...)},
		{name: "residual_mom", mkt: instrument.MarketKRXKOSPI, facts: pairBars},
		{
			name: "buyback_cliff", mkt: instrument.MarketKRXKOSPI,
			facts: append(append([]timeline.Fact(nil), stockBars...), discFact(start, "20260102000003", buyback.Doc{
				RceptNo: "20260102000003", RceptDate: start, StockCode: "005930",
				Action: buyback.ActionAcquire, Shares: 100_000, AmountKRW: 5_000_000_000,
			})),
		},
		{
			name: "dividend_carry", mkt: instrument.MarketKRXKOSPI,
			facts: append(append([]timeline.Fact(nil), stockBars...), discFact(start, "20260102000004", governance.Doc{
				RceptNo: "20260102000004", RceptDate: start, StockCode: "005930",
				Kind: governance.EventDividend, RecordDate: instrument.AddKRXTradingDays(start, 8), DPS: 2_500,
			})),
		},
		{
			name: "cb_refix", mkt: instrument.MarketKRXKOSPI,
			facts: append(append([]timeline.Fact(nil), stockBars...), discFact(start, "20260102000005", mezzanine.Doc{
				RceptNo: "20260102000005", RceptDate: start, StockCode: "005930",
				Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix, PrevPrice: 5_000, ConversionPrice: 4_000, FloorRefixBps: fixed.NewBps(7_000),
			})),
		},
		{
			name: "flow_smart_money", mkt: instrument.MarketKRXKOSPI,
			facts: append(append([]timeline.Fact(nil), stockBars...),
				mkFlow(start, "FLOW_FOREIGN_NET_KRW", 100), mkFlow(start, "FLOW_PENSION_NET_KRW", 100),
				mkFlow(d1, "FLOW_FOREIGN_NET_KRW", 200), mkFlow(d1, "FLOW_PENSION_NET_KRW", 200),
				mkFlow(d2, "FLOW_FOREIGN_NET_KRW", 300), mkFlow(d2, "FLOW_PENSION_NET_KRW", 300),
			),
		},
		{
			name: "nxt_post_disclosure", mkt: instrument.MarketKRXKOSPI,
			facts: append(nxtBars, discFact(start, "20260102000006", buyback.Doc{
				RceptNo: "20260102000006", RceptDate: start, StockCode: "005930",
				Action: buyback.ActionAcquire, Shares: 100_000, AmountKRW: 5_000_000_000,
			})),
		},
		{name: "long_short_pair", mkt: instrument.MarketKRXKOSPI, short: true, facts: pairBars},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream, err := timeline.NewStream(tc.facts)
			if err != nil {
				t.Fatal(err)
			}
			factory, err := resolveStrategyFactory(tc.name)
			if err != nil {
				t.Fatal(err)
			}
			cfg := engine.RunConfig{
				Mode: execution.ModeBacktest, InitialCash: initCash,
				Costs: instrument.DefaultKRXSchedule(tc.mkt), FillDelayBars: 1,
				AllowShort: tc.short, ShortCollateralBps: fixed.NewBps(10_500), ShortMaturityDays: 90,
				HoldoutStart: timeline.MakeDate(2027, time.January, 1),
			}
			res, err := engine.Run(stream, factory(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Fills) == 0 {
				t.Fatalf("hollow black-box check: strategy %s produced 0 fills", tc.name)
			}
			v, err := court.Judge(court.TrialRequest{
				HypothesisID: "bb_nh_" + tc.name, PreregSHA256: "sha_bb_nh_" + tc.name, CumulativeTrialsM: 1,
				Stream: stream, StrategyFactory: factory, Config: cfg,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
				t.Fatalf("strategy %s failed P1/P2:\n%s", tc.name, court.FormatVerdict(v))
			}
		})
	}
}

func TestBlackboxStrategyTargetedCounterexamples(t *testing.T) {
	t.Parallel()
	d0 := timeline.MakeDate(2026, time.February, 2)
	d1 := timeline.MakeDate(2026, time.February, 3)
	d2 := timeline.MakeDate(2026, time.February, 4)
	d3 := timeline.MakeDate(2026, time.February, 5)
	initCash, _ := fixed.CashFromInt(20_000_000)

	zeroFlowFacts := []timeline.Fact{
		{Kind: timeline.FactBar, Symbol: "005930", TS: bbTS(d0.KSTDayStartMicros(), d0.KSTMarketCloseMicros()), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d0, RawOpen: bbPrice(50_000), RawHigh: bbPrice(51_000), RawLow: bbPrice(49_000), RawClose: bbPrice(50_000), PrevClose: bbPrice(50_000), Volume: bbQty(1_000_000), VerifiedRaw: true}},
		{Kind: timeline.FactBar, Symbol: "005930", TS: bbTS(d1.KSTDayStartMicros(), d1.KSTMarketCloseMicros()), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d1, RawOpen: bbPrice(50_000), RawHigh: bbPrice(51_000), RawLow: bbPrice(49_000), RawClose: bbPrice(50_000), PrevClose: bbPrice(50_000), Volume: bbQty(1_000_000), VerifiedRaw: true}},
		{Kind: timeline.FactBar, Symbol: "005930", TS: bbTS(d2.KSTDayStartMicros(), d2.KSTMarketCloseMicros()), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d2, RawOpen: bbPrice(50_000), RawHigh: bbPrice(51_000), RawLow: bbPrice(49_000), RawClose: bbPrice(50_000), PrevClose: bbPrice(50_000), Volume: bbQty(1_000_000), VerifiedRaw: true}},
		{Kind: timeline.FactBar, Symbol: "005930", TS: bbTS(d3.KSTDayStartMicros(), d3.KSTMarketCloseMicros()), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d3, RawOpen: bbPrice(50_000), RawHigh: bbPrice(51_000), RawLow: bbPrice(49_000), RawClose: bbPrice(50_000), PrevClose: bbPrice(50_000), Volume: bbQty(1_000_000), VerifiedRaw: true}},
		{Kind: timeline.FactSeries, Symbol: "005930", TS: bbTS(d0.KSTDayStartMicros(), d0.KSTMarketCloseMicros()), Payload: pit.SeriesRecord{Series: "FLOW_FOREIGN_NET_KRW", Symbol: "005930", Date: d0, Unit: pit.UnitKRW, Value: 100, AvailableTs: timeline.NewAvailableTs(d0.KSTMarketCloseMicros())}},
		{Kind: timeline.FactSeries, Symbol: "005930", TS: bbTS(d0.KSTDayStartMicros(), d0.KSTMarketCloseMicros()), Payload: pit.SeriesRecord{Series: "FLOW_PENSION_NET_KRW", Symbol: "005930", Date: d0, Unit: pit.UnitKRW, Value: 100, AvailableTs: timeline.NewAvailableTs(d0.KSTMarketCloseMicros())}},
		{Kind: timeline.FactSeries, Symbol: "005930", TS: bbTS(d1.KSTDayStartMicros(), d1.KSTMarketCloseMicros()), Payload: pit.SeriesRecord{Series: "FLOW_FOREIGN_NET_KRW", Symbol: "005930", Date: d1, Unit: pit.UnitKRW, Value: 0, AvailableTs: timeline.NewAvailableTs(d1.KSTMarketCloseMicros())}},
		{Kind: timeline.FactSeries, Symbol: "005930", TS: bbTS(d1.KSTDayStartMicros(), d1.KSTMarketCloseMicros()), Payload: pit.SeriesRecord{Series: "FLOW_PENSION_NET_KRW", Symbol: "005930", Date: d1, Unit: pit.UnitKRW, Value: 100, AvailableTs: timeline.NewAvailableTs(d1.KSTMarketCloseMicros())}},
		{Kind: timeline.FactSeries, Symbol: "005930", TS: bbTS(d2.KSTDayStartMicros(), d2.KSTMarketCloseMicros()), Payload: pit.SeriesRecord{Series: "FLOW_FOREIGN_NET_KRW", Symbol: "005930", Date: d2, Unit: pit.UnitKRW, Value: 100, AvailableTs: timeline.NewAvailableTs(d2.KSTMarketCloseMicros())}},
		{Kind: timeline.FactSeries, Symbol: "005930", TS: bbTS(d2.KSTDayStartMicros(), d2.KSTMarketCloseMicros()), Payload: pit.SeriesRecord{Series: "FLOW_PENSION_NET_KRW", Symbol: "005930", Date: d2, Unit: pit.UnitKRW, Value: 100, AvailableTs: timeline.NewAvailableTs(d2.KSTMarketCloseMicros())}},
		{Kind: timeline.FactSeries, Symbol: "005930", TS: bbTS(d2.KSTDayStartMicros(), d2.KSTMarketCloseMicros()+1), Payload: pit.SeriesRecord{Series: "FLOW_FOREIGN_NET_KRW", Symbol: "005930", Date: d2, Unit: pit.UnitKRW, Value: 200, RevisionID: "r2", AvailableTs: timeline.NewAvailableTs(d2.KSTMarketCloseMicros() + 1)}},
		{Kind: timeline.FactSeries, Symbol: "005930", TS: bbTS(d2.KSTDayStartMicros(), d2.KSTMarketCloseMicros()+1), Payload: pit.SeriesRecord{Series: "FLOW_PENSION_NET_KRW", Symbol: "005930", Date: d2, Unit: pit.UnitKRW, Value: 200, RevisionID: "r2", AvailableTs: timeline.NewAvailableTs(d2.KSTMarketCloseMicros() + 1)}},
	}
	zStream, err := timeline.NewStream(zeroFlowFacts)
	if err != nil {
		t.Fatal(err)
	}
	zRes, err := engine.Run(zStream, &flowSmartMoneyStrat{streakDays: 3, exitSellDays: 2, holdDays: 10}, engine.RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(zRes.Fills) != 0 {
		t.Fatalf("flow_smart_money must reject exact-zero flow and same-date revision stuffing, got %+v", zRes.Fills)
	}

	nxtBadFacts := []timeline.Fact{
		{Kind: timeline.FactBar, Symbol: "005930", TS: bbTS(d0.KSTMarketCloseMicros(), d0.KSTMarketCloseMicros()), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Session: instrument.SessionNXTAfter, Date: d0, RawOpen: bbPrice(50_000), RawHigh: bbPrice(51_000), RawLow: bbPrice(49_000), RawClose: bbPrice(50_000), PrevClose: bbPrice(0), Volume: bbQty(1_000_000), VerifiedRaw: true}},
		{Kind: timeline.FactDisclosure, Symbol: "005930", TS: bbTS(d0.KSTDayStartMicros(), d0.KSTMarketCloseMicros()), Payload: pit.DisclosureRecord{RceptNo: "20260202000001", StockCode: "005930", EventTs: timeline.NewEventTs(d0.KSTDayStartMicros()), AvailableTs: timeline.NewAvailableTs(d0.KSTMarketCloseMicros()), Payload: buyback.Doc{RceptNo: "20260202000001", RceptDate: d0, StockCode: "005930", Action: buyback.ActionAcquire, Shares: 1000}}},
		{Kind: timeline.FactBar, Symbol: "005930", TS: bbTS(d1.KSTMarketCloseMicros(), d1.KSTMarketCloseMicros()), Payload: pit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, Session: instrument.SessionNXTAfter, Date: d1, RawOpen: bbPrice(53_000), RawHigh: bbPrice(54_000), RawLow: bbPrice(52_000), RawClose: bbPrice(53_000), PrevClose: bbPrice(50_000), Volume: bbQty(1_000_000), VerifiedRaw: true}},
	}
	nStream, err := timeline.NewStream(nxtBadFacts)
	if err != nil {
		t.Fatal(err)
	}
	nRes, err := engine.Run(nStream, &nxtPostDisclosureStrat{maxGapBps: 600, holdDays: 5}, engine.RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(nRes.Fills) != 0 {
		t.Fatalf("nxt_post_disclosure must reject PrevClose==0 and exact +600bps gap, got %+v", nRes.Fills)
	}

	cbBars := bbDailyBars("005930", instrument.MarketKRXKOSPI, d0, 26, func(i int) (int64, int64, int64) { return 50_000, 50_000, 50_000 })
	cbFacts := append(cbBars,
		timeline.Fact{Kind: timeline.FactDisclosure, Symbol: "005930", TS: bbTS(d0.KSTDayStartMicros(), d0.KSTMarketCloseMicros()), Payload: pit.DisclosureRecord{RceptNo: "20260202000010", StockCode: "005930", EventTs: timeline.NewEventTs(d0.KSTDayStartMicros()), AvailableTs: timeline.NewAvailableTs(d0.KSTMarketCloseMicros()), Payload: mezzanine.Doc{RceptNo: "20260202000010", RceptDate: d0, StockCode: "005930", Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix, PrevPrice: 5_000, ConversionPrice: 5_000, FloorRefixBps: fixed.NewBps(7_000)}}},
		timeline.Fact{Kind: timeline.FactDisclosure, Symbol: "005930", TS: bbTS(d1.KSTDayStartMicros(), d1.KSTMarketCloseMicros()), Payload: pit.DisclosureRecord{RceptNo: "20260203000011", StockCode: "005930", EventTs: timeline.NewEventTs(d1.KSTDayStartMicros()), AvailableTs: timeline.NewAvailableTs(d1.KSTMarketCloseMicros()), Payload: mezzanine.Doc{RceptNo: "20260203000011", RceptDate: d1, StockCode: "005930", Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix, PrevPrice: 5_000, ConversionPrice: 4_000, FloorRefixBps: fixed.NewBps(7_000)}}},
		timeline.Fact{Kind: timeline.FactDisclosure, Symbol: "005930", TS: bbTS(d2.KSTDayStartMicros(), d2.KSTMarketCloseMicros()), Payload: pit.DisclosureRecord{RceptNo: "20260204000012", Supersedes: "20260203000011", StockCode: "005930", EventTs: timeline.NewEventTs(d2.KSTDayStartMicros()), AvailableTs: timeline.NewAvailableTs(d2.KSTMarketCloseMicros()), Payload: mezzanine.Doc{RceptNo: "20260204000012", RceptDate: d2, StockCode: "005930", Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix, PrevPrice: 5_000, ConversionPrice: 4_000, FloorRefixBps: fixed.NewBps(7_000)}}},
	)
	cbStream, err := timeline.NewStream(cbFacts)
	if err != nil {
		t.Fatal(err)
	}
	cbRes, err := engine.Run(cbStream, &cbRefixStrat{holdDays: 20}, engine.RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cbRes.Fills) != 2 {
		t.Fatalf("cb_refix must ignore zero-change refix and NOT re-enter on superseded amendment after exit (want 2 fills, got %d: %+v)", len(cbRes.Fills), cbRes.Fills)
	}

	futureUs := timeline.MakeDate(2026, time.January, 5).KSTMarketCloseMicros()
	decisionUs := timeline.MakeDate(2026, time.January, 2).KSTMarketCloseMicros()
	adapter := newLiveStrategyAdapter(&w10BuyOnceStrat{sym: "005930", qty: bbQty(1), date: timeline.MakeDate(2026, time.January, 5)})
	led := ledger.New(initCash, ledger.AccountingFIFO)
	ords, err := adapter.EvaluateCycle(liveEvalRequest{
		led:                led,
		availableCashTicks: initCash.Ticks(),
		decision:           timeline.NewDecisionTime(decisionUs),
		date:               timeline.MakeDate(2026, time.January, 2),
		facts: []timeline.Fact{
			{
				Kind:   timeline.FactBar,
				Symbol: "005930",
				TS:     bbTS(futureUs, futureUs),
				Payload: pit.MarketBar{
					Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: timeline.MakeDate(2026, time.January, 5),
					RawOpen: bbPrice(50_000), RawHigh: bbPrice(51_000), RawLow: bbPrice(49_000), RawClose: bbPrice(50_000), Volume: bbQty(100_000), VerifiedRaw: true,
				},
			},
		},
	})
	if err != nil || len(ords) != 0 {
		t.Fatalf("expected future fact blocked before ingestion, got ords=%+v err=%v", ords, err)
	}
	if _, leaked := adapter.feed.LatestBar("005930"); leaked {
		t.Fatalf("future bar leaked into LiveFeedState.latestBars")
	}
	if err := isKISSupportedOrder(execution.OrderRequest{Type: execution.OrderMarket, TIF: execution.TIFDay, LocateID: "NSDS-1"}); err == nil {
		t.Fatalf("expected LocateID order blocked before PRE_SUBMIT")
	}

	badRec := streamjsonl.Record{
		Kind: "corp_action", Date: d0, Symbol: "005930", Market: "KRX_KOSPI",
		CorpAction: &streamjsonl.CorpAction{ActionKind: "SPLIT", Num: 2, Den: 1, TaxBps: fixed.NewBps(10)},
	}
	badPath := filepath.Join(t.TempDir(), "bad_tax.jsonl")
	if err := WriteStreamJSONL(badPath, []streamjsonl.Record{badRec}); err == nil || !strings.Contains(err.Error(), "SPLIT") {
		t.Fatalf("expected SPLIT with TaxBps!=0 rejected by WriteStreamJSONL, got %v", err)
	}

	csvPath := filepath.Join(t.TempDir(), "retro.csv")
	csvContent := "series,symbol,date,available_ts,unit,value\nFLOW_FOREIGN_NET_KRW,005930,2024-12-30,2025-01-05T18:00:00+09:00,KRW,1000\n"
	if err := os.WriteFile(csvPath, []byte(csvContent), 0o600); err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	err = runCollectWithEnv([]string{
		"--symbols", "005930",
		"--from", "20241201",
		"--to", "20241231",
		"--out-dir", t.TempDir(),
		"--stream-out", filepath.Join(t.TempDir(), "s.jsonl"),
		"--series-csv", csvPath,
	}, collectEnv{}, slog.New(slog.NewTextHandler(&logBuf, nil)))
	if err == nil || !strings.Contains(err.Error(), "holdout series") {
		t.Fatalf("expected retroactive available_ts in --series-csv blocked by holdout gate, got err=%v logs=%s", err, logBuf.String())
	}
}

package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/contract"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/ownership"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/series"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func TestWave3IntegerMathHelpers(t *testing.T) {
	t.Parallel()
	if got := isqrtUint64(0); got != 0 {
		t.Fatalf("isqrtUint64(0) = %d", got)
	}
	if got := isqrtUint64(144); got != 12 {
		t.Fatalf("isqrtUint64(144) = %d", got)
	}
	p1 := wp9Px(10_000)
	p2 := wp9Px(10_500)
	if r, ok := clampedReturnBps(p2, p1); !ok || r != 500 {
		t.Fatalf("clampedReturnBps(10500,10000) = (%d,%v)", r, ok)
	}
	pTiny := fixed.Int128FromRaw(1)
	pHuge := wp9Px(1_000_000)
	if r, ok := clampedReturnBps(pHuge, pTiny); !ok || r != maxAbsReturnBps {
		t.Fatalf("expected clamp to %d, got (%d,%v)", maxAbsReturnBps, r, ok)
	}
}

func makeWave3ETFStream(n int) wp9Facts {
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), n)
	var w wp9Facts
	prevA, prevB := int64(30_000), int64(50_000)
	for i, d := range dates {
		curA := prevA + 150
		if i%5 == 2 {
			curA = prevA - 50
		}
		curB := prevB + 50
		if i%4 == 1 {
			curB = prevB - 20
		}
		w.bar(d, "069500", spec.MarketETF, prevA, curA, prevA, true)
		w.bar(d, "148070", spec.MarketETF, prevB, curB, prevB, true)
		av := int64(d.KSTMarketCloseMicros())
		vkVal := wp9Px(18)
		fxVal := wp9Px(1330)
		if i >= n/2 {
			vkVal = wp9Px(29)
			fxVal = wp9Px(1470)
		}
		w.series(d, av, "VKOSPI", timeline.UnitINDEX, vkVal)
		w.series(d, av, "USDKRW", timeline.UnitINDEX, fxVal)
		w.series(d, av, "KR_3Y_YIELD", timeline.UnitBPS, wp9Px(350))
		prevA, prevB = curA, curB
	}
	return w
}

func TestWave3AllStrategiesPassP1AndP2WithETFZeroSellTax(t *testing.T) {
	t.Parallel()
	w := makeWave3ETFStream(40)
	_, fac := w.memoryFactory()
	names := []string{"etf_cta", "etf_risk_parity", "regime_switch", "residual_mom"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			desc, ok := lookupStrategyByCLIKey(name)
			if !ok {
				t.Fatalf("unknown strategy %q", name)
			}
			v, err := court.Judge(context.Background(), wp9CourtRequest(t, fac, "dev", desc))
			if err != nil {
				t.Fatal(err)
			}
			if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
				t.Fatalf("%s failed P1/P2: %+v", name, v.Propositions)
			}
			res, tel := wp9Run(t, &w, desc.Factory())
			if res.FillCount == 0 {
				t.Fatalf("%s produced zero fills", name)
			}
			for _, f := range tel.Fills {
				if f.ID.MarketType == spec.MarketETF && f.Tax.Sign() != 0 {
					t.Fatalf("%s ETF fill had non-zero tax: %+v", name, f)
				}
			}
		})
	}
}

func TestWave4StreamRoundTripAndBuybackCliffP1P2(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2026, time.April, 1), 3)
	d1, d2, d3 := dates[0], dates[1], dates[2]
	var w wp9Facts
	w.bar(d1, "005930", spec.MarketEquity, 70_000, 70_500, 70_000, true)
	w.bar(d2, "005930", spec.MarketEquity, 70_500, 71_500, 70_000, true)
	w.bar(d3, "005930", spec.MarketEquity, 71_500, 72_000, 71_500, true)
	w.disclosure(int64(d1.KSTMarketCloseMicros()), "005930", "20260401000001", "", buyback.Doc{
		RceptNo: "20260401000001", RceptDate: d1, StockCode: "005930", Action: buyback.ActionCancel, Shares: 500_000, AmountKRW: 35_000_000_000,
	})
	w.disclosure(int64(d2.KSTMarketCloseMicros()), "005930", "20260402000002", "", contract.Doc{
		RceptNo: "20260402000002", RceptDate: d2, StockCode: "005930", ContractAmountKRW: 100_000_000_000, SalesRatioBps: fixed.NewSignedBps(2_000),
	})
	w.disclosure(int64(d2.KSTMarketCloseMicros()), "005930", "20260402000003", "", ownership.Doc{
		RceptNo: "20260402000003", RceptDate: d2, StockCode: "005930", HolderName: "펀드A", DeltaShares: 10_000,
	})
	w.disclosure(int64(d3.KSTMarketCloseMicros()), "005930", "20260403000004", "", buyback.Doc{
		RceptNo: "20260403000004", RceptDate: d3, StockCode: "005930", Action: buyback.ActionDispose, Shares: 200_000, AmountKRW: 14_000_000_000, IsThirdPartyOrEB: true,
	})
	desc, _ := lookupStrategyByCLIKey("buyback_cliff")
	_, fac := w.memoryFactory()
	v, err := court.Judge(context.Background(), wp9CourtRequest(t, fac, "dev", desc))
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
		t.Fatalf("buyback_cliff failed P1/P2: %+v", v.Propositions)
	}
}

func TestWave5DividendCarryAndCBRefixP1P2(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2026, time.March, 16), 3)
	d1, d2, d3 := dates[0], dates[1], dates[2]
	var w wp9Facts
	w.bar(d1, "005930", spec.MarketEquity, 20_000, 20_000, 20_000, true)
	w.bar(d2, "005930", spec.MarketEquity, 20_000, 20_400, 20_000, true)
	w.bar(d3, "005930", spec.MarketEquity, 20_400, 20_600, 20_400, true)
	w.disclosure(int64(d1.KSTMarketCloseMicros()), "005930", "20260316000001", "", governance.Doc{
		RceptNo: "20260316000001", RceptDate: d1, StockCode: "005930", Kind: governance.EventDividend,
		RecordDate: timeline.MakeDate(2026, time.March, 27), DPS: 1_000,
	})
	w.disclosure(int64(d1.KSTMarketCloseMicros()), "005930", "20260316000002", "", mezzanine.Doc{
		RceptNo: "20260316000002", RceptDate: d1, StockCode: "005930", Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix,
		PrevPrice: 10_000, ConversionPrice: 7_000, FloorRefixBps: fixed.MustBps(7_000),
	})
	_, fac := w.memoryFactory()
	for _, name := range []string{"dividend_carry", "cb_refix"} {
		desc, _ := lookupStrategyByCLIKey(name)
		v, err := court.Judge(context.Background(), wp9CourtRequest(t, fac, "dev", desc))
		if err != nil {
			t.Fatal(err)
		}
		if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
			t.Fatalf("%s failed P1/P2: %+v", name, v.Propositions)
		}
	}
}

func TestWave6SeriesCSVMergeAndFlowSmartMoneyP1P2(t *testing.T) {
	t.Parallel()
	csvData := "date,series,symbol,unit,value,available_ts,revision_id\n" +
		"2026-01-02,FLOW_FOREIGN_NET_KRW,005930,KRW,10000000000,2026-01-02T15:30:00+09:00,eod\n" +
		"2026-01-02,FLOW_PENSION_NET_KRW,005930,KRW,5000000000,2026-01-02T15:30:00+09:00,eod\n" +
		"2026-01-05,FLOW_FOREIGN_NET_KRW,005930,KRW,12000000000,2026-01-05T15:30:00+09:00,eod\n" +
		"2026-01-05,FLOW_PENSION_NET_KRW,005930,KRW,4000000000,2026-01-05T15:30:00+09:00,eod\n" +
		"2026-01-06,FLOW_FOREIGN_NET_KRW,005930,KRW,15000000000,2026-01-06T15:30:00+09:00,eod\n" +
		"2026-01-06,FLOW_PENSION_NET_KRW,005930,KRW,6000000000,2026-01-06T15:30:00+09:00,eod\n" +
		"2026-01-07,FLOW_FOREIGN_NET_KRW,005930,KRW,-8000000000,2026-01-07T15:30:00+09:00,eod\n" +
		"2026-01-07,FLOW_PENSION_NET_KRW,005930,KRW,-3000000000,2026-01-07T15:30:00+09:00,eod\n" +
		"2026-01-08,FLOW_FOREIGN_NET_KRW,005930,KRW,-9000000000,2026-01-08T15:30:00+09:00,eod\n" +
		"2026-01-08,FLOW_PENSION_NET_KRW,005930,KRW,-4000000000,2026-01-08T15:30:00+09:00,eod\n"
	recs, err := series.ParseCSV(strings.NewReader(csvData))
	if err != nil {
		t.Fatal(err)
	}
	dates := wp9Sessions(timeline.MakeDate(2026, time.January, 2), 6)
	var w wp9Facts
	for i, d := range dates {
		px := int64(70_000 + i*500)
		prev := int64(70_000 + max(0, i-1)*500)
		w.bar(d, "005930", spec.MarketEquity, prev, px, prev, true)
	}
	for _, sr := range recs {
		w.seriesSym(sr.Date, sr.AvailableTs, sr.Series, sr.Symbol, sr.Unit, sr.Value)
	}
	desc, _ := lookupStrategyByCLIKey("flow_smart_money")
	_, fac := w.memoryFactory()
	v, err := court.Judge(context.Background(), wp9CourtRequest(t, fac, "dev", desc))
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
		t.Fatalf("flow_smart_money failed P1/P2: %+v", v.Propositions)
	}
}

func TestWave9LongShortPairCourtP1P2(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2026, time.January, 2), 35)
	var w wp9Facts
	for i, d := range dates {
		aPx := int64(50_000 + i*1_000)
		aPrev := int64(50_000 + max(0, i-1)*1_000)
		bPx := int64(50_000 - i*500)
		bPrev := int64(50_000 - max(0, i-1)*500)
		w.bar(d, "005930", spec.MarketEquity, aPrev, aPx, aPrev, true)
		w.bar(d, "000660", spec.MarketEquity, bPrev, bPx, bPrev, true)
	}
	desc, _ := lookupStrategyByCLIKey("long_short_pair")
	_, fac := w.memoryFactory()
	v, err := court.Judge(context.Background(), wp9CourtRequest(t, fac, "dev", desc))
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
		t.Fatalf("long_short_pair failed P1/P2: %+v", v.Propositions)
	}
	_, tel := wp9Run(t, &w, desc.Factory())
	hasShortFill := false
	for _, f := range tel.Fills {
		if f.Side == spec.SideSell && f.Symbol == "000660" {
			hasShortFill = true
			break
		}
	}
	if !hasShortFill {
		t.Fatalf("expected short leg fill for 000660, got %+v", tel.Fills)
	}
}

func TestWave10SpecialCACourtP1P2(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2026, time.May, 4), 6)
	d0, d1, d2, d3, d4, d5 := dates[0], dates[1], dates[2], dates[3], dates[4], dates[5]
	var w wp9Facts
	w.flatBars([]timeline.Date{d0, d1}, "005930", spec.MarketEquity, 50_000)
	for _, d := range []timeline.Date{d2, d3, d4, d5} {
		w.bar(d, "005930", spec.MarketEquity, 50_000, 50_000, 50_000, true)
		w.bar(d, "00593S", spec.MarketEquity, 50_000, 50_000, 50_000, true)
	}
	kParent := w.internKRX("005930", spec.MarketEquity)
	w.facts = append(w.facts,
		timeline.NewCorpActionFact(w.nextTS(int64(d2.KSTMarketOpenMicros()), int64(d2.KSTMarketOpenMicros())), kParent, timeline.CorpActionPayload{
			Kind: timeline.CorpActionSpinoff, Num: 1, Den: 2, EntitlementInstrumentID: "KRX:equity:00593S",
		}),
		timeline.NewCorpActionFact(w.nextTS(int64(d3.KSTMarketOpenMicros()), int64(d3.KSTMarketOpenMicros())), kParent, timeline.CorpActionPayload{
			Kind: timeline.CorpActionTenderProRata, Num: 1, Den: 2, CashPerShare: wp9Px(60_000), TaxBps: fixed.MustBps(35),
		}),
	)
	_, fac := w.memoryFactory()
	req := wp9CourtRequest(t, fac, "dev", strategyDescriptor{
		StrategyID:  "w10_buy_once",
		AssetClass:  spec.AssetKRXEquity,
		BarInterval: "1d",
		Factory: func() runtime.Strategy {
			return &w10BuyOnceStrat{sym: "005930", qty: wp9Qty(10), date: d0}
		},
	})
	v, err := court.Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
		t.Fatalf("wave10 special_ca failed P1/P2: %+v", v.Propositions)
	}
}

type w10BuyOnceStrat struct {
	sym  string
	qty  fixed.Int128
	date timeline.Date
	done bool
}

func (s *w10BuyOnceStrat) CanonicalSpec() string { return "w10_buy_once(" + s.sym + ")" }
func (s *w10BuyOnceStrat) Ready() bool           { return true }
func (s *w10BuyOnceStrat) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *w10BuyOnceStrat) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *w10BuyOnceStrat) Snapshot() ([]byte, error) { return nil, nil }
func (s *w10BuyOnceStrat) Restore([]byte) error      { return nil }
func (s *w10BuyOnceStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	if s.done || timeline.DateFromKSTMicros(timeline.UtcMicros(availUs)) != s.date {
		return nil, nil
	}
	id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: s.sym}
	s.done = true
	return []runtime.Intent{buildIntent(intentBuildReq{
		id: id, realm: realmForInstrument(view, id), side: spec.SideBuy,
		orderType: spec.OrderMarket, tif: spec.TIFDay, qty: s.qty, intentID: "b1",
	})}, nil
}

func TestCollectAndReconcileAcceptMarketKRXETF(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"069500:etf", "069500:ETF"} {
		sym, board, err := parseSymbolToken(raw, "")
		if err != nil || sym != "069500" || board != spec.BoardETF {
			t.Fatalf("parseSymbolToken(%q) = (%s, %s, %v), want (069500, ETF, nil)", raw, sym, board, err)
		}
	}
	dt := timeline.MakeDate(2024, time.December, 27)
	bars, _, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol:   "069500",
		board:    spec.BoardETF,
		fromDate: dt,
		toDate:   dt,
		kisDualBars: []kis.DualDailyBar{{
			Bar: timeline.BarPayload{
				Symbol: "069500", Date: dt,
				Open: wp9Px(35000), High: wp9Px(35200), Low: wp9Px(34900), Close: wp9Px(35100),
				Volume: wp9Qty(120000), Flags: timeline.FactFlagBarVerifiedRaw,
			},
			AdjClose: wp9Px(35100),
		}},
	})
	if err != nil || len(bars) != 1 || bars[0].Flags&timeline.FactFlagBarVerifiedRaw == 0 {
		t.Fatalf("expected reconciled verified ETF bar, got len=%d err=%v bars=%+v", len(bars), err, bars)
	}
}

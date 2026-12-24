package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/series"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWave3IntegerMathHelpers(t *testing.T) {
	t.Parallel()
	if got := isqrtUint64(0); got != 0 {
		t.Fatalf("isqrtUint64(0) = %d", got)
	}
	if got := isqrtUint64(144); got != 12 {
		t.Fatalf("isqrtUint64(144) = %d", got)
	}
	p1, _ := fixed.PriceFromInt(10_000)
	p2, _ := fixed.PriceFromInt(10_500)
	if r, ok := clampedReturnBps(p2, p1); !ok || r != 500 {
		t.Fatalf("clampedReturnBps(10500,10000) = (%d,%v)", r, ok)
	}
	pTiny, _ := fixed.NewPrice(1)
	pHuge, _ := fixed.PriceFromInt(1_000_000)
	if r, ok := clampedReturnBps(pHuge, pTiny); !ok || r != maxAbsReturnBps {
		t.Fatalf("expected clamp to %d, got (%d,%v)", maxAbsReturnBps, r, ok)
	}
	if v, ok := rescaleMetricToExp(1455, 0, -2); !ok || v != 145500 {
		t.Fatalf("rescaleMetricToExp(1455,0,-2) = (%d,%v)", v, ok)
	}
	if v, ok := rescaleMetricToExp(14550, -1, -2); !ok || v != 145500 {
		t.Fatalf("rescaleMetricToExp(14550,-1,-2) = (%d,%v)", v, ok)
	}
	if v, ok := rescaleMetricToExp(145512, -2, 0); !ok || v != 1455 {
		t.Fatalf("rescaleMetricToExp(145512,-2,0) = (%d,%v)", v, ok)
	}
}

func makeWave3ETFStream(t *testing.T, n int) *timeline.Stream {
	t.Helper()
	d := timeline.MakeDate(2024, time.January, 2)
	var facts []timeline.Fact
	seq := uint64(1)
	prevA, prevB := int64(30_000), int64(50_000)
	for i := 0; i < n; i++ {
		if i > 0 {
			d = instrument.AddKRXTradingDays(d, 1)
		}
		curA := prevA + 150
		if i%5 == 2 {
			curA = prevA - 50
		}
		curB := prevB + 50
		if i%4 == 1 {
			curB = prevB - 20
		}
		ts := d.KSTMarketCloseMicros()
		mk := func(sym string, cur, prev int64) timeline.Fact {
			pC, _ := fixed.PriceFromInt(cur)
			pP, _ := fixed.PriceFromInt(prev)
			lo := min(cur, prev) - 50
			hi := max(cur, prev) + 50
			pL, _ := fixed.PriceFromInt(lo)
			pH, _ := fixed.PriceFromInt(hi)
			vol, _ := fixed.QtyFromInt(100_000)
			f := timeline.Fact{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(ts), Available: timeline.NewAvailableTs(ts)},
				Seq:    seq,
				Symbol: sym,
				Kind:   timeline.FactBar,
				Payload: pit.MarketBar{
					Date: d, Symbol: sym, Market: instrument.MarketKRXETF,
					RawOpen: pP, RawHigh: pH, RawLow: pL, RawClose: pC, PrevClose: pP,
					Volume: vol, VerifiedRaw: true,
				},
			}
			seq++
			return f
		}
		facts = append(facts, mk("069500", curA, prevA))
		facts = append(facts, mk("148070", curB, prevB))
		vkVal := int64(1800)
		fxVal := int64(133000)
		if i >= n/2 {
			vkVal = 2900
			fxVal = 147000
		}
		facts = append(facts, timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(ts), Available: timeline.NewAvailableTs(ts)},
			Seq:    seq,
			Symbol: "",
			Kind:   timeline.FactSeries,
			Payload: pit.SeriesRecord{
				Date: d, Series: "VKOSPI", Symbol: "", Unit: pit.UnitIndex,
				Value: vkVal, ScaleExp: -2, RevisionID: "eod", AvailableTs: timeline.NewAvailableTs(ts),
			},
		})
		seq++
		facts = append(facts, timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(ts), Available: timeline.NewAvailableTs(ts)},
			Seq:    seq,
			Symbol: "",
			Kind:   timeline.FactSeries,
			Payload: pit.SeriesRecord{
				Date: d, Series: "USDKRW", Symbol: "", Unit: pit.UnitIndex,
				Value: fxVal, ScaleExp: -2, RevisionID: "eod", AvailableTs: timeline.NewAvailableTs(ts),
			},
		})
		seq++
		facts = append(facts, timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(ts), Available: timeline.NewAvailableTs(ts)},
			Seq:    seq,
			Symbol: "",
			Kind:   timeline.FactSeries,
			Payload: pit.SeriesRecord{
				Date: d, Series: "KR_3Y_YIELD", Symbol: "", Unit: pit.UnitBps,
				Value: 350, ScaleExp: 0, RevisionID: "eod", AvailableTs: timeline.NewAvailableTs(ts),
			},
		})
		seq++
		prevA, prevB = curA, curB
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func TestWave3AllStrategiesPassP1AndP2WithETFZeroSellTax(t *testing.T) {
	t.Parallel()
	stream := makeWave3ETFStream(t, 40)
	initCash, _ := fixed.CashFromInt(50_000_000)
	cfg := engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	}
	names := []string{"etf_cta", "etf_risk_parity", "regime_switch", "residual_mom"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			factory, err := resolveStrategyFactory(name)
			if err != nil {
				t.Fatal(err)
			}
			v, err := court.Judge(court.TrialRequest{
				HypothesisID:      "wave3_" + name,
				PreregSHA256:      "sha_w3_" + name,
				CumulativeTrialsM: 1,
				Stream:            stream,
				StrategyFactory:   factory,
				Config:            cfg,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !v.Propositions[0].Passed {
				t.Fatalf("%s failed P1:\n%s", name, court.FormatVerdict(v))
			}
			if !v.Propositions[1].Passed {
				t.Fatalf("%s failed P2:\n%s", name, court.FormatVerdict(v))
			}
			res, err := engine.Run(stream, factory(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Fills) == 0 {
				t.Fatalf("%s produced zero fills", name)
			}
			for _, f := range res.Fills {
				if f.Tax.Ticks() != 0 {
					t.Fatalf("%s ETF fill had non-zero tax: %+v", name, f)
				}
			}
		})
	}
}

func TestWave4StreamRoundTripAndBuybackCliffP1P2(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2026, time.April, 1)
	d2 := timeline.MakeDate(2026, time.April, 2)
	d3 := timeline.MakeDate(2026, time.April, 3)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	av1 := timeline.NewAvailableTs(d1.KSTMarketCloseMicros())
	av2 := timeline.NewAvailableTs(d2.KSTMarketCloseMicros())
	av3 := timeline.NewAvailableTs(d3.KSTMarketCloseMicros())

	records := []streamjsonl.Record{
		{Kind: "bar", Date: d1, EventTs: timeline.NewEventTs(av1.Micros()), AvailableTs: av1, ReceivedTs: timeline.NewReceivedTs(av1.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Bar: &streamjsonl.Bar{RawOpen: p(70_000), RawHigh: p(71_000), RawLow: p(69_500), RawClose: p(70_500), PrevClose: p(70_000), Volume: q(100_000), VerifiedRaw: true}},
		{Kind: "bar", Date: d2, EventTs: timeline.NewEventTs(av2.Micros()), AvailableTs: av2, ReceivedTs: timeline.NewReceivedTs(av2.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Bar: &streamjsonl.Bar{RawOpen: p(70_500), RawHigh: p(72_000), RawLow: p(70_000), RawClose: p(71_500), PrevClose: p(70_500), Volume: q(100_000), VerifiedRaw: true}},
		{Kind: "bar", Date: d3, EventTs: timeline.NewEventTs(av3.Micros()), AvailableTs: av3, ReceivedTs: timeline.NewReceivedTs(av3.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Bar: &streamjsonl.Bar{RawOpen: p(71_500), RawHigh: p(72_500), RawLow: p(71_000), RawClose: p(72_000), PrevClose: p(71_500), Volume: q(100_000), VerifiedRaw: true}},
		{Kind: "disclosure", Date: d1, EventTs: timeline.NewEventTs(av1.Micros()), AvailableTs: av1, ReceivedTs: timeline.NewReceivedTs(av1.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Disclosure: &streamjsonl.Disclosure{Family: event.FamilyBuyback, RceptNo: "20260401000001", ReportName: "주식소각결정(자기주식)", PlainText: "소각할 주식수 500,000주 소각예정금액 350억원 소각예정일 2026-04-15"}},
		{Kind: "disclosure", Date: d2, EventTs: timeline.NewEventTs(av2.Micros()), AvailableTs: av2, ReceivedTs: timeline.NewReceivedTs(av2.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Disclosure: &streamjsonl.Disclosure{Family: event.FamilyContract, RceptNo: "20260402000002", ReportName: "단일판매ㆍ공급계약체결", PlainText: "계약금액 1,000억원 최근매출액 5,000억원 매출액대비 20%"}},
		{Kind: "disclosure", Date: d2, EventTs: timeline.NewEventTs(av2.Micros()), AvailableTs: av2, ReceivedTs: timeline.NewReceivedTs(av2.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Disclosure: &streamjsonl.Disclosure{Family: event.FamilyOwnership, RceptNo: "20260402000003", ReportName: "주식등의대량보유상황보고서", PlainText: "보고자: 펀드A 보유목적: 경영권 영향 장내매수 10,000주"}},
		{Kind: "disclosure", Date: d3, EventTs: timeline.NewEventTs(av3.Micros()), AvailableTs: av3, ReceivedTs: timeline.NewReceivedTs(av3.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Disclosure: &streamjsonl.Disclosure{Family: event.FamilyBuyback, RceptNo: "20260403000004", ReportName: "주요사항보고서(자기주식처분결정)", PlainText: "처분예정주식수 200,000주 처분예정금액 140억원 교환사채 발행"}},
	}
	outPath := filepath.Join(t.TempDir(), "w4.jsonl")
	if err := WriteStreamJSONL(outPath, records); err != nil {
		t.Fatal(err)
	}
	stream, _, err := LoadStreamJSONL(outPath)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := resolveStrategyFactory("buyback_cliff")
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(50_000_000)
	v, err := court.Judge(court.TrialRequest{
		HypothesisID: "wave4_buyback_cliff", PreregSHA256: "sha_w4", CumulativeTrialsM: 1,
		Stream: stream, StrategyFactory: factory,
		Config: engine.RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1, HoldoutStart: timeline.MakeDate(2027, time.January, 1)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
		t.Fatalf("buyback_cliff failed P1/P2:\n%s", court.FormatVerdict(v))
	}
}

func TestWave5DividendCarryAndCBRefixP1P2(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2026, time.March, 16)
	d2 := timeline.MakeDate(2026, time.March, 17)
	d3 := timeline.MakeDate(2026, time.March, 18)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	av1 := timeline.NewAvailableTs(d1.KSTMarketCloseMicros())
	av2 := timeline.NewAvailableTs(d2.KSTMarketCloseMicros())
	av3 := timeline.NewAvailableTs(d3.KSTMarketCloseMicros())

	records := []streamjsonl.Record{
		{Kind: "bar", Date: d1, EventTs: timeline.NewEventTs(av1.Micros()), AvailableTs: av1, ReceivedTs: timeline.NewReceivedTs(av1.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Bar: &streamjsonl.Bar{RawOpen: p(20_000), RawHigh: p(20_500), RawLow: p(19_800), RawClose: p(20_000), PrevClose: p(20_000), Volume: q(100_000), VerifiedRaw: true}},
		{Kind: "bar", Date: d2, EventTs: timeline.NewEventTs(av2.Micros()), AvailableTs: av2, ReceivedTs: timeline.NewReceivedTs(av2.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Bar: &streamjsonl.Bar{RawOpen: p(20_000), RawHigh: p(20_600), RawLow: p(19_900), RawClose: p(20_400), PrevClose: p(20_000), Volume: q(100_000), VerifiedRaw: true}},
		{Kind: "bar", Date: d3, EventTs: timeline.NewEventTs(av3.Micros()), AvailableTs: av3, ReceivedTs: timeline.NewReceivedTs(av3.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Bar: &streamjsonl.Bar{RawOpen: p(20_400), RawHigh: p(20_800), RawLow: p(20_200), RawClose: p(20_600), PrevClose: p(20_400), Volume: q(100_000), VerifiedRaw: true}},
		{Kind: "disclosure", Date: d1, EventTs: timeline.NewEventTs(av1.Micros()), AvailableTs: av1, ReceivedTs: timeline.NewReceivedTs(av1.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Disclosure: &streamjsonl.Disclosure{Family: event.FamilyGovernance, RceptNo: "20260316000001", ReportName: "현금ㆍ현물배당결정", PlainText: "1주당 배당금 1,000원 배당기준일 2026-03-27"}},
		{Kind: "disclosure", Date: d1, EventTs: timeline.NewEventTs(av1.Micros()), AvailableTs: av1, ReceivedTs: timeline.NewReceivedTs(av1.Micros()), Symbol: "005930", Market: "KRX_KOSPI", Disclosure: &streamjsonl.Disclosure{Family: event.FamilyMezzanine, RceptNo: "20260316000002", ReportName: "전환가액의조정(전환사채)", PlainText: "조정전 전환가액 10,000원 조정후 전환가액 7,000원 최저조정가액비율 70% 전환가능주식수 100,000주"}},
	}
	outPath := filepath.Join(t.TempDir(), "w5.jsonl")
	if err := WriteStreamJSONL(outPath, records); err != nil {
		t.Fatal(err)
	}
	stream, _, err := LoadStreamJSONL(outPath)
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(50_000_000)
	for _, name := range []string{"dividend_carry", "cb_refix"} {
		factory, err := resolveStrategyFactory(name)
		if err != nil {
			t.Fatal(err)
		}
		v, err := court.Judge(court.TrialRequest{
			HypothesisID: "wave5_" + name, PreregSHA256: "sha_w5_" + name, CumulativeTrialsM: 1,
			Stream: stream, StrategyFactory: factory,
			Config: engine.RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1, HoldoutStart: timeline.MakeDate(2027, time.January, 1)},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
			t.Fatalf("%s failed P1/P2:\n%s", name, court.FormatVerdict(v))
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
	dates := []timeline.Date{
		timeline.MakeDate(2026, time.January, 2),
		timeline.MakeDate(2026, time.January, 5),
		timeline.MakeDate(2026, time.January, 6),
		timeline.MakeDate(2026, time.January, 7),
		timeline.MakeDate(2026, time.January, 8),
		timeline.MakeDate(2026, time.January, 9),
	}
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	var sRecs []streamjsonl.Record
	for i, d := range dates {
		px := int64(70_000 + i*500)
		prev := int64(70_000 + max(0, i-1)*500)
		av := timeline.NewAvailableTs(d.KSTMarketCloseMicros())
		sRecs = append(sRecs, streamjsonl.Record{
			Kind: "bar", Date: d, EventTs: timeline.NewEventTs(av.Micros()), AvailableTs: av, ReceivedTs: timeline.NewReceivedTs(av.Micros()),
			Symbol: "005930", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(prev), RawHigh: p(px + 500), RawLow: p(prev - 500), RawClose: p(px), PrevClose: p(prev), Volume: q(100_000), VerifiedRaw: true},
		})
	}
	for _, sr := range recs {
		ev := sr.Date.KSTDayStartMicros()
		sRecs = append(sRecs, streamjsonl.Record{
			Kind: "series", Date: sr.Date, EventTs: timeline.NewEventTs(ev), AvailableTs: sr.AvailableTs, ReceivedTs: timeline.NewReceivedTs(sr.AvailableTs.Micros()),
			Symbol: sr.Symbol, Series: &streamjsonl.Series{Series: sr.Series, Unit: sr.Unit, Value: sr.Value, ScaleExp: sr.ScaleExp, RevisionID: sr.RevisionID},
		})
	}
	outPath := filepath.Join(t.TempDir(), "w6.jsonl")
	if err := WriteStreamJSONL(outPath, sRecs); err != nil {
		t.Fatal(err)
	}
	stream, _, err := LoadStreamJSONL(outPath)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := resolveStrategyFactory("flow_smart_money")
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(50_000_000)
	v, err := court.Judge(court.TrialRequest{
		HypothesisID: "wave6_flow_smart_money", PreregSHA256: "sha_w6", CumulativeTrialsM: 1,
		Stream: stream, StrategyFactory: factory,
		Config: engine.RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1, HoldoutStart: timeline.MakeDate(2027, time.January, 1)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
		t.Fatalf("flow_smart_money failed P1/P2:\n%s", court.FormatVerdict(v))
	}
}

func TestWave9LongShortPairCourtP1P2(t *testing.T) {
	t.Parallel()
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	start := timeline.MakeDate(2026, time.January, 2)
	var facts []timeline.Fact
	d := start
	for i := 0; i < 35; i++ {
		if i > 0 {
			d = instrument.AddKRXTradingDays(d, 1)
		}
		av := d.KSTMarketCloseMicros()
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(av),
			Available: timeline.NewAvailableTs(av),
			Received:  timeline.NewReceivedTs(av),
		}
		aPx := int64(50_000 + i*1_000)
		aPrev := int64(50_000 + max(0, i-1)*1_000)
		bPx := int64(50_000 - i*500)
		bPrev := int64(50_000 - max(0, i-1)*500)
		bOpen := bPrev
		facts = append(facts,
			timeline.Fact{
				Kind:   timeline.FactBar,
				Symbol: "005930",
				TS:     ts,
				Payload: pit.MarketBar{
					Symbol: "005930", Market: instrument.MarketKRXKOSPI, Date: d,
					RawOpen: p(aPrev), RawHigh: p(max(aPrev, aPx) + 500), RawLow: p(min(aPrev, aPx) - 500), RawClose: p(aPx), PrevClose: p(aPrev),
					Volume: q(1_000_000), VerifiedRaw: true,
				},
			},
			timeline.Fact{
				Kind:   timeline.FactBar,
				Symbol: "000660",
				TS:     ts,
				Payload: pit.MarketBar{
					Symbol: "000660", Market: instrument.MarketKRXKOSPI, Date: d,
					RawOpen: p(bOpen), RawHigh: p(max(bOpen, bPx) + 500), RawLow: p(min(bOpen, bPx) - 500), RawClose: p(bPx), PrevClose: p(bPrev),
					Volume: q(1_000_000), VerifiedRaw: true,
				},
			},
		)
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := resolveStrategyFactory("long_short_pair")
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(50_000_000)
	cfg := engine.RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars:       1,
		AllowShort:          true,
		ShortCollateralBps:  fixed.NewBps(10_500),
		DefaultBorrowFeeBps: fixed.NewBps(300),
		ShortMaturityDays:   90,
		HoldoutStart:        timeline.MakeDate(2027, time.January, 1),
	}
	v, err := court.Judge(court.TrialRequest{
		HypothesisID: "wave9_long_short_pair", PreregSHA256: "sha_w9", CumulativeTrialsM: 1,
		Stream: stream, StrategyFactory: factory, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
		t.Fatalf("long_short_pair failed P1/P2:\n%s", court.FormatVerdict(v))
	}
	res, err := engine.Run(stream, factory(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	hasShortFill := false
	for _, f := range res.Fills {
		if f.AllowShort && f.LocateID == "NSDS-PAIR" {
			hasShortFill = true
			break
		}
	}
	if !hasShortFill {
		t.Fatalf("expected short leg fill with LocateID=NSDS-PAIR, got %+v", res.Fills)
	}
}

func TestWave10SpecialCAJSONLAndAllocatorCourtP1P2(t *testing.T) {
	t.Parallel()
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	d0 := timeline.MakeDate(2026, time.May, 4)
	d1 := timeline.MakeDate(2026, time.May, 5)
	d2 := timeline.MakeDate(2026, time.May, 6)
	d3 := timeline.MakeDate(2026, time.May, 7)
	d4 := timeline.MakeDate(2026, time.May, 8)
	d5 := timeline.MakeDate(2026, time.May, 11)

	sRecs := []streamjsonl.Record{
		{
			Kind: "bar", Date: d0, Symbol: "005930", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: "bar", Date: d1, Symbol: "005930", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: "corp_action", Date: d2, Symbol: "005930", Market: "KRX_KOSPI",
			CorpAction: &streamjsonl.CorpAction{ActionKind: "SPIN_OFF", Num: 1, Den: 2, EntitlementSymbol: "00593S"},
		},
		{
			Kind: "corp_action", Date: d3, Symbol: "005930", Market: "KRX_KOSPI",
			CorpAction: &streamjsonl.CorpAction{ActionKind: "TENDER_PRO_RATA", Num: 1, Den: 2, CashPerShare: p(60_000), TaxBps: fixed.NewBps(35)},
		},
		{
			Kind: "corp_action", Date: d4, Symbol: "005930", Market: "KRX_KOSPI",
			CorpAction: &streamjsonl.CorpAction{ActionKind: "APPRAISAL_LOCK", Num: 1, Den: 1},
		},
		{
			Kind: "corp_action", Date: d5, Symbol: "005930", Market: "KRX_KOSPI",
			CorpAction: &streamjsonl.CorpAction{ActionKind: "APPRAISAL_SETTLE", CashPerShare: p(58_000), TaxBps: fixed.NewBps(35)},
		},
		{
			Kind: "bar", Date: d2, Symbol: "005930", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: "bar", Date: d2, Symbol: "00593S", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: "bar", Date: d3, Symbol: "005930", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: "bar", Date: d3, Symbol: "00593S", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: "bar", Date: d4, Symbol: "005930", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: "bar", Date: d4, Symbol: "00593S", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: "bar", Date: d5, Symbol: "005930", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
		{
			Kind: "bar", Date: d5, Symbol: "00593S", Market: "KRX_KOSPI",
			Bar: &streamjsonl.Bar{RawOpen: p(50_000), RawHigh: p(51_000), RawLow: p(49_000), RawClose: p(50_000), PrevClose: p(50_000), Volume: q(1_000_000), VerifiedRaw: true},
		},
	}
	outPath := filepath.Join(t.TempDir(), "w10.jsonl")
	if err := WriteStreamJSONL(outPath, sRecs); err != nil {
		t.Fatal(err)
	}
	stream, _, err := LoadStreamJSONL(outPath)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := engine.AllocatorFactory(engine.AllocatorConfig{
		Name:           "w10_alloc",
		MaxDrawdownBps: fixed.NewBps(2000),
		Sleeves: []engine.SleeveSpec{
			{
				Name:      "entry",
				WeightBps: fixed.NewBps(5000),
				Factory: func() engine.Strategy {
					return &w10BuyOnceStrat{sym: "005930", qty: q(10), date: d0}
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	v, err := court.Judge(court.TrialRequest{
		HypothesisID: "wave10_special_ca_alloc", PreregSHA256: "sha_w10", CumulativeTrialsM: 1,
		Stream: stream, StrategyFactory: factory,
		Config: engine.RunConfig{
			Mode:          execution.ModeBacktest,
			InitialCash:   initCash,
			Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
			FillDelayBars: 1,
			HoldoutStart:  timeline.MakeDate(2027, time.January, 1),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
		t.Fatalf("wave10 allocator+special_ca failed P1/P2:\n%s", court.FormatVerdict(v))
	}
}

type w10BuyOnceStrat struct {
	sym  string
	qty  fixed.Qty
	date timeline.Date
	done bool
}

func (s *w10BuyOnceStrat) Name() string { return "w10_buy_once" }
func (s *w10BuyOnceStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.done || ctx.Date() != s.date {
		return nil, nil
	}
	s.done = true
	return []execution.OrderRequest{{
		ClientOrderID: "b1", Symbol: s.sym, Market: instrument.MarketKRXKOSPI,
		Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: s.qty, Date: s.date,
	}}, nil
}

func TestCollectAndReconcileAcceptMarketKRXETF(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"KRX_ETF", "ETF", "etf"} {
		mkt, err := parseCollectKRXMarket(raw)
		if err != nil || mkt != instrument.MarketKRXETF {
			t.Fatalf("parseCollectKRXMarket(%q) = (%v, %v), want MarketKRXETF", raw, mkt, err)
		}
	}
	dt := timeline.MakeDate(2024, time.December, 27)
	pxOpen, _ := fixed.PriceFromInt(35000)
	pxHigh, _ := fixed.PriceFromInt(35200)
	pxLow, _ := fixed.PriceFromInt(34900)
	pxClose, _ := fixed.PriceFromInt(35100)
	vol, _ := fixed.QtyFromInt(120000)
	bars, _, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol:   "069500",
		market:   instrument.MarketKRXETF,
		fromDate: dt,
		toDate:   dt,
		kisDualBars: []kis.DualDailyBar{{
			Bar: pit.MarketBar{
				Date:        dt,
				Symbol:      "069500",
				Market:      instrument.MarketKRXETF,
				RawOpen:     pxOpen,
				RawHigh:     pxHigh,
				RawLow:      pxLow,
				RawClose:    pxClose,
				Volume:      vol,
				VerifiedRaw: true,
			},
			AdjClose: pxClose,
		}},
		delist: DelistInfo{},
	})
	if err != nil || len(bars) != 1 || bars[0].Market != instrument.MarketKRXETF || !bars[0].VerifiedRaw {
		t.Fatalf("expected reconciled verified MarketKRXETF bar, got len=%d err=%v bars=%+v", len(bars), err, bars)
	}
}

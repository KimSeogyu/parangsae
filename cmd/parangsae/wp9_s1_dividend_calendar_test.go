package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP9DividendCarryHolidayRecordDateExitsOnExDateAndSkipsLastCumEntry(t *testing.T) {
	t.Parallel()
	record := timeline.MakeDate(2024, time.December, 31)
	exDate := timeline.MakeDate(2024, time.December, 27)
	lastCum := timeline.MakeDate(2024, time.December, 26)
	if instrument.IsKRXTradingDay(record) {
		t.Fatalf("fixture premise: %s must be a KRX holiday", record.ISO())
	}
	dates := wp9Sessions(timeline.MakeDate(2024, time.December, 2), 30)
	var w wp9Facts
	for _, sym := range []string{"005930", "000660"} {
		prev := int64(15_000)
		for _, d := range dates {
			px := prev
			if d == exDate {
				px = prev - 750
			}
			w.bar(d, sym, instrument.MarketKRXKOSPI, px, px, prev, true)
			prev = px
		}
		w.cashDividend(exDate, sym, instrument.MarketKRXKOSPI, 750)
	}
	early := timeline.MakeDate(2024, time.December, 16)
	w.disclosure(early.KSTMarketCloseMicros(), "005930", "20241216000001", "",
		governance.Doc{RceptNo: "20241216000001", RceptDate: early, StockCode: "005930", Kind: governance.EventDividend, RecordDate: record, DPS: 750})
	w.disclosure(lastCum.KSTMarketCloseMicros(), "000660", "20241226000002", "",
		governance.Doc{RceptNo: "20241226000002", RceptDate: lastCum, StockCode: "000660", Kind: governance.EventDividend, RecordDate: record, DPS: 750})

	res, err := engine.Run(w.stream(t), &dividendCarryStrat{minYieldBps: 400, entryLeadDays: 10}, wp9CourtConfig(instrument.MarketKRXKOSPI))
	if err != nil {
		t.Fatal(err)
	}
	buys := wp9FillDates(res, "005930", ledger.SideBuy)
	sells := wp9FillDates(res, "005930", ledger.SideSell)
	if len(buys) != 1 || !buys[0].Before(exDate) {
		t.Fatalf("005930 must be bought once before ex-date %s: buys=%v", exDate.ISO(), wp9ISO(buys))
	}
	if len(sells) != 1 || sells[0] != exDate {
		t.Fatalf("record date %s is a holiday: last cum date is %s, so the exit must fill at the ex-date %s open, got sells=%v", record.ISO(), lastCum.ISO(), exDate.ISO(), wp9ISO(sells))
	}
	if late := wp9FillDates(res, "000660", ledger.SideBuy); len(late) != 0 {
		t.Fatalf("a dividend filing seen on the last cum date %s can only fill on the ex-date %s without entitlement, got buys=%v", lastCum.ISO(), exDate.ISO(), wp9ISO(late))
	}
	if res.FinalLedger.DividendsEarned.Ticks() <= 0 {
		t.Fatalf("held through the last cum date, the position must accrue the ex-date dividend")
	}
}

func TestWP9DividendCarryTradingDayRecordDateKeepsTwoSessionCumBoundary(t *testing.T) {
	t.Parallel()
	record := timeline.MakeDate(2024, time.April, 1)
	exDate := timeline.MakeDate(2024, time.March, 29)
	dates := wp9Sessions(timeline.MakeDate(2024, time.March, 4), 30)
	var w wp9Facts
	prev := int64(15_000)
	for _, d := range dates {
		px := prev
		if d == exDate {
			px = prev - 750
		}
		w.bar(d, "005930", instrument.MarketKRXKOSPI, px, px, prev, true)
		prev = px
	}
	w.cashDividend(exDate, "005930", instrument.MarketKRXKOSPI, 750)
	filed := timeline.MakeDate(2024, time.March, 18)
	w.disclosure(filed.KSTMarketCloseMicros(), "005930", "20240318000001", "",
		governance.Doc{RceptNo: "20240318000001", RceptDate: filed, StockCode: "005930", Kind: governance.EventDividend, RecordDate: record, DPS: 750})
	res, err := engine.Run(w.stream(t), &dividendCarryStrat{minYieldBps: 400, entryLeadDays: 10}, wp9CourtConfig(instrument.MarketKRXKOSPI))
	if err != nil {
		t.Fatal(err)
	}
	sells := wp9FillDates(res, "005930", ledger.SideSell)
	if len(sells) != 1 || sells[0] != exDate {
		t.Fatalf("trading-day record date %s: exit must fill at the ex-date %s open, got sells=%v", record.ISO(), exDate.ISO(), wp9ISO(sells))
	}
	if res.FinalLedger.DividendsEarned.Ticks() <= 0 {
		t.Fatalf("held through the last cum date, the position must accrue the ex-date dividend")
	}
}

func TestWP9DividendCarryPreOpenStepOnLastCumDateKeepsPositionThroughClose(t *testing.T) {
	t.Parallel()
	record := timeline.MakeDate(2024, time.April, 1)
	exDate := timeline.MakeDate(2024, time.March, 29)
	lastCum := timeline.MakeDate(2024, time.March, 28)
	dates := wp9Sessions(timeline.MakeDate(2024, time.March, 4), 30)
	var w wp9Facts
	prev := int64(15_000)
	for _, d := range dates {
		px := prev
		if d == exDate {
			px = prev - 750
		}
		w.bar(d, "005930", instrument.MarketKRXKOSPI, px, px, prev, true)
		prev = px
	}
	w.cashDividend(exDate, "005930", instrument.MarketKRXKOSPI, 750)
	filed := timeline.MakeDate(2024, time.March, 18)
	w.disclosure(filed.KSTMarketCloseMicros(), "005930", "20240318000001", "",
		governance.Doc{RceptNo: "20240318000001", RceptDate: filed, StockCode: "005930", Kind: governance.EventDividend, RecordDate: record, DPS: 750})
	preOpen := lastCum.KSTMarketOpenMicros() - 3_600_000_000
	w.series(instrument.AddKRXTradingDays(lastCum, -1), preOpen, "USDKRW", pit.UnitIndex, 133000, -2)
	res, err := engine.Run(w.stream(t), &dividendCarryStrat{minYieldBps: 400, entryLeadDays: 10}, wp9CourtConfig(instrument.MarketKRXKOSPI))
	if err != nil {
		t.Fatal(err)
	}
	sells := wp9FillDates(res, "005930", ledger.SideSell)
	if len(sells) != 1 || sells[0] != exDate {
		t.Fatalf("a 08:00 decision on the last cum date %s must not sell at that day's open; the exit belongs to the ex-date %s open, got sells=%v", lastCum.ISO(), exDate.ISO(), wp9ISO(sells))
	}
	if res.FinalLedger.DividendsEarned.Ticks() <= 0 {
		t.Fatalf("held through the last cum date close, the position must accrue the ex-date dividend")
	}
}

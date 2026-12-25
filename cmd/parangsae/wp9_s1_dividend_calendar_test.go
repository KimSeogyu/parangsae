package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP9DividendCarryHolidayRecordDateExitsOnExDateAndSkipsLastCumEntry(t *testing.T) {
	t.Parallel()
	record := timeline.MakeDate(2024, time.December, 31)
	exDate := timeline.MakeDate(2024, time.December, 27)
	lastCum := timeline.MakeDate(2024, time.December, 26)
	if wp9KRXCal().IsTradingDay(record) {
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
			w.bar(d, sym, spec.MarketEquity, px, px, prev, true)
			prev = px
		}
		w.cashDividend(exDate, sym, spec.MarketEquity, 750)
	}
	early := timeline.MakeDate(2024, time.December, 16)
	w.disclosure(int64(early.KSTMarketCloseMicros()), "005930", "20241216000001", "",
		governance.Doc{RceptNo: "20241216000001", RceptDate: early, StockCode: "005930", Kind: governance.EventDividend, RecordDate: record, DPS: 750})
	w.disclosure(int64(lastCum.KSTMarketCloseMicros()), "000660", "20241226000002", "",
		governance.Doc{RceptNo: "20241226000002", RceptDate: lastCum, StockCode: "000660", Kind: governance.EventDividend, RecordDate: record, DPS: 750})

	_, tel := wp9Run(t, &w, newDividendCarryStrat(10))
	buys := wp9FillDates(tel, "005930", spec.SideBuy)
	sells := wp9FillDates(tel, "005930", spec.SideSell)
	if len(buys) != 1 || !buys[0].Before(exDate) {
		t.Fatalf("005930 must be bought once before ex-date %s: buys=%v", exDate.ISO(), wp9ISO(buys))
	}
	if len(sells) != 1 || sells[0] != exDate {
		t.Fatalf("record date %s is a holiday: last cum date is %s, so the exit must fill at the ex-date %s open, got sells=%v", record.ISO(), lastCum.ISO(), exDate.ISO(), wp9ISO(sells))
	}
	if late := wp9FillDates(tel, "000660", spec.SideBuy); len(late) != 0 {
		t.Fatalf("a dividend filing seen on the last cum date %s can only fill on the ex-date %s without entitlement, got buys=%v", lastCum.ISO(), exDate.ISO(), wp9ISO(late))
	}
	if tel.DividendsEarned.Sign() <= 0 {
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
		w.bar(d, "005930", spec.MarketEquity, px, px, prev, true)
		prev = px
	}
	w.cashDividend(exDate, "005930", spec.MarketEquity, 750)
	filed := timeline.MakeDate(2024, time.March, 18)
	w.disclosure(int64(filed.KSTMarketCloseMicros()), "005930", "20240318000001", "",
		governance.Doc{RceptNo: "20240318000001", RceptDate: filed, StockCode: "005930", Kind: governance.EventDividend, RecordDate: record, DPS: 750})
	_, tel := wp9Run(t, &w, newDividendCarryStrat(10))
	sells := wp9FillDates(tel, "005930", spec.SideSell)
	if len(sells) != 1 || sells[0] != exDate {
		t.Fatalf("trading-day record date %s: exit must fill at the ex-date %s open, got sells=%v", record.ISO(), exDate.ISO(), wp9ISO(sells))
	}
	if tel.DividendsEarned.Sign() <= 0 {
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
		w.bar(d, "005930", spec.MarketEquity, px, px, prev, true)
		prev = px
	}
	w.cashDividend(exDate, "005930", spec.MarketEquity, 750)
	filed := timeline.MakeDate(2024, time.March, 18)
	w.disclosure(int64(filed.KSTMarketCloseMicros()), "005930", "20240318000001", "",
		governance.Doc{RceptNo: "20240318000001", RceptDate: filed, StockCode: "005930", Kind: governance.EventDividend, RecordDate: record, DPS: 750})
	preOpen := int64(lastCum.KSTMarketOpenMicros()) - 3_600_000_000
	w.series(wp9KRXCal().AddTradingDays(lastCum, -1), preOpen, "USDKRW", timeline.UnitINDEX, wp9Px(1330))
	_, tel := wp9Run(t, &w, newDividendCarryStrat(10))
	sells := wp9FillDates(tel, "005930", spec.SideSell)
	if len(sells) != 1 || sells[0] != exDate {
		t.Fatalf("a 08:00 decision on the last cum date %s must not sell at that day's open; the exit belongs to the ex-date %s open, got sells=%v", lastCum.ISO(), exDate.ISO(), wp9ISO(sells))
	}
	if tel.DividendsEarned.Sign() <= 0 {
		t.Fatalf("held through the last cum date close, the position must accrue the ex-date dividend")
	}
}

package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp9BuybackAcquire(rcept, sym string, d timeline.Date) buyback.Doc {
	return buyback.Doc{RceptNo: rcept, RceptDate: d, StockCode: sym, Action: buyback.ActionAcquire, Shares: 100_000, AmountKRW: 1_500_000_000}
}

func wp9DownwardRefix(rcept, sym string, d timeline.Date, prev, next int64) mezzanine.Doc {
	return mezzanine.Doc{RceptNo: rcept, RceptDate: d, StockCode: sym, Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix, PrevPrice: prev, ConversionPrice: next, FloorRefixBps: fixed.NewBps(7_000)}
}

func TestWP9EventStrategiesNeverReenterOnFilingThatArrivedWhileHolding(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.March, 4), 80)
	cases := []struct {
		name     string
		strategy engine.Strategy
		first    any
		second   any
	}{
		{"buyback_cliff", &buybackCliffStrat{holdDays: 20}, wp9BuybackAcquire("20240304000001", "005930", dates[0]), wp9BuybackAcquire("20240308000002", "005930", dates[4])},
		{"cb_refix", &cbRefixStrat{holdDays: 20}, wp9DownwardRefix("20240304000003", "005930", dates[0], 20_000, 16_000), wp9DownwardRefix("20240308000004", "005930", dates[4], 16_000, 14_000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var w wp9Facts
			w.flatBars(dates, "005930", instrument.MarketKRXKOSPI, 15_000)
			w.disclosure(dates[0].KSTMarketCloseMicros(), "005930", wp9RceptOf(tc.first), "", tc.first)
			w.disclosure(dates[4].KSTMarketCloseMicros(), "005930", wp9RceptOf(tc.second), "", tc.second)
			res, err := engine.Run(w.stream(t), tc.strategy, wp9CourtConfig(instrument.MarketKRXKOSPI))
			if err != nil {
				t.Fatal(err)
			}
			buys := wp9FillDates(res, "005930", ledger.SideBuy)
			if len(buys) != 1 || buys[0] != dates[1] {
				t.Fatalf("want exactly one buy on %s for the first filing; the %s filing arrived while holding and must not be entered weeks later: buys=%v", dates[1].ISO(), dates[4].ISO(), wp9ISO(buys))
			}
		})
	}
}

func TestWP9EventStrategiesEvaluateFilingOnlyAtFirstDecision(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.May, 2), 30)
	cases := []struct {
		name     string
		strategy engine.Strategy
		doc      any
	}{
		{"buyback_cliff", &buybackCliffStrat{holdDays: 5}, wp9BuybackAcquire("20240502000001", "005930", dates[0])},
		{"cb_refix", &cbRefixStrat{holdDays: 5}, wp9DownwardRefix("20240502000002", "005930", dates[0], 20_000, 16_000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var w wp9Facts
			for i, d := range dates {
				w.bar(d, "005930", instrument.MarketKRXKOSPI, 15_000, 15_000, 15_000, i >= 3)
			}
			w.disclosure(dates[0].KSTMarketCloseMicros(), "005930", wp9RceptOf(tc.doc), "", tc.doc)
			res, err := engine.Run(w.stream(t), tc.strategy, wp9CourtConfig(instrument.MarketKRXKOSPI))
			if err != nil {
				t.Fatal(err)
			}
			if buys := wp9FillDates(res, "005930", ledger.SideBuy); len(buys) != 0 {
				t.Fatalf("filing on %s met an unverified bar at its first decision; a later entry trades stale news: buys=%v", dates[0].ISO(), wp9ISO(buys))
			}
		})
	}
}

func TestWP9NXTPostDisclosureEvaluatesFilingOnlyAtFirstDecision(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.May, 2), 10)
	var w wp9Facts
	w.sessionBar(dates[0], "005930", instrument.MarketKRXKOSPI, instrument.SessionNXTAfter, 50_000, 51_000, 50_000, false)
	for _, d := range dates[1:] {
		w.sessionBar(d, "005930", instrument.MarketKRXKOSPI, instrument.SessionNXTAfter, 51_000, 51_000, 50_000, true)
	}
	w.disclosure(dates[0].KSTMarketCloseMicros(), "005930", "20240502000001", "", wp9BuybackAcquire("20240502000001", "005930", dates[0]))
	res, err := engine.Run(w.stream(t), &nxtPostDisclosureStrat{maxGapBps: 600, holdDays: 5}, wp9CourtConfig(instrument.MarketKRXKOSPI))
	if err != nil {
		t.Fatal(err)
	}
	if buys := wp9FillDates(res, "005930", ledger.SideBuy); len(buys) != 0 {
		t.Fatalf("filing on %s met an unverified NXT bar at its first decision; a later entry trades stale news: buys=%v", dates[0].ISO(), wp9ISO(buys))
	}
}

func TestWP9UnlinkedSameCycleFilingPairEntersOnce(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.December, 19), 40)
	filed := timeline.MakeDate(2024, time.December, 20)
	eod := filed.KSTMarketOpenMicros() + streamjsonl.EOD1800OffsetMicros
	record := timeline.MakeDate(2025, time.January, 31)
	cases := []struct {
		name     string
		strategy engine.Strategy
		original any
		amended  any
	}{
		{"buyback_cliff", &buybackCliffStrat{holdDays: 20}, wp9BuybackAcquire("20241220000536", "006730", filed), wp9BuybackAcquire("20241220000633", "006730", filed)},
		{"cb_refix", &cbRefixStrat{holdDays: 20}, wp9DownwardRefix("20241220000536", "006730", filed, 7_000, 5_600), wp9DownwardRefix("20241220000633", "006730", filed, 7_000, 5_600)},
		{"dividend_carry", &dividendCarryStrat{minYieldBps: 400, entryLeadDays: 30},
			governance.Doc{RceptNo: "20241220000536", RceptDate: filed, StockCode: "006730", Kind: governance.EventDividend, RecordDate: record, DPS: 300},
			governance.Doc{RceptNo: "20241220000633", RceptDate: filed, StockCode: "006730", Kind: governance.EventDividend, RecordDate: record, DPS: 300}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var w wp9Facts
			w.flatBars(dates, "006730", instrument.MarketKRXKOSPI, 5_300)
			w.disclosure(eod, "006730", wp9RceptOf(tc.original), "", tc.original)
			w.disclosure(eod, "006730", wp9RceptOf(tc.amended), "", tc.amended)
			res, err := engine.Run(w.stream(t), tc.strategy, wp9CourtConfig(instrument.MarketKRXKOSPI))
			if err != nil {
				t.Fatal(err)
			}
			if buys := wp9FillDates(res, "006730", ledger.SideBuy); len(buys) != 1 {
				t.Fatalf("unlinked original+amendment filed in the same cycle must produce one entry, got buys=%v", wp9ISO(buys))
			}
		})
	}
}

func wp9RceptOf(doc any) string {
	switch d := doc.(type) {
	case buyback.Doc:
		return d.RceptNo
	case mezzanine.Doc:
		return d.RceptNo
	case governance.Doc:
		return d.RceptNo
	}
	panic("wp9: unsupported disclosure payload")
}

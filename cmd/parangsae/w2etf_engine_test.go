package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2etfDaysBetween(first, last timeline.Date) []timeline.Date {
	cal := wp9KRXCal()
	var out []timeline.Date
	for d := cal.NextOrSameTradingDay(first); !d.After(last); d = cal.AddTradingDays(d, 1) {
		out = append(out, d)
	}
	return out
}

func w2etfFlatStream(symbols []string, days []timeline.Date, volume int64) *w2etfStream {
	w := &w2etfStream{volume: volume}
	for _, sym := range symbols {
		px := int64(10_000)
		if sym == "069500" {
			px = 30_000
		}
		w.addSeries(sym, days, w2etfFlat(px))
	}
	return w
}

func w2etfUniform(symbols []string, shares int64) map[string]int64 {
	out := make(map[string]int64, len(symbols))
	for _, sym := range symbols {
		out[sym] = shares
	}
	return out
}

func w2etfAssertHoldings(t *testing.T, label string, got, want map[string]int64) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Fatalf("%s: holdings %v, want %v", label, got, want)
	}
}

func TestW2ETFEqualWeightDecidesAtMonthEndClosesAroundYearEndHolidays(t *testing.T) {
	t.Parallel()
	c := w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 25), timeline.MakeDate(2025, time.January, 8))
	_, tel, cap := w2etfRunCap(t, c.key, w2etfFlatStream(c.streamSymbols(), days, 1_000_000), 1000)
	if got := w2etfCapDecisionDates(cap); !slices.Equal(got, []string{"2024-11-29", "2024-12-30"}) {
		t.Fatalf("decision dates %v, want the last sessions of November and December", got)
	}
	want := w2etfUniform(w2etfMultiAsset, 820)
	want["069500"] = 273
	w2etfAssertHoldings(t, "before the first fill", w2etfHoldingsAfter(tel, timeline.MakeDate(2024, time.November, 29)), map[string]int64{})
	w2etfAssertHoldings(t, "after 2024-12-02", w2etfHoldingsAfter(tel, timeline.MakeDate(2024, time.December, 2)), want)
	w2etfAssertHoldings(t, "through 2024-12-30", w2etfHoldingsAfter(tel, timeline.MakeDate(2024, time.December, 30)), want)
	want = w2etfUniform(w2etfMultiAsset, 819)
	want["069500"] = 273
	w2etfAssertHoldings(t, "after 2025-01-02", w2etfHoldingsAfter(tel, timeline.MakeDate(2025, time.January, 2)), want)
	w2etfAssertHoldings(t, "final ledger", w2etfHoldings(tel), want)
}

func w2etfReversalStream(days []timeline.Date, losersByMonth map[int][]string) *w2etfStream {
	w := &w2etfStream{volume: 10_000_000}
	for _, sym := range append(slices.Clone(w2etfSectors), w2etfCash) {
		w.addSeries(sym, days, func(_ int, d timeline.Date) int64 {
			px := int64(10_000)
			for month, losers := range losersByMonth {
				if d.Int()/100 >= month && slices.Contains(losers, sym) {
					px -= 1_000
				}
			}
			return px
		})
	}
	return w
}

func TestW2ETFFullRotationIsFundedByProceedsSettledTwoSessionsAfterTheSale(t *testing.T) {
	t.Parallel()
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.September, 2), timeline.MakeDate(2024, time.December, 27))
	losers, next := w2etfSectors[:3], w2etfSectors[3:6]
	w := w2etfReversalStream(days, map[int][]string{202410: losers, 202411: next})
	_, tel, cap := w2etfRunCap(t, "etf_sector_reversal_1m", w, 1000)
	if got := w2etfCapDecisionDates(cap); got[0] != "2024-10-31" {
		t.Fatalf("first decision %s, want 2024-10-31 once two month-end closes exist", got[0])
	}
	w2etfAssertHoldings(t, "after the October plan", w2etfHoldingsAfter(tel, timeline.MakeDate(2024, time.November, 29)), w2etfUniform(losers, 3648))
	for _, f := range tel.Fills {
		if f.Side == spec.SideSell && f.Date != timeline.MakeDate(2024, time.December, 2) {
			t.Fatalf("%s sold on %s, want the session after the November month-end", f.Symbol, f.Date.ISO())
		}
	}
	after := w2etfHoldingsAfter(tel, timeline.MakeDate(2024, time.December, 4))
	if n := after[next[0]] + after[next[1]] + after[next[2]]; n > 170 {
		t.Fatalf("%d shares bought before the 2024-12-04 settlement could fund them", n)
	}
	w2etfAssertHoldings(t, "after 2024-12-06", w2etfHoldingsAfter(tel, timeline.MakeDate(2024, time.December, 6)), w2etfUniform(next, 3644))
	w2etfAssertHoldings(t, "through December", w2etfHoldings(tel), w2etfUniform(next, 3644))
}

func TestW2ETFPlanKeepsWorkingTheRemainderUnderTheParticipationCap(t *testing.T) {
	t.Parallel()
	c := w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 25), timeline.MakeDate(2024, time.December, 27))
	_, tel := w2etfRun(t, c.key, w2etfFlatStream(c.streamSymbols(), days, 1_000), 1000)
	for _, f := range tel.Fills {
		q, _ := f.Qty.WholeInt64()
		if q > 100 {
			t.Fatalf("%s filled %d shares on %s above 10%% of 1,000", f.Symbol, q, f.Date.ISO())
		}
	}
	want := w2etfUniform(w2etfMultiAsset, 800)
	want["069500"] = 273
	w2etfAssertHoldings(t, "after eight capped sessions", w2etfHoldingsAfter(tel, timeline.MakeDate(2024, time.December, 11)), want)
	want = w2etfUniform(w2etfMultiAsset, 820)
	want["069500"] = 273
	w2etfAssertHoldings(t, "after nine capped sessions", w2etfHoldings(tel), want)
}

func TestW2ETFSplitDuringAnUnfinishedPlanScalesTheTarget(t *testing.T) {
	t.Parallel()
	c := w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 25), timeline.MakeDate(2024, time.December, 27))
	splitDay := timeline.MakeDate(2024, time.December, 3)
	w := w2etfFlatStream(slices.DeleteFunc(c.streamSymbols(), func(s string) bool { return s == "101280" }), days, 5_000)
	for _, d := range days {
		px := int64(10_000)
		if !d.Before(splitDay) {
			px = 2_000
		}
		w.addBar("101280", d, px, px)
	}
	w.split(splitDay, "101280", spec.MarketETF, 5, 1)
	_, tel := w2etfRun(t, c.key, w, 1000)
	if got := w2etfHoldings(tel)["101280"]; got != 820*5 {
		t.Fatalf("101280 ended at %d shares, want the 820-share target scaled to 4,100 by the 5:1 split", got)
	}
}

func TestW2ETFMorningDistributionOnTheMonthEndSessionIsSignalNotTrigger(t *testing.T) {
	t.Parallel()
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 4), timeline.MakeDate(2025, time.January, 10))
	exDate := timeline.MakeDate(2024, time.December, 30)
	payer, losers := w2etfSectors[9], w2etfSectors[4:7]
	build := func(withFact bool) *w2etfStream {
		w := w2etfReversalStream(days, map[int][]string{202501: nil})
		payerKey := w.internKRX(payer, spec.MarketETF)
		loserKeys := []uint32{
			w.internKRX(losers[0], spec.MarketETF),
			w.internKRX(losers[1], spec.MarketETF),
			w.internKRX(losers[2], spec.MarketETF),
		}
		w.facts = slices.DeleteFunc(w.facts, func(f timeline.Fact) bool {
			return f.InstrumentKey == payerKey || slices.Contains(loserKeys, f.InstrumentKey)
		})
		for _, sym := range append(slices.Clone(losers), payer) {
			low := int64(9_900)
			if sym == payer {
				low = 9_500
			}
			prev := int64(10_000)
			for _, d := range days {
				cur := int64(10_000)
				if !d.Before(exDate) {
					cur = low
				}
				w.addBar(sym, d, cur, prev)
				prev = cur
			}
		}
		if withFact {
			w.cashDividend(exDate, payer, spec.MarketETF, 500)
		}
		return w
	}
	_, tel, cap := w2etfRunCap(t, "etf_sector_reversal_1m", build(true), 1000)
	for _, d := range cap.decisions {
		if day := timeline.DateFromKSTMicros(timeline.UtcMicros(d.AvailUs)); d.AvailUs != int64(day.KSTMarketCloseMicros()) {
			t.Fatalf("orders decided at %d on %s, want only session-close decisions", d.AvailUs, day.ISO())
		}
	}
	w2etfAssertHoldings(t, "distribution adjusted", w2etfHoldings(tel), w2etfUniform(losers, 3316))
	_, rawTel := w2etfRun(t, "etf_sector_reversal_1m", build(false), 1000)
	if raw := w2etfHoldings(rawTel); raw[payer] == 0 {
		t.Fatalf("without the distribution fact %s must look like the worst sector, got %v", payer, raw)
	}
}

func TestW2ETFMonthEndBeforeALunarHolidayMissingFromTheCalendarIsStillDecided(t *testing.T) {
	t.Parallel()
	days := slices.DeleteFunc(w2etfDaysBetween(timeline.MakeDate(2002, time.November, 1), timeline.MakeDate(2003, time.February, 14)), func(d timeline.Date) bool {
		return d.Int() == 20030131
	})
	january, february := w2etfSectors[3:6], w2etfSectors[7:10]
	_, tel := w2etfRun(t, "etf_sector_reversal_1m", w2etfReversalStream(days, map[int][]string{200301: january, 200302: february}), 1000)
	for sym, n := range w2etfHoldings(tel) {
		if !slices.Contains(january, sym) || n < 3_600 {
			t.Fatalf("final holdings must be the January losers %v at full size, got %s=%d", january, sym, n)
		}
	}
	if got := len(w2etfHoldings(tel)); got != 3 {
		t.Fatalf("holding %d sectors, want 3", got)
	}
	for _, f := range tel.Fills {
		if slices.Contains(january, f.Symbol) && f.Side == spec.SideBuy && f.Date.After(timeline.MakeDate(2003, time.February, 10)) {
			t.Fatalf("%s bought on %s, want the January plan funded by 2003-02-10", f.Symbol, f.Date.ISO())
		}
	}
}

func TestW2ETFMomentumWaitsForThirteenMonthEnds(t *testing.T) {
	t.Parallel()
	days := w2etfDaysBetween(timeline.MakeDate(2023, time.December, 1), timeline.MakeDate(2025, time.January, 10))
	w := &w2etfStream{volume: 10_000_000}
	for i, sym := range append(slices.Clone(w2etfSectors), w2etfCash) {
		step := int64(10 - i)
		w.addSeries(sym, days, func(k int, _ timeline.Date) int64 { return 10_000 + step*10*int64(k/5) })
	}
	_, tel, cap := w2etfRunCap(t, "etf_sector_mom_12_1", w, 1000)
	if got := w2etfCapDecisionDates(cap); len(got) == 0 || got[0] != "2024-12-30" {
		t.Fatalf("decisions %v, want the first on 2024-12-30, the thirteenth month-end", got)
	}
	if got := slices.Sorted(maps.Keys(w2etfHoldings(tel))); !slices.Equal(got, w2etfSectors[:3]) {
		t.Fatalf("holding %v, want the three strongest sectors %v", got, w2etfSectors[:3])
	}
}

func w2etfRunError(t *testing.T, key string, w *w2etfStream) error {
	t.Helper()
	src, meta := w.factSource()
	_, err := runtime.Run(context.Background(), w2etfConfig(t, meta.Interner, 1000, nil), src, w2etfStrategy(t, key))
	return err
}

func TestW2ETFStreamSymbolsMustEqualThePinnedUniverse(t *testing.T) {
	t.Parallel()
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 25), timeline.MakeDate(2024, time.December, 6))
	for _, c := range w2etfCases() {
		t.Run(c.key, func(t *testing.T) {
			if err := w2etfRunError(t, c.key, w2etfFlatStream(c.streamSymbols(), days, 1_000_000)); err != nil {
				t.Fatalf("the exact pinned universe must run: %v", err)
			}
			foreign := w2etfFlatStream(append(c.streamSymbols(), "114800"), days, 1_000_000)
			if err := w2etfRunError(t, c.key, foreign); !errors.Is(err, errETFUniverseMismatch) || !strings.Contains(err.Error(), "114800") {
				t.Fatalf("a foreign symbol must be refused by name, got %v", err)
			}
			for _, missing := range []string{c.assets[4], w2etfCash} {
				short := w2etfFlatStream(slices.DeleteFunc(c.streamSymbols(), func(s string) bool { return s == missing }), days, 1_000_000)
				if err := w2etfRunError(t, c.key, short); !errors.Is(err, errETFUniverseMismatch) || !strings.Contains(err.Error(), missing) {
					t.Fatalf("a stream without %s must be refused by name, got %v", missing, err)
				}
			}
			stock := w2etfFlatStream(c.streamSymbols()[1:], days, 1_000_000)
			stock.addBarOf(spec.MarketEquity, c.assets[0], days[0], 10_000, 10_000)
			if err := w2etfRunError(t, c.key, stock); !errors.Is(err, errETFUniverseMismatch) || !strings.Contains(err.Error(), "KRX:etf") {
				t.Fatalf("a pinned symbol labelled equity must be refused, got %v", err)
			}
		})
	}
}

func TestW2ETFLateListingsJoinTheUniverseOnTheirFirstSession(t *testing.T) {
	t.Parallel()
	days := w2etfDaysBetween(timeline.MakeDate(2014, time.January, 2), timeline.MakeDate(2014, time.May, 9))
	first := map[string]timeline.Date{"192090": timeline.MakeDate(2014, time.February, 17), "195930": timeline.MakeDate(2014, time.April, 30)}
	build := func(skip string) *w2etfStream {
		w := &w2etfStream{volume: 1_000_000}
		for _, sym := range append(slices.Clone(w2etfMultiAsset), w2etfCash) {
			listed := slices.DeleteFunc(slices.Clone(days), func(d timeline.Date) bool { return d.Before(first[sym]) })
			if sym != skip {
				w.addSeries(sym, listed, w2etfFlat(10_000))
			}
		}
		return w
	}
	_, tel := w2etfRun(t, "etf_equal_weight", build(""), 1000)
	for _, step := range []struct {
		day    timeline.Date
		assets int
	}{
		{timeline.MakeDate(2014, time.February, 27), 10},
		{timeline.MakeDate(2014, time.April, 29), 11},
		{timeline.MakeDate(2014, time.May, 9), 12},
	} {
		if got := w2etfHoldingsAfter(tel, step.day); len(got) != step.assets {
			t.Fatalf("%s: holding %d assets, want %d: %v", step.day.ISO(), len(got), step.assets, got)
		}
	}
	for _, missing := range []string{"192090", "195930"} {
		if err := w2etfRunError(t, "etf_equal_weight", build(missing)); !errors.Is(err, errETFUniverseMismatch) || !strings.Contains(err.Error(), missing) {
			t.Fatalf("a stream that never lists %s must be refused, got %v", missing, err)
		}
	}
}

func TestW2ETFDelayedFillsAreNotOrderedTwice(t *testing.T) {
	t.Parallel()
	c := w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 25), timeline.MakeDate(2024, time.December, 27))
	w := w2etfFlatStream(c.streamSymbols(), days, 1_000_000)
	src, meta := w.factSource()
	tel := newWP9Telemetry()
	cfg := w2etfConfig(t, meta.Interner, 1000, tel)
	cfg.FillDelayBars = 2
	cap := &w2etfCapture{inner: w2etfStrategy(t, c.key)}
	res, err := runtime.Run(context.Background(), cfg, src, cap)
	if err != nil {
		t.Fatal(err)
	}
	want := w2etfUniform(w2etfMultiAsset, 820)
	want["069500"] = 273
	w2etfAssertHoldings(t, "two-bar delay", w2etfHoldings(tel), want)
	if res.RejectedCount != 0 || len(cap.decisions) != 1 {
		t.Fatalf("a queued plan must wait for its fills: %d decisions, rejected %d", len(cap.decisions), res.RejectedCount)
	}
}

func TestW2ETFDelistedAssetLeavesThePlanAndTheNextWeights(t *testing.T) {
	t.Parallel()
	c := w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 25), timeline.MakeDate(2025, time.January, 8))
	gone, delistDay := "101280", timeline.MakeDate(2024, time.December, 16)
	w := w2etfFlatStream(slices.DeleteFunc(c.streamSymbols(), func(s string) bool { return s == gone }), days, 1_000_000)
	w.addSeries(gone, slices.DeleteFunc(slices.Clone(days), func(d timeline.Date) bool { return !d.Before(delistDay) }), w2etfFlat(10_000))
	w.delist(delistDay, gone, spec.MarketETF, 10_000)
	open := int64(delistDay.KSTMarketOpenMicros())
	_, tel, cap := w2etfRunCap(t, c.key, w, 1000)
	for _, d := range cap.decisions {
		for _, o := range d.Intents {
			if o.InstrumentID.NativeSymbol == gone && d.AvailUs >= open {
				t.Fatalf("ordered %s after its delisting", gone)
			}
		}
	}
	if got := w2etfCapDecisionDates(cap); !slices.Equal(got, []string{"2024-11-29", "2024-12-30"}) {
		t.Fatalf("decision dates %v, want no order between the delisting and the next month-end", got)
	}
	want := w2etfUniform(slices.DeleteFunc(slices.Clone(w2etfMultiAsset), func(s string) bool { return s == gone }), 894)
	want["069500"] = 298
	w2etfAssertHoldings(t, "eleven listed assets", w2etfHoldings(tel), want)
}

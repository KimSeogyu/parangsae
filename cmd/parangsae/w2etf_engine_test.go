package main

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2etfDaysBetween(first, last timeline.Date) []timeline.Date {
	var out []timeline.Date
	for d := instrument.NextOrSameKRXTradingDay(first); !d.After(last); d = instrument.AddKRXTradingDays(d, 1) {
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
	res := w2etfRun(t, c.key, w2etfFlatStream(c.streamSymbols(), days, 1_000_000), 1000)
	if got := w2etfDecisionDates(res); !slices.Equal(got, []string{"2024-11-29", "2024-12-30"}) {
		t.Fatalf("decision dates %v, want the last sessions of November and December", got)
	}
	want := w2etfUniform(w2etfMultiAsset, 820)
	want["069500"] = 273
	w2etfAssertHoldings(t, "before the first fill", w2etfHoldingsAfter(res, timeline.MakeDate(2024, time.November, 29)), map[string]int64{})
	w2etfAssertHoldings(t, "after 2024-12-02", w2etfHoldingsAfter(res, timeline.MakeDate(2024, time.December, 2)), want)
	w2etfAssertHoldings(t, "through 2024-12-30", w2etfHoldingsAfter(res, timeline.MakeDate(2024, time.December, 30)), want)
	want = w2etfUniform(w2etfMultiAsset, 819)
	want["069500"] = 273
	w2etfAssertHoldings(t, "after 2025-01-02", w2etfHoldingsAfter(res, timeline.MakeDate(2025, time.January, 2)), want)
	w2etfAssertHoldings(t, "final ledger", w2etfHoldings(res.FinalLedger), want)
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
	res := w2etfRun(t, "etf_sector_reversal_1m", w, 1000)
	if got := w2etfDecisionDates(res); got[0] != "2024-10-31" {
		t.Fatalf("first decision %s, want 2024-10-31 once two month-end closes exist", got[0])
	}
	w2etfAssertHoldings(t, "after the October plan", w2etfHoldingsAfter(res, timeline.MakeDate(2024, time.November, 29)), w2etfUniform(losers, 3648))
	for _, f := range res.Fills {
		if f.Side == ledger.SideSell && f.Date != timeline.MakeDate(2024, time.December, 2) {
			t.Fatalf("%s sold on %s, want the session after the November month-end", f.Symbol, f.Date.ISO())
		}
	}
	after := w2etfHoldingsAfter(res, timeline.MakeDate(2024, time.December, 4))
	if n := after[next[0]] + after[next[1]] + after[next[2]]; n > 170 {
		t.Fatalf("%d shares bought before the 2024-12-04 settlement could fund them", n)
	}
	w2etfAssertHoldings(t, "after 2024-12-06", w2etfHoldingsAfter(res, timeline.MakeDate(2024, time.December, 6)), w2etfUniform(next, 3644))
	w2etfAssertHoldings(t, "through December", w2etfHoldings(res.FinalLedger), w2etfUniform(next, 3644))
}

func TestW2ETFPlanKeepsWorkingTheRemainderUnderTheParticipationCap(t *testing.T) {
	t.Parallel()
	c := w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 25), timeline.MakeDate(2024, time.December, 27))
	res := w2etfRun(t, c.key, w2etfFlatStream(c.streamSymbols(), days, 1_000), 1000)
	for _, f := range res.Fills {
		if f.Qty.WholeInt() > 100 {
			t.Fatalf("%s filled %d shares on %s above 10%% of 1,000", f.Symbol, f.Qty.WholeInt(), f.Date.ISO())
		}
	}
	want := w2etfUniform(w2etfMultiAsset, 800)
	want["069500"] = 273
	w2etfAssertHoldings(t, "after eight capped sessions", w2etfHoldingsAfter(res, timeline.MakeDate(2024, time.December, 11)), want)
	want = w2etfUniform(w2etfMultiAsset, 820)
	want["069500"] = 273
	w2etfAssertHoldings(t, "after nine capped sessions", w2etfHoldings(res.FinalLedger), want)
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
	open := splitDay.KSTMarketOpenMicros()
	w.add(timeline.FactCorpAction, "101280", open, open, ledger.CorpAction{
		Date: splitDay, Symbol: "101280", Market: instrument.MarketKRXETF, Kind: ledger.CorpSplit, Num: 5, Den: 1, CashPerShare: wp9Px(2_000),
	})
	res := w2etfRun(t, c.key, w, 1000)
	if got := w2etfHoldings(res.FinalLedger)["101280"]; got != 820*5 {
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
		w.facts = slices.DeleteFunc(w.facts, func(f timeline.Fact) bool { return f.Symbol == payer || slices.Contains(losers, f.Symbol) })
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
			w.cashDividend(exDate, payer, instrument.MarketKRXETF, 500)
		}
		return w
	}
	res := w2etfRun(t, "etf_sector_reversal_1m", build(true), 1000)
	for _, d := range res.Decisions {
		if day := timeline.DateFromKSTMicros(d.DecisionTime.Micros()); d.DecisionTime.Micros() != day.KSTMarketCloseMicros() {
			t.Fatalf("orders decided at %d on %s, want only session-close decisions", d.DecisionTime.Micros(), day.ISO())
		}
	}
	w2etfAssertHoldings(t, "distribution adjusted", w2etfHoldings(res.FinalLedger), w2etfUniform(losers, 3316))
	raw := w2etfHoldings(w2etfRun(t, "etf_sector_reversal_1m", build(false), 1000).FinalLedger)
	if raw[payer] == 0 {
		t.Fatalf("without the distribution fact %s must look like the worst sector, got %v", payer, raw)
	}
}

func TestW2ETFMonthEndBeforeALunarHolidayMissingFromTheCalendarIsStillDecided(t *testing.T) {
	t.Parallel()
	days := slices.DeleteFunc(w2etfDaysBetween(timeline.MakeDate(2002, time.November, 1), timeline.MakeDate(2003, time.February, 14)), func(d timeline.Date) bool {
		return d.Int() == 20030131
	})
	january, february := w2etfSectors[3:6], w2etfSectors[7:10]
	res := w2etfRun(t, "etf_sector_reversal_1m", w2etfReversalStream(days, map[int][]string{200301: january, 200302: february}), 1000)
	for sym, n := range w2etfHoldings(res.FinalLedger) {
		if !slices.Contains(january, sym) || n < 3_600 {
			t.Fatalf("final holdings must be the January losers %v at full size, got %s=%d", january, sym, n)
		}
	}
	if got := len(w2etfHoldings(res.FinalLedger)); got != 3 {
		t.Fatalf("holding %d sectors, want 3", got)
	}
	for _, f := range res.Fills {
		if slices.Contains(january, f.Symbol) && f.Side == ledger.SideBuy && f.Date.After(timeline.MakeDate(2003, time.February, 10)) {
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
	res := w2etfRun(t, "etf_sector_mom_12_1", w, 1000)
	if got := w2etfDecisionDates(res); len(got) == 0 || got[0] != "2024-12-30" {
		t.Fatalf("decisions %v, want the first on 2024-12-30, the thirteenth month-end", got)
	}
	if got := slices.Sorted(maps.Keys(w2etfHoldings(res.FinalLedger))); !slices.Equal(got, w2etfSectors[:3]) {
		t.Fatalf("holding %v, want the three strongest sectors %v", got, w2etfSectors[:3])
	}
}

func w2etfRunError(t *testing.T, key string, w *w2etfStream) error {
	t.Helper()
	_, err := engine.Run(w.stream(t), w2etfStrategy(t, key), w2etfConfig(1000))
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
			stock.addBarOf(instrument.MarketKRXKOSPI, c.assets[0], days[0], 10_000, 10_000)
			if err := w2etfRunError(t, c.key, stock); !errors.Is(err, errETFUniverseMismatch) || !strings.Contains(err.Error(), "KRX_ETF") {
				t.Fatalf("a pinned symbol labelled KRX_KOSPI must be refused, got %v", err)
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
	res := w2etfRun(t, "etf_equal_weight", build(""), 1000)
	for _, step := range []struct {
		day    timeline.Date
		assets int
	}{
		{timeline.MakeDate(2014, time.February, 27), 10},
		{timeline.MakeDate(2014, time.April, 29), 11},
		{timeline.MakeDate(2014, time.May, 9), 12},
	} {
		if got := w2etfHoldingsAfter(res, step.day); len(got) != step.assets {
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
	cfg := w2etfConfig(1000)
	cfg.FillDelayBars = 2
	res, err := engine.Run(w2etfFlatStream(c.streamSymbols(), days, 1_000_000).stream(t), w2etfStrategy(t, c.key), cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := w2etfUniform(w2etfMultiAsset, 820)
	want["069500"] = 273
	w2etfAssertHoldings(t, "two-bar delay", w2etfHoldings(res.FinalLedger), want)
	if len(res.RejectedOrders) != 0 || len(res.Decisions) != 1 {
		t.Fatalf("a queued plan must wait for its fills: %d decisions, rejected %+v", len(res.Decisions), res.RejectedOrders)
	}
}

func TestW2ETFDelistedAssetLeavesThePlanAndTheNextWeights(t *testing.T) {
	t.Parallel()
	c := w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 25), timeline.MakeDate(2025, time.January, 8))
	gone, delistDay := "101280", timeline.MakeDate(2024, time.December, 16)
	w := w2etfFlatStream(slices.DeleteFunc(c.streamSymbols(), func(s string) bool { return s == gone }), days, 1_000_000)
	w.addSeries(gone, slices.DeleteFunc(slices.Clone(days), func(d timeline.Date) bool { return !d.Before(delistDay) }), w2etfFlat(10_000))
	open := delistDay.KSTMarketOpenMicros()
	w.add(timeline.FactCorpAction, gone, open, open, ledger.CorpAction{
		Date: delistDay, Symbol: gone, Market: instrument.MarketKRXETF, Kind: ledger.CorpDelist, CashPerShare: wp9Px(10_000),
	})
	res := w2etfRun(t, c.key, w, 1000)
	for _, d := range res.Decisions {
		for _, o := range d.Orders {
			if o.Symbol == gone && d.DecisionTime.Micros() >= open {
				t.Fatalf("ordered %s after its delisting", gone)
			}
		}
	}
	if got := w2etfDecisionDates(res); !slices.Equal(got, []string{"2024-11-29", "2024-12-30"}) {
		t.Fatalf("decision dates %v, want no order between the delisting and the next month-end", got)
	}
	want := w2etfUniform(slices.DeleteFunc(slices.Clone(w2etfMultiAsset), func(s string) bool { return s == gone }), 894)
	want["069500"] = 298
	w2etfAssertHoldings(t, "eleven listed assets", w2etfHoldings(res.FinalLedger), want)
}

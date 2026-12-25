package main

import (
	"encoding/json"
	"errors"
	"flag"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

var wp5RealData = flag.String("wp5-realdata", "", "data/real_run directory for WP5 data-gated reconcile checks")

func wp5BuildDatasetFacts(t *testing.T, board spec.Board, sym string, bars []timeline.BarPayload, recs []reconciledCorpAction) (spec.MutableInterner, []timeline.Fact) {
	t.Helper()
	interner := spec.NewMutableInternerFrom(nil)
	id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: boardMarketType(board), NativeSymbol: sym}
	key := interner.Intern(id, board)
	facts := make([]timeline.Fact, 0, len(bars)+len(recs))
	for _, b := range bars {
		closeUs := int64(b.Date.KSTMarketCloseMicros())
		facts = append(facts, timeline.NewBarFact(timeline.Timestamps{SourceEvent: closeUs, SourceAvailable: closeUs, LocalReceived: closeUs}, key, b))
	}
	for _, r := range recs {
		evUs := int64(r.Date.KSTDayStartMicros())
		facts = append(facts, timeline.NewCorpActionFact(timeline.Timestamps{SourceEvent: evUs, SourceAvailable: evUs, LocalReceived: evUs}, key, r.Payload))
	}
	return interner, facts
}

func TestWP5ReconcileDerivesETFCashDividendFromKISFactorJump(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.December, 24)
	d2 := timeline.MakeDate(2024, time.December, 26)
	d3 := timeline.MakeDate(2024, time.December, 27)
	d4 := timeline.MakeDate(2024, time.December, 30)
	etf := spec.BoardETF
	dual := []kis.DualDailyBar{
		wp5Dual(t, "148070", etf, d1, 116_900, 117_100, 116_800, 117_000, 9_217, 109_255),
		wp5Dual(t, "148070", etf, d2, 117_000, 117_100, 116_950, 117_045, 10_340, 109_297),
		wp5Dual(t, "148070", etf, d3, 113_100, 113_200, 113_000, 113_095, 21_000, 109_346),
		wp5Dual(t, "148070", etf, d4, 113_100, 113_300, 113_050, 113_200, 8_000, 109_447),
	}
	bars, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "148070", board: etf, fromDate: d1, toDate: d4, kisDualBars: dual})
	if err != nil {
		t.Fatal(err)
	}
	divs := wp5CorpRecords(recs, timeline.CorpActionCashDividend)
	if len(divs) != 1 {
		t.Fatalf("expected exactly one derived CASH_DIVIDEND for the 2024-12-27 factor jump, got %+v", recs)
	}
	div := divs[0]
	if div.Date != d3 || div.Payload.CashPerShare.Cmp(wp5Price(t, 4_001)) != 0 || !div.Derived || div.Payload.TaxBps.Int64() != 0 {
		t.Fatalf("unexpected derived distribution record %+v", div)
	}
	if bars[2].PrevClose.Cmp(wp5Price(t, 117_045)) != 0 {
		t.Fatalf("ETF distribution must not rebase PrevClose, got %s", fixed.FormatInt128(bars[2].PrevClose))
	}
	interner, facts := wp5BuildDatasetFacts(t, etf, "148070", bars, recs)
	manifestPath := wp5WriteParquetManifest(t, filepath.Join(t.TempDir(), "ds"), "dev", spec.AssetKRXEquity, "1d", "", "", interner, facts)
	loadedFacts, _ := wp5ReadManifestFacts(t, manifestPath)
	if got := wp5CorpActionFacts(loadedFacts, timeline.CorpActionCashDividend); len(got) != 1 {
		t.Fatalf("derived distribution record must round-trip through Parquet dataset, got %+v", got)
	}

	flat := []kis.DualDailyBar{
		wp5Dual(t, "114800", etf, d1, 1_260, 1_265, 1_255, 1_262, 1_000_000, 1_262),
		wp5Dual(t, "114800", etf, d2, 1_262, 1_270, 1_258, 1_265, 1_000_000, 1_265),
		wp5Dual(t, "114800", etf, d3, 1_265, 1_270, 1_255, 1_259, 1_000_000, 1_259),
	}
	_, flatRecs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "114800", board: etf, fromDate: d1, toDate: d3, kisDualBars: flat})
	if err != nil || len(flatRecs) != 0 {
		t.Fatalf("flat adjustment factor must emit no corp actions, got %+v err=%v", flatRecs, err)
	}
}

func TestWP5ReconcileETFFactorDropWithoutSplitFailsClosed(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.December, 26)
	d2 := timeline.MakeDate(2024, time.December, 27)
	etf := spec.BoardETF
	dual := []kis.DualDailyBar{
		wp5Dual(t, "069500", etf, d1, 32_000, 32_200, 31_900, 32_100, 1_000_000, 31_100),
		wp5Dual(t, "069500", etf, d2, 32_100, 32_300, 32_000, 32_200, 1_000_000, 30_000),
	}
	if _, _, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "069500", board: etf, fromDate: d1, toDate: d2, kisDualBars: dual}); !errors.Is(err, ErrUnmappedKISAdjFactorJump) {
		t.Fatalf("expected unexplained ETF adjustment factor drop to fail closed, got %v", err)
	}
}

func TestWP5ReconcileETFBarWithoutAdjustedCloseFailsClosed(t *testing.T) {
	t.Parallel()
	etf := spec.BoardETF
	d1 := timeline.MakeDate(2024, time.December, 24)
	d2 := timeline.MakeDate(2024, time.December, 26)
	d3 := timeline.MakeDate(2024, time.December, 27)
	gap := wp5Dual(t, "148070", etf, d2, 117_000, 117_100, 116_950, 117_045, 10_340, 109_297)
	gap.AdjClose = fixed.Int128{}
	dual := []kis.DualDailyBar{
		wp5Dual(t, "148070", etf, d1, 116_900, 117_100, 116_800, 117_000, 9_217, 109_255),
		gap,
		wp5Dual(t, "148070", etf, d3, 113_100, 113_200, 113_000, 113_095, 21_000, 109_346),
	}
	if _, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "148070", board: etf, fromDate: d1, toDate: d3, kisDualBars: dual}); !errors.Is(err, ErrUnmappedKISAdjFactorJump) {
		t.Fatalf("expected an ETF bar without adjusted close to fail closed instead of skipping distribution checks, got err=%v recs=%+v", err, recs)
	}
}

func TestWP5ReconcileResumeAfterHaltUsesKISFactorBasePrice(t *testing.T) {
	t.Parallel()
	kospi := spec.BoardKOSPI
	d1 := timeline.MakeDate(2023, time.October, 13)
	d2 := timeline.MakeDate(2023, time.October, 16)
	d3 := timeline.MakeDate(2023, time.October, 17)
	d4 := timeline.MakeDate(2023, time.October, 18)
	dual := []kis.DualDailyBar{
		wp5Dual(t, "006580", kospi, d1, 3_260, 3_260, 3_260, 3_260, 0, 4_100),
		wp5Dual(t, "006580", kospi, d2, 3_260, 3_260, 3_260, 3_260, 0, 4_100),
		wp5Dual(t, "006580", kospi, d3, 4_100, 4_635, 3_310, 3_425, 797_461, 3_425),
		wp5Dual(t, "006580", kospi, d4, 3_355, 3_365, 3_080, 3_080, 139_044, 3_080),
	}
	bars, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "006580", board: kospi, fromDate: d1, toDate: d4, kisDualBars: dual})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("a KRX base-price reset is not a corporate action, got %+v", recs)
	}
	if bars[2].PrevClose.Cmp(wp5Price(t, 4_100)) != 0 {
		t.Fatalf("expected resume-after-halt PrevClose rebased by KIS factor to 4100, got %s", fixed.FormatInt128(bars[2].PrevClose))
	}
	if bars[3].PrevClose.Cmp(wp5Price(t, 3_425)) != 0 {
		t.Fatalf("expected ordinary PrevClose after resumption, got %s", fixed.FormatInt128(bars[3].PrevClose))
	}
}

func TestWP5ReconcileFractionalSplitWithoutPostEffectivePriceFailsClosed(t *testing.T) {
	t.Parallel()
	kospi := spec.BoardKOSPI
	d1 := timeline.MakeDate(2023, time.October, 25)
	d2 := timeline.MakeDate(2023, time.October, 26)
	dual := []kis.DualDailyBar{
		wp5Dual(t, "085370", kospi, d1, 5_000, 5_100, 4_950, 5_000, 10_000, 5_000),
		wp5Dual(t, "085370", kospi, d2, 5_000, 5_000, 5_000, 5_000, 0, 5_000),
	}
	split := []opendart.CorpActionEvent{{
		RceptNo:       "20231201000001",
		RceptDate:     timeline.MakeDate(2023, time.December, 1),
		StockCode:     "085370",
		Kind:          opendart.ActionSplit,
		EffectiveDate: timeline.MakeDate(2024, time.January, 8),
		Num:           21_920_751,
		Den:           25_871_704,
	}}
	_, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "085370", board: kospi, fromDate: d1, toDate: timeline.MakeDate(2024, time.December, 30), kisDualBars: dual, dartActions: split})
	if !errors.Is(err, ErrSurvivorshipGap) {
		t.Fatalf("expected fractional SPLIT after the last bar without DELIST to fail closed, got err=%v recs=%+v", err, recs)
	}

	whole := []opendart.CorpActionEvent{split[0]}
	whole[0].Num, whole[0].Den = 2, 1
	if _, _, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "085370", board: kospi, fromDate: d1, toDate: timeline.MakeDate(2024, time.December, 30), kisDualBars: dual, dartActions: whole}); err != nil {
		t.Fatalf("whole-share split cannot leave a fraction and needs no cash-in-lieu price: %v", err)
	}
}

func wp5ETFSplitAroundHaltCases(t *testing.T) map[string][]kis.DualDailyBar {
	etf := spec.BoardETF
	d := func(m time.Month, day int) timeline.Date { return timeline.MakeDate(2024, m, day) }
	return map[string][]kis.DualDailyBar{
		"forward_split_raw_changes_on_halted_bar": {
			wp5Dual(t, "111111", etf, d(7, 22), 50_000, 50_200, 49_800, 50_000, 10_000, 10_000),
			wp5Dual(t, "111111", etf, d(7, 23), 50_000, 50_200, 49_800, 50_000, 10_000, 10_000),
			wp5Dual(t, "111111", etf, d(7, 24), 10_000, 10_000, 10_000, 10_000, 0, 10_000),
			wp5Dual(t, "111111", etf, d(7, 25), 10_000, 10_000, 10_000, 10_000, 0, 10_000),
			wp5Dual(t, "111111", etf, d(7, 26), 10_000, 10_050, 9_950, 10_010, 50_000, 10_010),
			wp5Dual(t, "111111", etf, d(7, 29), 10_010, 10_050, 9_950, 10_020, 50_000, 10_020),
		},
		"forward_split_raw_changes_at_resumption": {
			wp5Dual(t, "111111", etf, d(7, 22), 50_000, 50_200, 49_800, 50_000, 10_000, 10_000),
			wp5Dual(t, "111111", etf, d(7, 23), 50_000, 50_200, 49_800, 50_000, 10_000, 10_000),
			wp5Dual(t, "111111", etf, d(7, 24), 50_000, 50_000, 50_000, 50_000, 0, 10_000),
			wp5Dual(t, "111111", etf, d(7, 25), 50_000, 50_000, 50_000, 50_000, 0, 10_000),
			wp5Dual(t, "111111", etf, d(7, 26), 10_000, 10_050, 9_950, 10_010, 50_000, 10_010),
			wp5Dual(t, "111111", etf, d(7, 29), 10_010, 10_050, 9_950, 10_020, 50_000, 10_020),
		},
		"forward_split_no_halt": {
			wp5Dual(t, "111111", etf, d(7, 22), 50_000, 50_200, 49_800, 50_000, 10_000, 10_000),
			wp5Dual(t, "111111", etf, d(7, 23), 50_000, 50_200, 49_800, 50_000, 10_000, 10_000),
			wp5Dual(t, "111111", etf, d(7, 24), 10_000, 10_050, 9_950, 10_010, 50_000, 10_010),
			wp5Dual(t, "111111", etf, d(7, 25), 10_010, 10_050, 9_950, 10_020, 50_000, 10_020),
		},
	}
}

func TestWP5ReconcileETFSplitAroundHaltIsNotADistribution(t *testing.T) {
	t.Parallel()
	wantSplitDate := map[string]timeline.Date{
		"forward_split_raw_changes_on_halted_bar": timeline.MakeDate(2024, time.July, 26),
		"forward_split_raw_changes_at_resumption": timeline.MakeDate(2024, time.July, 26),
		"forward_split_no_halt":                   timeline.MakeDate(2024, time.July, 24),
	}
	for name, dual := range wp5ETFSplitAroundHaltCases(t) {
		t.Run(name, func(t *testing.T) {
			from, to := dual[0].Bar.Date, dual[len(dual)-1].Bar.Date
			bars, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "111111", board: spec.BoardETF, fromDate: from, toDate: to, kisDualBars: dual})
			if err != nil {
				t.Fatal(err)
			}
			if divs := wp5CorpRecords(recs, timeline.CorpActionCashDividend); len(divs) != 0 {
				t.Fatalf("a 5:1 split around a halt must not derive a distribution, got %+v", divs)
			}
			splits := wp5CorpRecords(recs, timeline.CorpActionSplit)
			if len(splits) != 1 || len(recs) != 1 {
				t.Fatalf("expected exactly one corp action, a derived SPLIT, got %+v", recs)
			}
			sp := splits[0]
			if sp.Date != wantSplitDate[name] || sp.Payload.Num != 5 || sp.Payload.Den != 1 || !sp.Derived {
				t.Fatalf("expected derived SPLIT 5/1 on %s, got %+v", wantSplitDate[name].ISO(), sp)
			}
			interner, facts := wp5BuildDatasetFacts(t, spec.BoardETF, "111111", bars, recs)
			manifestPath := wp5WriteParquetManifest(t, filepath.Join(t.TempDir(), "ds"), "dev", spec.AssetKRXEquity, "1d", "", "", interner, facts)
			if loaded, _ := wp5ReadManifestFacts(t, manifestPath); len(loaded) == 0 {
				t.Fatal("split-only dataset must load")
			}
		})
	}
}

func TestWP5ReconcileETFFiledSplitDuringHaltIsNotDerivedAgain(t *testing.T) {
	t.Parallel()
	dual := wp5ETFSplitAroundHaltCases(t)["forward_split_raw_changes_on_halted_bar"]
	filed := []opendart.CorpActionEvent{{
		RceptNo:       "20240710000001",
		RceptDate:     timeline.MakeDate(2024, time.July, 10),
		StockCode:     "111111",
		Kind:          opendart.ActionSplit,
		EffectiveDate: timeline.MakeDate(2024, time.July, 24),
		Num:           5,
		Den:           1,
	}}
	_, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "111111", board: spec.BoardETF, fromDate: dual[0].Bar.Date, toDate: dual[len(dual)-1].Bar.Date, kisDualBars: dual, dartActions: filed})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Payload.Kind != timeline.CorpActionSplit || recs[0].Date != timeline.MakeDate(2024, time.July, 24) || recs[0].Derived {
		t.Fatalf("expected only the filed 2024-07-24 SPLIT, with no derived duplicate at resumption and no distribution, got %+v", recs)
	}
}

func TestWP5ReconcileETFFactorRiseAcrossHaltFailsClosed(t *testing.T) {
	t.Parallel()
	etf := spec.BoardETF
	d := func(day int) timeline.Date { return timeline.MakeDate(2024, time.July, day) }
	unpriced := wp5Dual(t, "111111", etf, d(24), 50_000, 50_000, 50_000, 50_000, 0, 48_000)
	unpriced.AdjClose = fixed.Int128{}
	for name, halted := range map[string]kis.DualDailyBar{
		"halted_row_without_adjusted_close": unpriced,
		"halted_row_rises_above_the_cap":    wp5Dual(t, "111111", etf, d(24), 50_000, 50_000, 50_000, 50_000, 0, 60_000),
		"halted_row_falls":                  wp5Dual(t, "111111", etf, d(24), 50_000, 50_000, 50_000, 50_000, 0, 40_000),
	} {
		t.Run(name, func(t *testing.T) {
			dual := []kis.DualDailyBar{
				wp5Dual(t, "111111", etf, d(22), 50_000, 50_200, 49_800, 50_000, 10_000, 48_000),
				wp5Dual(t, "111111", etf, d(23), 50_000, 50_200, 49_800, 50_000, 10_000, 48_000),
				halted,
				wp5Dual(t, "111111", etf, d(25), 48_000, 48_100, 47_900, 48_000, 10_000, 48_000),
			}
			if _, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "111111", board: etf, fromDate: d(22), toDate: d(25), kisDualBars: dual}); !errors.Is(err, ErrUnmappedKISAdjFactorJump) {
				t.Fatalf("expected an adjustment factor rise across a halt to fail closed instead of being dated as a distribution, got err=%v recs=%+v", err, recs)
			}
		})
	}
}

func TestWP5ReconcileETFOversizedDerivedDistributionFailsClosed(t *testing.T) {
	t.Parallel()
	etf := spec.BoardETF
	d1 := timeline.MakeDate(2024, time.July, 22)
	d2 := timeline.MakeDate(2024, time.July, 23)
	dual := []kis.DualDailyBar{
		wp5Dual(t, "111111", etf, d1, 50_000, 50_200, 49_800, 50_000, 10_000, 40_000),
		wp5Dual(t, "111111", etf, d2, 40_500, 40_600, 40_400, 40_500, 10_000, 40_500),
	}
	if _, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: "111111", board: etf, fromDate: d1, toDate: d2, kisDualBars: dual}); !errors.Is(err, ErrUnmappedKISAdjFactorJump) {
		t.Fatalf("expected a 20%% derived distribution to fail closed as an unmapped factor jump, got err=%v recs=%+v", err, recs)
	}
}

func TestWP5RealETFCacheDerivedDistributionsMatchAdjustedReturn(t *testing.T) {
	t.Parallel()
	if *wp5RealData == "" {
		t.Skip("set -wp5-realdata=<data/real_run> to run the data-gated ETF distribution check")
	}
	want := map[string]int{"069500": 12, "360750": 12, "148070": 3, "114800": 0, "132030": 0}
	from := timeline.MakeDate(2022, time.January, 3)
	to := timeline.MakeDate(2024, time.December, 30)
	for sym, wantN := range want {
		raw, err := os.ReadFile(filepath.Join(*wp5RealData, "etf_cache", "kis_dual", sym+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var cache []kis.DualDailyBar
		if err := json.Unmarshal(raw, &cache); err != nil {
			t.Fatal(err)
		}
		bars, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: sym, board: spec.BoardETF, fromDate: from, toDate: to, kisDualBars: cache})
		if err != nil {
			t.Fatalf("%s: %v", sym, err)
		}
		divs := wp5CorpRecords(recs, timeline.CorpActionCashDividend)
		if len(divs) != wantN || len(recs) != wantN {
			t.Fatalf("%s: expected %d derived distributions and no other corp actions, got %d of %d", sym, wantN, len(divs), len(recs))
		}
		divByDate := make(map[timeline.Date]*big.Int)
		for _, d := range divs {
			if !d.Derived {
				t.Fatalf("%s: distribution without derived provenance %+v", sym, d)
			}
			divByDate[d.Date] = d.Payload.CashPerShare.BigInt()
		}
		adjByDate := make(map[timeline.Date]*big.Int)
		for _, db := range cache {
			adjByDate[db.Bar.Date] = db.AdjClose.BigInt()
		}
		total := big.NewRat(1, 1)
		for i := 1; i < len(bars); i++ {
			num := new(big.Int).Set(bars[i].Close.BigInt())
			if d := divByDate[bars[i].Date]; d != nil {
				num.Add(num, d)
			}
			total.Mul(total, new(big.Rat).SetFrac(num, bars[i-1].Close.BigInt()))
		}
		adjTotal := new(big.Rat).SetFrac(adjByDate[bars[len(bars)-1].Date], adjByDate[bars[0].Date])
		gap := new(big.Rat).Sub(new(big.Rat).Quo(total, adjTotal), big.NewRat(1, 1))
		if new(big.Rat).Abs(gap).Cmp(big.NewRat(1, 2000)) > 0 {
			t.Fatalf("%s: raw total return with derived distributions deviates from KIS adjusted return by %s", sym, gap.FloatString(6))
		}
	}
}

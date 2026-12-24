package main

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestCourtRefusesAHoldoutThatThePinnedStrategyCannotRead(t *testing.T) {
	t.Parallel()
	days := wp9Sessions(timeline.MakeDate(2025, time.January, 2), 45)
	universe := append(slices.Clone(w2etfMultiAsset), w2etfCash)
	for name, tc := range map[string]struct {
		build   func(*w2etfStream)
		refused bool
	}{
		"complete universe": {func(w *w2etfStream) {
			for _, sym := range universe {
				w.addSeries(sym, days, w2etfFlat(10_000))
			}
		}, false},
		"cash ETF missing": {func(w *w2etfStream) {
			for _, sym := range w2etfMultiAsset {
				w.addSeries(sym, days, w2etfFlat(10_000))
			}
		}, true},
		"one ETF starts a session late": {func(w *w2etfStream) {
			for _, sym := range universe[1:] {
				w.addSeries(sym, days, w2etfFlat(10_000))
			}
			w.addSeries(universe[0], days[1:], w2etfFlat(10_000))
		}, true},
		"foreign symbol later": {func(w *w2etfStream) {
			for _, sym := range universe {
				w.addSeries(sym, days, w2etfFlat(10_000))
			}
			w.addBar("005930", days[30], 10_000, 10_000)
		}, true},
		"ETF listed as a stock later": {func(w *w2etfStream) {
			for _, sym := range universe[1:] {
				w.addSeries(sym, days, w2etfFlat(10_000))
			}
			w.addSeries(universe[0], days[:30], w2etfFlat(10_000))
			w.addBarOf(instrument.MarketKRXKOSPI, universe[0], days[30], 10_000, 10_000)
		}, true},
		"distribution above the price": {func(w *w2etfStream) {
			for _, sym := range universe {
				w.addSeries(sym, days, w2etfFlat(10_000))
			}
			w.cashDividend(days[30], universe[0], instrument.MarketKRXETF, 20_000)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := &w2etfStream{volume: 1_000_000}
			tc.build(w)
			holdout := w.stream(t)
			_, runErr := engine.Run(holdout, w2etfStrategy(t, "etf_equal_weight"), w2etfConfig(1000))
			if (runErr != nil) != tc.refused {
				t.Fatalf("setup: the strategy itself must fail=%v on this stream, got %v", tc.refused, runErr)
			}
			err := refuseEventSelectedUniverse("etf_equal_weight", courtStreams{holdout: holdout})
			if (err != nil) != tc.refused {
				t.Fatalf("refused=%v, want %v as in the run itself (%v)", err, tc.refused, runErr)
			}
			if err != nil && !errors.Is(err, errETFUniverseMismatch) && !errors.Is(err, errETFHistoryInvalid) {
				t.Fatalf("the refusal must keep its cause, got %v", err)
			}
			if err := refuseEventSelectedUniverse("etf_cta", courtStreams{holdout: holdout}); err != nil {
				t.Fatalf("a strategy without a pinned universe takes any holdout symbols, got %v", err)
			}
		})
	}
}

func TestCourtExitsBeforeATrialWhenTheHoldoutLacksAPinnedETF(t *testing.T) {
	f := wp6NewCourtFixture(t)
	dev := buildWave1CETFStreamFile(t, f.dir)
	args := []string{
		"court", "--strategy=etf_equal_weight", "--market=KRX_ETF", "--hypothesis=H_PINNED", "--prereg=" + f.prereg,
		"--stream=" + dev, "--holdout-stream=" + f.hold, "--unlock-holdout", "--receipt-out=" + filepath.Join(f.dir, "receipt.json"),
	}
	requireRefusedWithoutTouchingFiles(t, f.dir, args)
	wp6AssertAbsent(t, f.canonical)
}

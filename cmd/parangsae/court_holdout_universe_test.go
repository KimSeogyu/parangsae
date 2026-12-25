package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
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
			w.addBarOf(spec.MarketEquity, universe[0], days[30], 10_000, 10_000)
		}, true},
		"distribution above the price": {func(w *w2etfStream) {
			for _, sym := range universe {
				w.addSeries(sym, days, w2etfFlat(10_000))
			}
			w.cashDividend(days[30], universe[0], spec.MarketETF, 20_000)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			w := &w2etfStream{volume: 1_000_000}
			tc.build(w)
			runSrc, meta := w.factSource()
			defer func() { _ = runSrc.Close() }()
			_, runErr := runtime.Run(context.Background(), w2etfConfig(t, meta.Interner, 1000, nil), runSrc, w2etfStrategy(t, "etf_equal_weight"))
			if (runErr != nil) != tc.refused {
				t.Fatalf("setup: the strategy itself must fail=%v on this stream, got %v", tc.refused, runErr)
			}
			desc, _ := lookupStrategyByCLIKey("etf_equal_weight")
			err := desc.ValidateManifest(meta)
			if err == nil && desc.ValidateDevStream != nil {
				valSrc, _ := w.factSource()
				defer func() { _ = valSrc.Close() }()
				err = desc.ValidateDevStream(meta, valSrc)
			}
			if (err != nil) != tc.refused {
				t.Fatalf("refused=%v, want %v as in the run itself (%v)", err != nil, tc.refused, runErr)
			}
			if err != nil && !errors.Is(err, errETFUniverseMismatch) && !errors.Is(err, errETFHistoryInvalid) {
				t.Fatalf("the refusal must keep its cause, got %v", err)
			}
			ctaDesc, _ := lookupStrategyByCLIKey("etf_cta")
			if ctaDesc.ValidateDevStream != nil {
				ctaSrc, _ := w.factSource()
				defer func() { _ = ctaSrc.Close() }()
				if ctaErr := ctaDesc.ValidateDevStream(meta, ctaSrc); ctaErr != nil {
					t.Fatalf("a strategy without a pinned universe takes any holdout symbols, got %v", ctaErr)
				}
			}
		})
	}
}

func TestCourtExitsBeforeATrialWhenTheHoldoutLacksAPinnedETF(t *testing.T) {
	f := wp6NewCourtFixture(t)
	dev := buildWave1CETFManifest(t, filepath.Join(f.dir, "etf_ds"))
	args := []string{
		"court", "--strategy=etf_equal_weight", "--asset-class=KRX_EQUITY", "--hypothesis=H_PINNED",
		"--prereg=" + f.prereg, "--dev-manifest=" + dev, "--holdout-manifest=" + f.hold,
		"--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout",
		"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
		"--receipt-out=" + filepath.Join(f.dir, "receipt.json"),
	}
	requireRefusedWithoutTouchingFiles(t, f.dir, args)
	wp6AssertAbsent(t, f.canonical)
}

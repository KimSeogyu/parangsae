package main

import (
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2etfPayout struct {
	date string
	won  int64
}

func w2etfDerivedPayouts(t *testing.T, dual []kis.DualDailyBar, from timeline.Date) []w2etfPayout {
	t.Helper()
	_, recs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "136340", market: instrument.MarketKRXETF, fromDate: from, toDate: dual[len(dual)-1].Bar.Date, kisDualBars: dual,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out []w2etfPayout
	for _, r := range recs {
		if r.CorpAction.ActionKind != "CASH_DIVIDEND" || r.CorpAction.Provenance != "derived" {
			t.Fatalf("expected only derived distributions, got %+v / %+v", r, r.CorpAction)
		}
		out = append(out, w2etfPayout{date: r.Date.ISO(), won: r.CorpAction.CashPerShare.Ticks() / fixed.Scale})
	}
	return out
}

func TestW2ETFDistributionAroundAZeroVolumeSessionIsDatedByTheFactorOfItsRow(t *testing.T) {
	t.Parallel()
	etf := instrument.MarketKRXETF
	d := func(day int) timeline.Date { return timeline.MakeDate(2013, time.December, day) }
	row := func(day int, closeWon, volume, adjWon int64) kis.DualDailyBar {
		return wp5Dual(t, "136340", etf, d(day), closeWon, closeWon, closeWon, closeWon, volume, adjWon)
	}
	exAfterIdle := []kis.DualDailyBar{row(4, 102_580, 20, 76_281), row(5, 102_620, 0, 76_310), row(6, 101_040, 56, 76_318), row(9, 101_050, 30, 76_326)}
	exAfterTwoIdle := []kis.DualDailyBar{row(3, 102_580, 20, 76_281), row(4, 102_600, 0, 76_296), row(5, 102_620, 0, 76_310), row(6, 101_040, 56, 76_318)}
	exOnIdle := []kis.DualDailyBar{row(4, 102_580, 20, 76_281), row(5, 101_040, 0, 76_318), row(6, 101_050, 56, 76_326)}
	for _, c := range []struct {
		name string
		dual []kis.DualDailyBar
		from timeline.Date
		want []w2etfPayout
	}{
		{"ex_date_after_one_idle_session", exAfterIdle, d(4), []w2etfPayout{{"2013-12-06", 1_591}}},
		{"ex_date_after_two_idle_sessions", exAfterTwoIdle, d(3), []w2etfPayout{{"2013-12-06", 1_591}}},
		{"ex_date_on_the_idle_session", exOnIdle, d(4), []w2etfPayout{{"2013-12-05", 1_589}}},
		{"window_opens_on_the_ex_date", exAfterIdle, d(6), []w2etfPayout{{"2013-12-06", 1_591}}},
		{"ex_date_on_an_idle_session_before_the_window", exOnIdle, d(6), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := w2etfDerivedPayouts(t, c.dual, c.from); !slices.Equal(got, c.want) {
				t.Fatalf("derived distributions %v, want %v", got, c.want)
			}
		})
	}
}

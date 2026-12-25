package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func w2ReverseSplit(effective timeline.Date) []opendart.CorpActionEvent {
	return []opendart.CorpActionEvent{{
		RceptNo:       "20241101000001",
		RceptDate:     timeline.MakeDate(2024, time.November, 1),
		StockCode:     "005930",
		Kind:          opendart.ActionSplit,
		EffectiveDate: effective,
		Num:           1,
		Den:           10,
	}}
}

func w2HaltedReverseSplitBars(t *testing.T) []kis.DualDailyBar {
	kospi := spec.BoardKOSPI
	d := func(day int) timeline.Date { return timeline.MakeDate(2024, time.December, day) }
	return []kis.DualDailyBar{
		wp5Dual(t, "005930", kospi, d(23), 188_000, 188_000, 188_000, 188_000, 100, 1_880_000),
		wp5Dual(t, "005930", kospi, d(24), 188_000, 188_000, 188_000, 188_000, 0, 1_880_000),
		wp5Dual(t, "005930", kospi, d(26), 188_000, 188_000, 188_000, 188_000, 0, 1_880_000),
		wp5Dual(t, "005930", kospi, d(27), 1_900_000, 1_901_000, 1_900_000, 1_900_000, 23_115, 1_900_000),
	}
}

func TestW2FractionalSplitDuringHaltPricesCashInLieuAtFirstTradableOpen(t *testing.T) {
	t.Parallel()
	dual := w2HaltedReverseSplitBars(t)
	_, recs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI,
		fromDate: dual[0].Bar.Date, toDate: dual[3].Bar.Date, kisDualBars: dual, dartActions: w2ReverseSplit(dual[1].Bar.Date),
	})
	if err != nil {
		t.Fatal(err)
	}
	splits := wp5CorpRecords(recs, timeline.CorpActionSplit)
	if len(splits) != 1 || splits[0].Payload.CashPerShare.Cmp(wp5Price(t, 1_900_000)) != 0 {
		t.Fatalf("expected one SPLIT priced at the 1900000 KRW resumption open instead of the halted pre-split 188000, got %s %+v", fixed.FormatInt128(splits[0].Payload.CashPerShare), recs)
	}
}

func TestW2FractionalSplitWithOnlyHaltedBarsFailsClosed(t *testing.T) {
	t.Parallel()
	dual := w2HaltedReverseSplitBars(t)[:3]
	_, recs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI,
		fromDate: dual[0].Bar.Date, toDate: dual[2].Bar.Date, kisDualBars: dual, dartActions: w2ReverseSplit(dual[1].Bar.Date),
	})
	if !errors.Is(err, ErrSurvivorshipGap) {
		t.Fatalf("expected a halted-only tail to leave the fractional SPLIT without a cash-in-lieu price, got err=%v recs=%+v", err, recs)
	}
	for _, want := range []string{"005930", "2024-12-24", "tradable"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("expected the error to mention %q, got %v", want, err)
		}
	}
}

package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2FactorCase struct {
	symbol string
	bars   []kis.DualDailyBar
	filed  []opendart.CorpActionEvent
}

func (c w2FactorCase) reconcile() ([]streamjsonl.Record, error) {
	_, recs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: c.symbol, market: instrument.MarketKRXKOSPI,
		fromDate: c.bars[0].Bar.Date, toDate: c.bars[len(c.bars)-1].Bar.Date, kisDualBars: c.bars, dartActions: c.filed,
	})
	return recs, err
}

func w2Bar(t *testing.T, sym string, d timeline.Date, raw, vol, adj int64) kis.DualDailyBar {
	t.Helper()
	return wp5Dual(t, sym, instrument.MarketKRXKOSPI, d, raw, raw, raw, raw, vol, adj)
}

func w2Filed(sym string, kind opendart.CorpActionKind, d timeline.Date, num, den int64) opendart.CorpActionEvent {
	return opendart.CorpActionEvent{RceptNo: "20150101000001", StockCode: sym, Kind: kind, EffectiveDate: d, Num: num, Den: den}
}

func w2MarchDay(day int) timeline.Date { return timeline.MakeDate(2024, time.March, day) }

func TestW2ExplainedKISFactorStepsPass(t *testing.T) {
	t.Parallel()
	d := w2MarchDay
	rights := w2Filed("005930", opendart.ActionRightsIssue, d(12), 1, 2)
	rights.CashPerShare = wp5Price(t, 7_000)
	cases := map[string]w2FactorCase{
		"treasury_shares_shrink_a_bonus_issue_factor": {
			symbol: "085370",
			bars:   []kis.DualDailyBar{w2Bar(t, "085370", d(11), 29_500, 1_000, 15_000), w2Bar(t, "085370", d(12), 14_600, 1_000, 14_600)},
			filed:  []opendart.CorpActionEvent{w2Filed("085370", opendart.ActionSplit, d(12), 2, 1)},
		},
		"rights_factor_below_the_full_dilution": {
			symbol: "005930",
			bars:   []kis.DualDailyBar{w2Bar(t, "005930", d(11), 10_000, 1_000, 9_000), w2Bar(t, "005930", d(12), 9_100, 1_000, 9_100)},
			filed:  []opendart.CorpActionEvent{rights},
		},
		"filed_split_that_kis_does_not_adjust": {
			symbol: "115390",
			bars: []kis.DualDailyBar{
				w2Bar(t, "115390", timeline.MakeDate(2023, time.October, 16), 5_950, 1_000, 5_999),
				w2Bar(t, "115390", timeline.MakeDate(2023, time.October, 18), 5_950, 0, 5_999),
				w2Bar(t, "115390", timeline.MakeDate(2023, time.November, 3), 5_950, 0, 5_999),
				w2Bar(t, "115390", timeline.MakeDate(2023, time.November, 6), 6_030, 1_000, 6_030),
			},
			filed: []opendart.CorpActionEvent{w2Filed("115390", opendart.ActionSplit, timeline.MakeDate(2023, time.October, 18), 43_326_411, 50_200_444)},
		},
		"filed_split_on_a_flat_factor": {
			symbol: "119860",
			bars:   []kis.DualDailyBar{w2Bar(t, "119860", d(11), 14_100, 1_000, 14_100), w2Bar(t, "119860", d(12), 14_200, 1_000, 14_200)},
			filed:  []opendart.CorpActionEvent{w2Filed("119860", opendart.ActionSplit, d(12), 46_747_183, 48_192_972)},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			recs, err := tc.reconcile()
			if err != nil {
				t.Fatal(err)
			}
			if len(recs) != 1 || recs[0].Date != tc.filed[0].EffectiveDate || recs[0].CorpAction.Provenance != "" {
				t.Fatalf("expected only the filed action, got %+v", recs)
			}
		})
	}
}

func TestW2UnexplainedKISFactorStepsFailClosed(t *testing.T) {
	t.Parallel()
	d := w2MarchDay
	reverse := func(day int) []opendart.CorpActionEvent {
		return []opendart.CorpActionEvent{w2Filed("005930", opendart.ActionSplit, d(day), 1, 10)}
	}
	haltedReverse := []kis.DualDailyBar{
		w2Bar(t, "005930", d(11), 1_000, 1_000, 10_000),
		w2Bar(t, "005930", d(12), 1_000, 0, 10_000),
		w2Bar(t, "005930", d(13), 10_000, 1_000, 10_000),
		w2Bar(t, "005930", d(14), 10_000, 1_000, 10_000),
		w2Bar(t, "005930", d(15), 10_000, 1_000, 10_000),
	}
	cases := map[string]struct {
		w2FactorCase
		want string
	}{
		"filed_ratio_contradicts_the_factor": {w2FactorCase{
			symbol: "005930",
			bars:   []kis.DualDailyBar{w2Bar(t, "005930", d(11), 50_000, 1_000, 10_000), w2Bar(t, "005930", d(12), 10_000, 1_000, 10_000)},
			filed:  []opendart.CorpActionEvent{w2Filed("005930", opendart.ActionSplit, d(12), 2, 1)},
		}, "2024-03-12"},
		"unfiled_step_of_078520_on_the_2015_year_end_ex_date": {w2FactorCase{
			symbol: "078520",
			bars: []kis.DualDailyBar{
				w2Bar(t, "078520", timeline.MakeDate(2015, time.December, 28), 25_500, 1_000, 20_368),
				w2Bar(t, "078520", timeline.MakeDate(2015, time.December, 29), 23_450, 1_000, 20_543),
			},
		}, "2015-12-29"},
		"unfiled_step_across_a_halt_beyond_the_resumption_auction": {w2FactorCase{
			symbol: "005930",
			bars:   []kis.DualDailyBar{w2Bar(t, "005930", d(11), 33_500, 1_000, 10_000), w2Bar(t, "005930", d(12), 33_500, 0, 10_000), w2Bar(t, "005930", d(13), 10_000, 1_000, 10_000)},
		}, "2024-03-13"},
		"rights_cannot_explain_more_than_full_dilution": {w2FactorCase{
			symbol: "005930",
			bars:   []kis.DualDailyBar{w2Bar(t, "005930", d(11), 10_000, 1_000, 6_000), w2Bar(t, "005930", d(12), 6_100, 1_000, 6_100)},
			filed:  []opendart.CorpActionEvent{w2Filed("005930", opendart.ActionRightsIssue, d(12), 1, 10)},
		}, "2024-03-12"},
		"filed_split_dated_after_the_factor_step":  {w2FactorCase{symbol: "005930", bars: haltedReverse, filed: reverse(14)}, "2024-03-14"},
		"filed_split_dated_before_the_factor_step": {w2FactorCase{symbol: "005930", bars: haltedReverse, filed: reverse(11)}, "2024-03-11"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			recs, err := tc.reconcile()
			if !errors.Is(err, ErrUnmappedKISAdjFactorJump) {
				t.Fatalf("expected ErrUnmappedKISAdjFactorJump, got err=%v recs=%+v", err, recs)
			}
			if !strings.Contains(err.Error(), tc.symbol) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected the error to name %s and %s, got %v", tc.symbol, tc.want, err)
			}
		})
	}
}

func TestW2UnrelatedFiledSplitNearADerivedSplitIsNotAConflict(t *testing.T) {
	t.Parallel()
	d := w2MarchDay
	tc := w2FactorCase{
		symbol: "119860",
		bars: []kis.DualDailyBar{
			w2Bar(t, "119860", d(11), 14_000, 1_000, 7_000),
			w2Bar(t, "119860", d(12), 7_000, 1_000, 7_000),
			w2Bar(t, "119860", d(13), 7_000, 1_000, 7_000),
		},
		filed: []opendart.CorpActionEvent{w2Filed("119860", opendart.ActionSplit, d(13), 46_747_183, 48_192_972)},
	}
	recs, err := tc.reconcile()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("expected the derived 2:1 SPLIT and the filed cancellation, got %+v", recs)
	}
}

func TestW2CollectReportsEverySymbolThatFailsToReconcile(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	symbols := []string{"018670", "078520"}
	for _, sym := range symbols {
		m.corpCodes[sym] = "00" + sym
		rows := wp5FlatRows(w2MarchDay(11), w2MarchDay(15), 25_000)
		for i := range rows[:2] {
			rows[i].adjClose = 24_000
		}
		m.kisRows[sym] = rows
	}
	srv := m.start()
	dir := t.TempDir()
	err := runCollectWithEnv([]string{
		"--from=20240311",
		"--to=20240315",
		"--detail-ty=",
		"--symbols=018670:KRX_KOSPI,078520:KRX_KOSPI",
		"--kis",
		"--out-dir=" + filepath.Join(dir, "out"),
		"--stream-out=" + filepath.Join(dir, "s.jsonl"),
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if !errors.Is(err, ErrUnmappedKISAdjFactorJump) {
		t.Fatalf("expected unfiled factor steps to fail collect, got %v", err)
	}
	for _, sym := range symbols {
		if !strings.Contains(err.Error(), sym+" 2024-03-13") {
			t.Fatalf("expected %s in the combined error, got %v", sym, err)
		}
	}
}

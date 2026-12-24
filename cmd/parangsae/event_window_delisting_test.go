package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const consolidationMarketMap = `{"005930":{"market":"KRX_KOSPI","is_delisted":true,"delist_date":"2024-09-25","cash_per_share":"100000"}}`

func consolidatedThenDelistedRun(t *testing.T, haltFrom, stepOn, resumeOn timeline.Date) *w2SelectionRun {
	t.Helper()
	run := newW2SelectionRun(t, w2Filing("005930", "공개매수신고서", "20240305000001"))
	delisted := timeline.MakeDate(2024, time.September, 25)
	rows := wp5FlatRows(timeline.MakeDate(2024, time.January, 2), delisted.AddDays(-1), 100_000)
	for i := range rows {
		r := &rows[i]
		if r.date.Before(stepOn) {
			r.open, r.high, r.low, r.rawClose = 10_000, 10_000, 10_000, 10_000
		}
		if !r.date.Before(haltFrom) && r.date.Before(resumeOn) {
			r.volume = 0
		}
	}
	run.market.kisRows["005930"] = rows
	return run
}

func delistingActions(recs []streamjsonl.Record) string {
	var out []string
	for _, r := range recs {
		if r.CorpAction != nil {
			out = append(out, r.Date.ISO()+" "+r.CorpAction.ActionKind)
		}
	}
	return strings.Join(out, ", ")
}

func TestEventWindowCollectsAConsolidationJustBeforeTheDelisting(t *testing.T) {
	t.Parallel()
	step := timeline.MakeDate(2024, time.September, 23)
	run := consolidatedThenDelistedRun(t, step, step, step)
	if err := run.collect(t, "--event-window=3:5", w2MarketMap(t, consolidationMarketMap)); err != nil {
		t.Fatal(err)
	}
	recs := wp5ReadStream(t, run.stream)
	if got, want := delistingActions(recs), "2024-09-23 SPLIT, 2024-09-25 DELIST"; got != want {
		t.Fatalf("a holder is paid per consolidated share only when the consolidation is in the stream: got %q, want %q", got, want)
	}
	if split := wp5CorpRecords(recs, "SPLIT")[0].CorpAction; split.Num != 1 || split.Den != 10 {
		t.Fatalf("expected a 1/10 consolidation, got %d/%d", split.Num, split.Den)
	}
	if dates := wp5BarDates(recs, "005930"); !slices.Contains(dates, "2024-09-24") {
		t.Fatalf("expected the last sessions before the delisting to be collected, got %v", dates)
	}
}

func TestEventWindowRefusesAConsolidationHiddenBetweenTheLastWindowAndTheDelisting(t *testing.T) {
	t.Parallel()
	step := timeline.MakeDate(2024, time.June, 3)
	run := consolidatedThenDelistedRun(t, step, step, step)
	err := run.collect(t, "--event-window=3:5", w2MarketMap(t, consolidationMarketMap))
	if !errors.Is(err, ErrUnmappedKISAdjFactorJump) || !strings.Contains(err.Error(), "2024-03-12") {
		t.Fatalf("a delisting paid in consolidated shares must not be booked on unconsolidated ones, got %v", err)
	}
	w2RequireNoStream(t, run.stream)
}

func TestEventWindowOpeningInsideTheHaltOfAConsolidationFailsClosedUntilWidened(t *testing.T) {
	t.Parallel()
	run := consolidatedThenDelistedRun(t, timeline.MakeDate(2024, time.September, 9), timeline.MakeDate(2024, time.September, 23), timeline.MakeDate(2024, time.September, 24))
	marketMap := w2MarketMap(t, consolidationMarketMap)
	err := run.collect(t, "--event-window=3:5", marketMap)
	if !errors.Is(err, ErrUnmappedKISAdjFactorJump) || !strings.Contains(err.Error(), "2024-03-12") || !strings.Contains(err.Error(), "2024-09-24") {
		t.Fatalf("expected the first trade after the halt to be compared with the last collected trade, got %v", err)
	}
	w2RequireNoStream(t, run.stream)
	if err := run.collect(t, "--event-window=20:5", marketMap); err != nil {
		t.Fatalf("a window that opens before the halt must see the consolidation: %v", err)
	}
	if got, want := delistingActions(wp5ReadStream(t, run.stream)), "2024-09-24 SPLIT, 2024-09-25 DELIST"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

type delistingCase struct {
	bars  []kis.DualDailyBar
	filed []opendart.CorpActionEvent
	spans []sessionSpan
}

func (c delistingCase) reconcile(t *testing.T) ([]streamjsonl.Record, error) {
	t.Helper()
	_, recs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", market: instrument.MarketKRXKOSPI, fromDate: w2MarchDay(4), toDate: w2MarchDay(29),
		kisDualBars: c.bars, dartActions: c.filed, spans: c.spans,
		delist: DelistInfo{IsDelisted: true, DelistDate: w2MarchDay(25), CashPerShare: wp5Price(t, 100_000)},
	})
	return recs, err
}

func filedConsolidation(t *testing.T, day int, den int64) []opendart.CorpActionEvent {
	t.Helper()
	consolidation := w2Filed("005930", opendart.ActionSplit, w2MarchDay(day), 1, den)
	consolidation.CashPerShare = wp5Price(t, 100_000)
	return []opendart.CorpActionEvent{consolidation}
}

func TestDelistingInUnitsOfAnUnseenConsolidationFailsClosed(t *testing.T) {
	t.Parallel()
	bar := func(day int, raw, vol, adj int64) kis.DualDailyBar {
		return w2Bar(t, "005930", w2MarchDay(day), raw, vol, adj)
	}
	twoWindows := []sessionSpan{{From: w2MarchDay(4), To: w2MarchDay(8)}, {From: w2MarchDay(18), To: w2MarchDay(29)}}
	oldUnits := []kis.DualDailyBar{bar(11, 10_000, 1_000, 100_000), bar(12, 10_000, 1_000, 100_000)}
	for name, tc := range map[string]delistingCase{
		"consolidation_after_the_last_bar":                                {bars: oldUnits},
		"one_for_two_consolidation_after_the_last_bar":                    {bars: []kis.DualDailyBar{bar(12, 10_000, 1_000, 20_000)}},
		"consolidation_in_a_halt_that_never_ends":                         {bars: append(slices.Clone(oldUnits), bar(13, 10_000, 0, 100_000), bar(14, 100_000, 0, 100_000))},
		"filed_ratio_contradicts_the_factor":                              {bars: oldUnits, filed: filedConsolidation(t, 14, 2)},
		"filed_consolidation_not_booked_before_payment":                   {bars: oldUnits, filed: filedConsolidation(t, 25, 10)},
		"last_trade_without_an_adjusted_close_after_a_trade_in_old_units": {bars: []kis.DualDailyBar{oldUnits[0], bar(12, 10_000, 1_000, 0)}},
		"only_trade_without_an_adjusted_close":                            {bars: []kis.DualDailyBar{bar(12, 10_000, 1_000, 0)}},
		"only_trade_without_an_adjusted_close_then_a_halted_row":          {bars: []kis.DualDailyBar{bar(12, 10_000, 1_000, 0), bar(13, 100_000, 0, 100_000)}},
		"no_adjusted_close_in_the_last_window_after_a_trade_in_old_units": {spans: twoWindows, bars: []kis.DualDailyBar{
			bar(5, 10_000, 1_000, 100_000), bar(18, 10_000, 1_000, 0),
		}},
		"no_adjusted_close_in_any_window": {spans: twoWindows, bars: []kis.DualDailyBar{
			bar(5, 10_000, 1_000, 0), bar(18, 10_000, 1_000, 0),
		}},
		"no_adjusted_close_on_the_only_trade_before_a_window_without_trades": {spans: twoWindows, bars: []kis.DualDailyBar{
			bar(5, 10_000, 1_000, 0), bar(18, 100_000, 0, 100_000),
		}},
		"no_adjusted_close_in_a_middle_window_before_one_that_opens_in_the_halt": {
			spans: []sessionSpan{{From: w2MarchDay(4), To: w2MarchDay(8)}, {From: w2MarchDay(11), To: w2MarchDay(13)}, {From: w2MarchDay(18), To: w2MarchDay(29)}},
			bars: []kis.DualDailyBar{
				bar(5, 10_000, 1_000, 100_000), bar(12, 10_000, 1_000, 0), bar(18, 10_000, 0, 100_000), bar(19, 100_000, 0, 100_000), bar(20, 100_000, 1_000, 100_000),
			},
		},
		"next_window_opens_in_the_halt": {spans: twoWindows, bars: []kis.DualDailyBar{
			bar(5, 10_000, 1_000, 100_000), bar(18, 10_000, 0, 100_000), bar(19, 100_000, 0, 100_000), bar(20, 100_000, 1_000, 100_000),
		}},
		"next_window_opens_in_the_halt_of_a_one_for_two_consolidation": {spans: twoWindows, bars: []kis.DualDailyBar{
			bar(5, 10_000, 1_000, 20_000), bar(18, 10_000, 0, 20_000), bar(19, 20_000, 0, 20_000), bar(20, 20_000, 1_000, 20_000),
		}},
		"earlier_window_closes_in_the_halt": {spans: twoWindows, bars: []kis.DualDailyBar{
			bar(5, 10_000, 1_000, 100_000), bar(6, 10_000, 0, 100_000), bar(7, 100_000, 0, 100_000), bar(18, 100_000, 1_000, 100_000),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			recs, err := tc.reconcile(t)
			if !errors.Is(err, ErrUnmappedKISAdjFactorJump) || !strings.Contains(err.Error(), "005930") {
				t.Fatalf("expected ErrUnmappedKISAdjFactorJump for 005930, got err=%v actions=%q", err, delistingActions(recs))
			}
		})
	}
}

func TestDelistingInUnitsOfTheCollectedSharesIsBooked(t *testing.T) {
	t.Parallel()
	bar := func(day int, raw, vol, adj int64) kis.DualDailyBar {
		return w2Bar(t, "005930", w2MarchDay(day), raw, vol, adj)
	}
	for name, tc := range map[string]struct {
		delistingCase
		want string
	}{
		"no_consolidation": {delistingCase{bars: []kis.DualDailyBar{bar(12, 100_000, 1_000, 100_000)}}, "2024-03-25 DELIST"},
		"filed_consolidation_after_the_last_bar": {delistingCase{
			bars: []kis.DualDailyBar{bar(12, 10_000, 1_000, 100_000)}, filed: filedConsolidation(t, 14, 10),
		}, "2024-03-14 SPLIT, 2024-03-25 DELIST"},
		"next_window_opens_in_the_halt_of_a_filed_consolidation": {delistingCase{
			spans: []sessionSpan{{From: w2MarchDay(4), To: w2MarchDay(8)}, {From: w2MarchDay(18), To: w2MarchDay(29)}},
			bars: []kis.DualDailyBar{
				bar(5, 10_000, 1_000, 100_000), bar(18, 10_000, 0, 100_000), bar(19, 100_000, 0, 100_000), bar(20, 100_000, 1_000, 100_000),
			},
			filed: filedConsolidation(t, 20, 10),
		}, "2024-03-20 SPLIT, 2024-03-25 DELIST"},
		"last_trade_without_an_adjusted_close_after_a_trade_in_final_units": {delistingCase{bars: []kis.DualDailyBar{
			bar(11, 100_000, 1_000, 100_000), bar(12, 100_000, 1_000, 0),
		}}, "2024-03-25 DELIST"},
		"halted_rows_without_any_trade": {delistingCase{bars: []kis.DualDailyBar{bar(12, 10_000, 0, 0)}}, "2024-03-25 DELIST"},
		"halt_before_the_first_collected_trade_cannot_hide_a_holding": {delistingCase{bars: []kis.DualDailyBar{
			bar(4, 10_000, 0, 100_000), bar(5, 100_000, 0, 100_000), bar(6, 100_000, 1_000, 100_000),
		}}, "2024-03-25 DELIST"},
	} {
		t.Run(name, func(t *testing.T) {
			recs, err := tc.reconcile(t)
			if err != nil {
				t.Fatal(err)
			}
			if got := delistingActions(recs); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

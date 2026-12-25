package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

const consolidationMarketMap = `{"005930":{"market":"KRX_KOSPI","is_delisted":true,"delist_date":"2024-09-25","cash_per_share":"100000"}}`

type ewSelectionRun struct {
	market   *wp5Market
	outDir   string
	cacheDir string
	manifest string
	logs     bytes.Buffer
}

func newEWSelectionRun(t *testing.T, filings ...opendart.ListItem) *ewSelectionRun {
	t.Helper()
	dir := t.TempDir()
	run := &ewSelectionRun{
		market:   newWP5Market(t),
		outDir:   filepath.Join(dir, "out"),
		cacheDir: filepath.Join(dir, "cache"),
		manifest: filepath.Join(dir, "out", "manifest.json"),
	}
	run.market.filings = filings
	for _, f := range filings {
		run.market.corpCodes[f.StockCode] = f.CorpCode
	}
	return run
}

func (run *ewSelectionRun) collect(t *testing.T, extra ...string) error {
	t.Helper()
	args := []string{
		"--cache-dir=" + run.cacheDir,
		"--from=20240102",
		"--to=20241231",
		"--detail-ty=D004",
		"--kis",
		"--out-dir=" + run.outDir,
		"--manifest-out=" + run.manifest,
	}
	srv := run.market.start()
	return runCollectWithEnv(append(args, extra...), wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(&run.logs))
}

func ewMarketMap(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "market_map.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return "--market-map=" + p
}

func ewRequireNoManifest(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest must not be written: %v", err)
	}
}

func ewFiling(sym, reportName, rceptNo string) opendart.ListItem {
	return opendart.ListItem{
		CorpCls: "Y", CorpName: "회사" + sym, CorpCode: "00" + sym, StockCode: sym,
		ReportNm: reportName, RceptNo: rceptNo, RceptDt: rceptNo[:8],
	}
}

func ewPrice(t *testing.T, won int64) fixed.Int128 {
	t.Helper()
	px, err := fixed.Int128FromInt(won)
	if err != nil {
		t.Fatal(err)
	}
	return px
}

func ewMarchDay(day int) timeline.Date {
	return timeline.MakeDate(2024, time.March, day)
}

func ewBar(t *testing.T, sym string, d timeline.Date, raw, vol, adj int64) kis.DualDailyBar {
	t.Helper()
	return wp5Dual(t, sym, spec.BoardKOSPI, d, raw, raw, raw, raw, vol, adj)
}

func ewFiled(sym string, kind opendart.CorpActionKind, d timeline.Date, num, den int64) opendart.CorpActionEvent {
	return opendart.CorpActionEvent{RceptNo: "20150101000001", StockCode: sym, Kind: kind, EffectiveDate: d, Num: num, Den: den}
}

func consolidatedThenDelistedRun(t *testing.T, haltFrom, stepOn, resumeOn timeline.Date) *ewSelectionRun {
	t.Helper()
	run := newEWSelectionRun(t, ewFiling("005930", "공개매수신고서", "20240305000001"))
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

func delistingActionSummary(recs []reconciledCorpAction) string {
	var out []string
	for _, r := range recs {
		out = append(out, r.Date.ISO()+" "+strings.ToUpper(r.Payload.Kind.String()))
	}
	return strings.Join(out, ", ")
}

func delistingFactSummary(facts []timeline.Fact) string {
	var out []string
	for _, f := range facts {
		if f.Kind != timeline.FactCorpAction {
			continue
		}
		if ca, ok := f.CorpActionData(); ok {
			d := timeline.DateFromKSTMicros(timeline.UtcMicros(f.TS.SourceAvailable))
			out = append(out, d.ISO()+" "+strings.ToUpper(ca.Kind.String()))
		}
	}
	return strings.Join(out, ", ")
}

func TestEventWindowCollectsAConsolidationJustBeforeTheDelisting(t *testing.T) {
	t.Parallel()
	step := timeline.MakeDate(2024, time.September, 23)
	run := consolidatedThenDelistedRun(t, step, step, step)
	if err := run.collect(t, "--event-window=3:5", ewMarketMap(t, consolidationMarketMap)); err != nil {
		t.Fatal(err)
	}
	facts, meta := wp5ReadManifestFacts(t, run.manifest)
	if got, want := delistingFactSummary(facts), "2024-09-23 SPLIT, 2024-09-25 DELIST"; got != want {
		t.Fatalf("a holder is paid per consolidated share only when the consolidation is in the stream: got %q, want %q", got, want)
	}
	splits := wp5CorpActionFacts(facts, timeline.CorpActionSplit)
	if len(splits) == 0 {
		t.Fatalf("expected split corp action in manifest facts")
	}
	if ca, ok := splits[0].CorpActionData(); !ok || ca.Num != 1 || ca.Den != 10 {
		t.Fatalf("expected a 1/10 consolidation, got %+v", ca)
	}
	if dates := wp5BarDates(facts, meta.Interner, "005930"); !slices.Contains(dates, "2024-09-24") {
		t.Fatalf("expected the last sessions before the delisting to be collected, got %v", dates)
	}
}

func TestEventWindowRefusesAConsolidationHiddenBetweenTheLastWindowAndTheDelisting(t *testing.T) {
	t.Parallel()
	step := timeline.MakeDate(2024, time.June, 3)
	run := consolidatedThenDelistedRun(t, step, step, step)
	err := run.collect(t, "--event-window=3:5", ewMarketMap(t, consolidationMarketMap))
	if !errors.Is(err, ErrUnmappedKISAdjFactorJump) || !strings.Contains(err.Error(), "2024-03-12") {
		t.Fatalf("a delisting paid in consolidated shares must not be booked on unconsolidated ones, got %v", err)
	}
	ewRequireNoManifest(t, run.manifest)
}

func TestEventWindowOpeningInsideTheHaltOfAConsolidationFailsClosedUntilWidened(t *testing.T) {
	t.Parallel()
	run := consolidatedThenDelistedRun(t, timeline.MakeDate(2024, time.September, 9), timeline.MakeDate(2024, time.September, 23), timeline.MakeDate(2024, time.September, 24))
	marketMap := ewMarketMap(t, consolidationMarketMap)
	err := run.collect(t, "--event-window=3:5", marketMap)
	if !errors.Is(err, ErrUnmappedKISAdjFactorJump) || !strings.Contains(err.Error(), "2024-03-12") || !strings.Contains(err.Error(), "2024-09-24") {
		t.Fatalf("expected the first trade after the halt to be compared with the last collected trade, got %v", err)
	}
	ewRequireNoManifest(t, run.manifest)
	if err := run.collect(t, "--event-window=20:5", marketMap); err != nil {
		t.Fatalf("a window that opens before the halt must see the consolidation: %v", err)
	}
	facts, _ := wp5ReadManifestFacts(t, run.manifest)
	if got, want := delistingFactSummary(facts), "2024-09-24 SPLIT, 2024-09-25 DELIST"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

type delistingCase struct {
	bars  []kis.DualDailyBar
	filed []opendart.CorpActionEvent
	spans []sessionSpan
}

func (c delistingCase) reconcile(t *testing.T) ([]reconciledCorpAction, error) {
	t.Helper()
	_, recs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: "005930", board: spec.BoardKOSPI, fromDate: ewMarchDay(4), toDate: ewMarchDay(29),
		kisDualBars: c.bars, dartActions: c.filed, spans: c.spans,
		delist: DelistInfo{IsDelisted: true, DelistDate: ewMarchDay(25), CashPerShare: ewPrice(t, 100_000)},
	})
	return recs, err
}

func filedConsolidation(day int, den int64) []opendart.CorpActionEvent {
	consolidation := ewFiled("005930", opendart.ActionSplit, ewMarchDay(day), 1, den)
	consolidation.CashPerShare = ewPrice(&testing.T{}, 100_000)
	return []opendart.CorpActionEvent{consolidation}
}

func TestDelistingInUnitsOfAnUnseenConsolidationFailsClosed(t *testing.T) {
	t.Parallel()
	bar := func(day int, raw, vol, adj int64) kis.DualDailyBar {
		return ewBar(t, "005930", ewMarchDay(day), raw, vol, adj)
	}
	twoWindows := []sessionSpan{{From: ewMarchDay(4), To: ewMarchDay(8)}, {From: ewMarchDay(18), To: ewMarchDay(29)}}
	oldUnits := []kis.DualDailyBar{bar(11, 10_000, 1_000, 100_000), bar(12, 10_000, 1_000, 100_000)}
	for name, tc := range map[string]delistingCase{
		"consolidation_after_the_last_bar":                                {bars: oldUnits},
		"one_for_two_consolidation_after_the_last_bar":                    {bars: []kis.DualDailyBar{bar(12, 10_000, 1_000, 20_000)}},
		"consolidation_in_a_halt_that_never_ends":                         {bars: append(slices.Clone(oldUnits), bar(13, 10_000, 0, 100_000), bar(14, 100_000, 0, 100_000))},
		"filed_ratio_contradicts_the_factor":                              {bars: oldUnits, filed: filedConsolidation(14, 2)},
		"filed_consolidation_not_booked_before_payment":                   {bars: oldUnits, filed: filedConsolidation(25, 10)},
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
			spans: []sessionSpan{{From: ewMarchDay(4), To: ewMarchDay(8)}, {From: ewMarchDay(11), To: ewMarchDay(13)}, {From: ewMarchDay(18), To: ewMarchDay(29)}},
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
				t.Fatalf("expected ErrUnmappedKISAdjFactorJump for 005930, got err=%v actions=%q", err, delistingActionSummary(recs))
			}
		})
	}
}

func TestDelistingInUnitsOfTheCollectedSharesIsBooked(t *testing.T) {
	t.Parallel()
	bar := func(day int, raw, vol, adj int64) kis.DualDailyBar {
		return ewBar(t, "005930", ewMarchDay(day), raw, vol, adj)
	}
	for name, tc := range map[string]struct {
		delistingCase
		want string
	}{
		"no_consolidation": {delistingCase{bars: []kis.DualDailyBar{bar(12, 100_000, 1_000, 100_000)}}, "2024-03-25 DELIST"},
		"filed_consolidation_after_the_last_bar": {delistingCase{
			bars: []kis.DualDailyBar{bar(12, 10_000, 1_000, 100_000)}, filed: filedConsolidation(14, 10),
		}, "2024-03-14 SPLIT, 2024-03-25 DELIST"},
		"next_window_opens_in_the_halt_of_a_filed_consolidation": {delistingCase{
			spans: []sessionSpan{{From: ewMarchDay(4), To: ewMarchDay(8)}, {From: ewMarchDay(18), To: ewMarchDay(29)}},
			bars: []kis.DualDailyBar{
				bar(5, 10_000, 1_000, 100_000), bar(18, 10_000, 0, 100_000), bar(19, 100_000, 0, 100_000), bar(20, 100_000, 1_000, 100_000),
			},
			filed: filedConsolidation(20, 10),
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
			if got := delistingActionSummary(recs); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

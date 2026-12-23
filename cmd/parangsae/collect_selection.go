package main

import (
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const maxEventWindowSessions = 2_500

var ErrNoFilingForEventWindow = errors.New("collect: --event-window symbol has no matching filing to collect bars around")

type sessionSpan struct {
	From timeline.Date `json:"from"`
	To   timeline.Date `json:"to"`
}

type eventWindow struct {
	before int
	after  int
}

type collectSelection struct {
	reportName *regexp.Regexp
	window     eventWindow
}

func (w eventWindow) enabled() bool { return w.after > 0 }

func (w eventWindow) around(d timeline.Date) sessionSpan {
	return sessionSpan{
		From: instrument.AddKRXTradingDays(instrument.PrevOrSameKRXTradingDay(d), -w.before),
		To:   instrument.AddKRXTradingDays(instrument.NextOrSameKRXTradingDay(d), w.after),
	}
}

func parseEventWindow(raw string) (eventWindow, error) {
	if raw == "" {
		return eventWindow{}, nil
	}
	beforeRaw, afterRaw, ok := strings.Cut(raw, ":")
	before, beforeErr := strconv.Atoi(beforeRaw)
	after, afterErr := strconv.Atoi(afterRaw)
	inRange := min(before, after) >= 1 && max(before, after) <= maxEventWindowSessions
	if !ok || beforeErr != nil || afterErr != nil || !inRange {
		return eventWindow{}, fmt.Errorf("invalid --event-window %q: want BEFORE:AFTER KRX sessions, each in 1..%d", raw, maxEventWindowSessions)
	}
	return eventWindow{before: before, after: after}, nil
}

func parseCollectSelection(opt collectOptions, logger *slog.Logger) (collectSelection, error) {
	var sel collectSelection
	var err error
	if opt.reportNameRegex != "" {
		if sel.reportName, err = regexp.Compile(opt.reportNameRegex); err != nil {
			err = fmt.Errorf("invalid --report-name-regex: %w", err)
		}
	}
	if err == nil {
		sel.window, err = parseEventWindow(opt.eventWindow)
	}
	if err == nil && sel.window.enabled() && (opt.useFChart || strings.TrimSpace(opt.krxRawDir) != "") {
		err = errors.New("--event-window collects KIS bars only and cannot be combined with --fchart or --krx-raw-dir")
	}
	if err != nil {
		logger.Error("invalid collect selection", "err", err)
		return collectSelection{}, collectExitError{code: 2, err: err}
	}
	return sel, nil
}

func (sel collectSelection) keepsReport(reportName string) bool {
	return sel.reportName == nil || sel.reportName.MatchString(strings.TrimSpace(reportName))
}

func clipSpan(s, bounds sessionSpan) (sessionSpan, bool) {
	if s.From.Before(bounds.From) {
		s.From = bounds.From
	}
	if s.To.After(bounds.To) {
		s.To = bounds.To
	}
	return s, !s.From.After(s.To)
}

func mergeSpans(spans []sessionSpan) []sessionSpan {
	sorted := slices.Clone(spans)
	slices.SortFunc(sorted, func(a, b sessionSpan) int { return a.From.Int() - b.From.Int() })
	var merged []sessionSpan
	for _, s := range sorted {
		if n := len(merged); n > 0 && !s.From.After(instrument.AddKRXTradingDays(merged[n-1].To, 1)) {
			if s.To.After(merged[n-1].To) {
				merged[n-1].To = s.To
			}
			continue
		}
		merged = append(merged, s)
	}
	return merged
}

func formatSpans(spans []sessionSpan) string {
	parts := make([]string, 0, len(spans))
	for _, s := range spans {
		parts = append(parts, s.From.ISO()+".."+s.To.ISO())
	}
	return strings.Join(parts, ",")
}

func barsInSpans[T any](bars []T, barDate func(T) timeline.Date, spans []sessionSpan) []T {
	kept := make([]T, 0, len(bars))
	for _, b := range bars {
		d := barDate(b)
		if slices.ContainsFunc(spans, func(s sessionSpan) bool { return !d.Before(s.From) && !d.After(s.To) }) {
			kept = append(kept, b)
		}
	}
	return kept
}

func (cs *collectState) finalWindow() sessionSpan {
	return sessionSpan{From: cs.bgnDate, To: cs.lastFinalSession}
}

func (cs *collectState) requiredSpans(sym string) []sessionSpan {
	if !cs.selection.window.enabled() {
		return []sessionSpan{cs.finalWindow()}
	}
	return cs.eventSpans[sym]
}

func (cs *collectState) fetchSpans(sym string) []sessionSpan {
	if !cs.selection.window.enabled() {
		return []sessionSpan{{From: cs.bgnDate, To: cs.endDate}}
	}
	return cs.eventSpans[sym]
}

func (cs *collectState) planEventWindows() error {
	anchors := make(map[string][]timeline.Date, len(cs.targetSyms))
	for _, it := range cs.matchedFilings {
		filed, err := parseFilingDate(it)
		if err != nil {
			return collectExitError{code: 1, err: err}
		}
		anchors[it.StockCode] = append(anchors[it.StockCode], filed)
	}
	var without []string
	cs.eventSpans = make(map[string][]sessionSpan, len(cs.targetSyms))
	windows := 0
	for _, sym := range cs.targetSyms {
		if len(anchors[sym]) == 0 {
			without = append(without, sym)
			continue
		}
		cs.eventSpans[sym] = cs.eventSpansAround(append(anchors[sym], cs.shareCountAnchors(sym)...))
		windows += len(cs.eventSpans[sym])
	}
	if len(without) > 0 {
		err := fmt.Errorf("%w: %s", ErrNoFilingForEventWindow, strings.Join(without, ","))
		cs.logger.Error("event window planning failed", "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.logger.Info("event windows planned; the stream has no bars between them, so AFTER must cover the longest holding period", "symbols", len(cs.eventSpans), "windows", windows, "sessions_before", cs.selection.window.before, "sessions_after", cs.selection.window.after)
	return nil
}

func (cs *collectState) eventSpansAround(anchors []timeline.Date) []sessionSpan {
	var spans []sessionSpan
	for _, d := range anchors {
		if d.Before(cs.bgnDate) || d.After(cs.endDate) {
			continue
		}
		if s, ok := clipSpan(cs.selection.window.around(d), cs.finalWindow()); ok {
			spans = append(spans, s)
		}
	}
	return mergeSpans(spans)
}

func (cs *collectState) shareCountAnchors(sym string) []timeline.Date {
	dates := filedPriceActionDates(cs.dartActionsBySym[sym])
	if delisted := cs.fileMarketMap[sym].DelistDate; !delisted.IsZero() {
		dates = append(dates, delisted)
	}
	return dates
}

func filedPriceActionDates(actions []opendart.CorpActionEvent) []timeline.Date {
	var dates []timeline.Date
	for _, ev := range actions {
		if ev.Kind == opendart.ActionSplit || ev.Kind == opendart.ActionRightsIssue {
			dates = append(dates, ev.EffectiveDate)
		}
	}
	return dates
}

func (cs *collectState) filingWindowBars(filed timeline.Date, bars []pit.MarketBar) []pit.MarketBar {
	if !cs.selection.window.enabled() {
		return bars
	}
	return barsInSpans(bars, marketBarDate, []sessionSpan{cs.selection.window.around(filed)})
}

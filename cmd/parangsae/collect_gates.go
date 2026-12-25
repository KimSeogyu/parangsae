package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrExplicitSymbolWithoutVerifiedBars = errors.New("collect: explicit --symbols entry has no verified raw bars in the window")
	ErrFChartWithoutCorpActions          = errors.New("collect: fchart-only symbol has no OpenDART corporate action history")
	ErrBarsEndMidWindow                  = errors.New("collect: bars end before the last final session of the window without a DELIST record or a --market-map delisting")
)

type filingCoverage int

const (
	filingCovered filingCoverage = iota + 1
	filingPending
	filingMissing
)

func isVerifiedSessionBar(b timeline.BarPayload) bool {
	return isBarVerifiedRaw(b) && !isBarDelisted(b) && !isBarHalted(b)
}

func filingAvailMicros(filingDate timeline.Date, filingAvail timeline.UtcMicros) timeline.UtcMicros {
	if filingAvail > 0 {
		return filingAvail
	}
	return filingDate.KSTMarketOpenMicros() + timeline.UtcMicros(spec.KRXEOD1800OffsetMicros)
}

func isFilingCoveredByVerifiedBars(bars []timeline.BarPayload, delistAvailUs timeline.UtcMicros, filingDate timeline.Date, filingAvail timeline.UtcMicros) bool {
	if !slices.ContainsFunc(bars, isVerifiedSessionBar) {
		return false
	}
	availUs := filingAvailMicros(filingDate, filingAvail)
	needNextDay := availUs >= filingDate.KSTMarketCloseMicros()
	for _, b := range bars {
		if !isVerifiedSessionBar(b) {
			continue
		}
		if b.Date.KSTMarketCloseMicros() > availUs && (!needNextDay || b.Date.After(filingDate)) {
			return true
		}
	}
	return delistAvailUs > availUs
}

func firstSessionAfterFiling(filingDate timeline.Date, availUs timeline.UtcMicros) timeline.Date {
	cal, _ := spec.CalendarByName("KRX")
	needNextDay := availUs >= filingDate.KSTMarketCloseMicros()
	d := cal.NextOrSameTradingDay(filingDate)
	for d.KSTMarketCloseMicros() <= availUs || (needNextDay && !d.After(filingDate)) {
		d = cal.AddTradingDays(d, 1)
	}
	return d
}

func (cs *collectState) classifyFilingCoverage(bars []timeline.BarPayload, delistAvailUs timeline.UtcMicros, filingDate timeline.Date, filingAvail timeline.UtcMicros) filingCoverage {
	if isFilingCoveredByVerifiedBars(bars, delistAvailUs, filingDate, filingAvail) {
		return filingCovered
	}
	if !firstSessionAfterFiling(filingDate, filingAvailMicros(filingDate, filingAvail)).After(cs.lastFinalSession) {
		return filingMissing
	}
	for _, b := range bars {
		if b.Date == cs.lastFinalSession && isVerifiedSessionBar(b) {
			return filingPending
		}
	}
	return filingMissing
}

func (cs *collectState) usesFChartTier(sym string) bool {
	return len(cs.kisBarsBySym[sym]) == 0 && len(cs.krxRawBarsBySym[sym]) == 0 && len(cs.fchartBarsBySym[sym]) > 0
}

func (cs *collectState) requireFChartEvidence(sym string) error {
	if !cs.usesFChartTier(sym) {
		return nil
	}
	if err := cs.requireFChartWindow(sym); err != nil {
		return err
	}
	return cs.requireFChartCorpActions(sym)
}

func (cs *collectState) requireFChartWindow(sym string) error {
	rec := cs.fchartRecBySym[sym]
	if rec.From.After(cs.bgnDate) || rec.To.Before(cs.lastFinalSession) {
		err := fmt.Errorf("%w: %s fchart cache collected for %s..%s does not hold %s..%s; refetch it with --fchart", ErrBarCacheWindowNotCovered, sym, rec.From.ISO(), rec.To.ISO(), cs.bgnDate.ISO(), cs.lastFinalSession.ISO())
		cs.logger.Error("fchart cache does not cover window", "symbol", sym, "err", err)
		return collectExitError{code: 1, err: err}
	}
	if final := cs.symbolFinalSession(sym, cs.bgnDate); final.Before(cs.lastFinalSession) {
		cs.logger.Warn("fchart cache was collected before the window's last final session; its bars end early", "symbol", sym, "cache_final_session", final.ISO(), "last_final_session", cs.lastFinalSession.ISO())
	}
	return nil
}

func (cs *collectState) requireFChartCorpActions(sym string) error {
	if cs.dartActionsOK[sym] {
		return nil
	}
	err := fmt.Errorf("%w: %s has only adjusted fchart bars and no OpenDART corp_code, so its split history and raw prices cannot be reconstructed", ErrFChartWithoutCorpActions, sym)
	cs.logger.Error("reconcile symbol timeline refused", "symbol", sym, "err", err)
	return collectExitError{code: 1, err: err}
}

func (cs *collectState) enforceExplicitUniverse(reconciled map[string][]timeline.BarPayload) error {
	var withoutBars []string
	for _, sym := range cs.explicitSyms {
		if !slices.ContainsFunc(reconciled[sym], isVerifiedSessionBar) {
			withoutBars = append(withoutBars, sym)
		}
	}
	if len(withoutBars) == 0 {
		return nil
	}
	err := fmt.Errorf("%w: %s", ErrExplicitSymbolWithoutVerifiedBars, strings.Join(withoutBars, ","))
	cs.logger.Error("explicit symbol universe incomplete", "err", err)
	return collectExitError{code: 1, err: err}
}

func (cs *collectState) enforceSurvivorshipGate(reconciled map[string][]timeline.BarPayload, delistAvail map[string]timeline.UtcMicros) error {
	var missing, pending []string
	for _, ld := range cs.linkedDocs {
		if _, ok := codec.DisclosureFamily(ld.Item.ReportNm); !ok {
			continue
		}
		sym := ld.Item.StockCode
		fdt, err := parseFilingDate(ld.Item)
		if err != nil {
			return collectExitError{code: 1, err: err}
		}
		desc := fmt.Sprintf("%s(corp_code=%s,corp_name=%s,rcept_no=%s,rcept_dt=%s)", sym, cs.corpCodeBySym[sym], cs.corpNameBySym[sym], ld.Item.RceptNo, fdt.Compact())
		switch cs.classifyFilingCoverage(cs.filingWindowBars(fdt, reconciled[sym]), delistAvail[sym], fdt, timeline.UtcMicros(ld.AvailableTs)) {
		case filingPending:
			pending = append(pending, desc)
		case filingMissing:
			missing = append(missing, desc)
		}
	}
	return cs.reportSurvivorshipGate(pending, missing)
}

func (cs *collectState) reportSurvivorshipGate(pending, missing []string) error {
	if len(pending) > 0 {
		cs.logger.Warn("survivorship gate pending filings: first post-filing session is not final within the window", "count", len(pending), "last_final_session", cs.lastFinalSession.ISO(), "filings", strings.Join(pending, ", "))
	}
	if len(missing) == 0 {
		return nil
	}
	err := fmt.Errorf("%w: %s", ErrSurvivorshipGap, strings.Join(missing, ", "))
	if !cs.opt.allowMissingDelisted {
		cs.logger.Error("survivorship gate blocked stream output", "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.logger.Warn("survivorship gate bypassed by --allow-missing-delisted; uncovered filings kept in dataset", "count", len(missing), "err", err)
	return nil
}

func lastBarDate(bars []timeline.BarPayload) timeline.Date {
	var last timeline.Date
	for _, b := range bars {
		if b.Date.After(last) {
			last = b.Date
		}
	}
	return last
}

func (cs *collectState) earlyBarEnds(sym string, acc *streamCollectAcc) []string {
	cal, _ := spec.CalendarByName("KRX")
	bars := acc.reconciled[sym]
	delisted := acc.delistAvail[sym] > 0 || cs.fileMarketMap[sym].HasDelist
	var early []string
	for _, span := range cs.requiredSpans(sym) {
		final := cal.PrevOrSameTradingDay(span.To)
		last := lastBarDate(barsInSpans(bars, marketBarDate, []sessionSpan{{From: cs.bgnDate, To: final}}))
		resumes := lastBarDate(bars).After(final)
		if last.IsZero() || !last.Before(final) || (delisted && !resumes) {
			continue
		}
		early = append(early, fmt.Sprintf("%s ends %s before %s", sym, last.ISO(), final.ISO()))
	}
	return early
}

func (cs *collectState) enforceBarsReachWindowEnd(acc *streamCollectAcc) error {
	var early []string
	for _, sym := range cs.targetSyms {
		early = append(early, cs.earlyBarEnds(sym, acc)...)
	}
	if len(early) == 0 {
		return nil
	}
	err := fmt.Errorf("%w: %s; add a --market-map delisting for each delisted symbol or refetch its bars", ErrBarsEndMidWindow, strings.Join(early, ", "))
	if !cs.opt.allowMissingDelisted {
		cs.logger.Error("bars end mid-window", "count", len(early), "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.logger.Warn("bars end mid-window; bypassed by --allow-missing-delisted", "count", len(early), "err", err)
	return nil
}

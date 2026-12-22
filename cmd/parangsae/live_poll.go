package main

import (
	"context"
	"errors"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

type evaluatedDisclosure struct {
	item   opendart.ListItem
	seenUs int64
	plan   liveEntryPlan
	market instrument.Market
	spot   fixed.Price
}

type parsedFiling struct {
	item   opendart.ListItem
	filing liveFiling
	parsed event.ParsedDisclosure
	market instrument.Market
}

type pollCycle struct {
	runCtx       context.Context
	ctx          context.Context
	nowUs        timeline.UtcMicros
	todayDate    timeline.Date
	todayCompact string
	windows      liveSessionWindows
	spotCache    map[string]fixed.Price
	mktCache     map[string]instrument.Market
	texts        map[string]string
	stateDirty   bool
	pollFailed   bool
}

func (r *liveRunner) rotateKSTDayAndPrune(todayDate timeline.Date, todayCompact string) bool {
	if r.state.currentKSTDay == todayCompact {
		return false
	}
	r.state.currentKSTDay = todayCompact
	r.state.seenRcept = make(map[string]bool)
	activePending := make(map[string]bool, len(r.state.pendingRcept))
	for _, rc := range r.state.pendingRcept {
		if rc != "" {
			activePending[rc] = true
		}
	}
	pruneOldRcepts(r.state.filledRcepts, activePending, todayDate)
	for sym, offers := range r.state.activeOffers {
		pruneOldRcepts(offers, activePending, todayDate)
		if len(offers) == 0 {
			delete(r.state.activeOffers, sym)
		}
	}
	for rc, f := range r.state.filings {
		if activePending[rc] {
			continue
		}
		if dt, err := parseFilingDate(f.item); err == nil && todayDate.DaysSince(dt) > liveFilingRetentionDays {
			delete(r.state.filings, rc)
		}
	}
	return true
}

func pruneOldRcepts(m, activePending map[string]bool, todayDate timeline.Date) {
	for rc := range m {
		if activePending[rc] || len(rc) < 8 {
			continue
		}
		if dt, err := timeline.ParseDate(rc[:8]); err == nil && todayDate.DaysSince(dt) > liveFilingRetentionDays {
			delete(m, rc)
		}
	}
}

func (r *liveRunner) clearSymbolTarget(sym string) {
	delete(r.state.targetExit, sym)
	delete(r.state.pendingRcept, sym)
	delete(r.state.entryAvail, sym)
	delete(r.state.entryEndDate, sym)
	delete(r.state.symbolMarket, sym)
}

func (r *liveRunner) cleanupInactiveTargets() bool {
	dirty := false
	for _, sym := range liveHeldSymbols(r.led) {
		if r.state.markAllSymbolOffersFilled(sym) {
			dirty = true
		}
	}
	for sym := range r.state.targetExit {
		if livePosQty(r.led, sym).IsZero() && !r.hasActiveSymbolOrder(sym) {
			r.state.bumpExitEpoch(sym)
			r.clearSymbolTarget(sym)
			dirty = true
		}
	}
	return dirty
}

func (r *liveRunner) resolveLiveSymbolMarket(ctx context.Context, pc *pollCycle, sym string, item *opendart.ListItem) (instrument.Market, bool) {
	if item != nil {
		if mkt, ok := opendart.ResolveMarketFromFiling(item.CorpCls, item.Rm); ok {
			return mkt, true
		}
	}
	if cached, ok := pc.mktCache[sym]; ok {
		return cached, true
	}
	if m := r.state.symbolMarket[sym]; m != 0 && item == nil {
		return m, true
	}
	meta, err := r.quotes.FetchSymbolMeta(ctx, sym)
	if err != nil {
		r.logger.Error("resolve symbol market failed", "symbol", sym, "err", err)
		pc.pollFailed = true
		return 0, false
	}
	return meta.Market, true
}

func (r *liveRunner) resolveLiveSpot(ctx context.Context, pc *pollCycle, sym string) (fixed.Price, bool) {
	if px, ok := pc.spotCache[sym]; ok {
		return px, true
	}
	px, err := r.quotes.FetchCurrentPrice(ctx, sym)
	if err != nil || px.IsZero() {
		r.logger.Error("fetch current price failed", "symbol", sym, "err", err)
		pc.pollFailed = true
		return fixed.Price{}, false
	}
	pc.spotCache[sym] = px
	return px, true
}

func (r *liveRunner) parseFilingText(pc *pollCycle, item opendart.ListItem, plainText string) (event.ParsedDisclosure, error) {
	fdt, err := filingSubmissionDate(item)
	if err != nil {
		fdt = pc.todayDate
	}
	return r.parser.Parse(event.DisclosureInput{
		RceptNo: item.RceptNo, RceptDt: fdt.ISO(), StockCode: item.StockCode,
		CorpName: item.CorpName, ReportName: item.ReportNm, PlainText: plainText,
	})
}

func (r *liveRunner) quarantineActiveFiling(pc *pollCycle, parsed event.ParsedDisclosure) bool {
	quarantined, ok := parsed.StreamPayload().(event.QuarantinedDisclosure)
	if !ok {
		return false
	}
	r.logger.Warn("opendart disclosure quarantined with unread core fields; it is not traded, as in court", "rcept_no", quarantined.RceptNo, "stock_code", parsed.StockCode, "report_nm", parsed.ReportName, "unread_fields", quarantined.UnreadFields)
	r.state.settleFiling(quarantined.RceptNo, liveFilingDone)
	pc.stateDirty = true
	return true
}

func (r *liveRunner) parseActiveFiling(pc *pollCycle, item opendart.ListItem) (parsedFiling, bool) {
	plainText, err := r.filingText(pc.ctx, item.RceptNo, pc.texts)
	if errors.Is(err, opendart.ErrDocumentNotFound) {
		r.logger.Info("skipping opendart filing without xml document", "rcept_no", item.RceptNo, "report_nm", item.ReportNm)
		r.state.seenRcept[item.RceptNo] = true
		r.state.settleFiling(item.RceptNo, liveFilingNoDocument)
		pc.stateDirty = true
		return parsedFiling{}, false
	}
	if err != nil {
		r.logger.Error("read opendart document failed", "rcept_no", item.RceptNo, "err", err)
		pc.pollFailed = true
		return parsedFiling{}, false
	}
	parsed, err := r.parseFilingText(pc, item, plainText)
	if err != nil {
		r.logger.Error("parse opendart disclosure failed", "rcept_no", item.RceptNo, "err", err)
		r.state.seenRcept[item.RceptNo] = true
		r.state.settleFiling(item.RceptNo, liveFilingDone)
		pc.stateDirty, pc.pollFailed = true, true
		return parsedFiling{}, false
	}
	if r.quarantineActiveFiling(pc, parsed) {
		return parsedFiling{}, false
	}
	mkt, ok := r.resolveLiveSymbolMarket(pc.ctx, pc, item.StockCode, &item)
	if !ok {
		return parsedFiling{}, false
	}
	if mkt != instrument.MarketKRXKOSPI && mkt != instrument.MarketKRXKOSDAQ {
		r.logger.Error("unsupported symbol market", "symbol", item.StockCode, "market", mkt)
		r.state.settleFiling(item.RceptNo, liveFilingDone)
		pc.stateDirty, pc.pollFailed = true, true
		return parsedFiling{}, false
	}
	pc.mktCache[item.StockCode] = mkt
	return parsedFiling{item: item, filing: r.state.filings[item.RceptNo], parsed: parsed, market: mkt}, true
}

func (r *liveRunner) planEntryCandidate(pc *pollCycle, pf parsedFiling) (evaluatedDisclosure, bool) {
	rceptNo := pf.item.RceptNo
	plan := r.entryPlan(pf.parsed, pf.filing, pc.todayDate)
	if plan.verdict == liveEntrySettled || r.state.isConsumed(rceptNo) {
		if r.state.settleFiling(rceptNo, liveFilingDone) {
			pc.stateDirty = true
		}
		return evaluatedDisclosure{}, false
	}
	if plan.verdict != liveEntryEligible || !pc.windows.marketOrders {
		return evaluatedDisclosure{}, false
	}
	px, ok := r.resolveLiveSpot(pc.ctx, pc, pf.item.StockCode)
	if !ok {
		return evaluatedDisclosure{}, false
	}
	r.logger.Info("intraday disclosure evaluated", "rcept_no", rceptNo, "stock_code", pf.item.StockCode, "report_nm", pf.item.ReportNm, "current_price_ticks", px.Ticks())
	if !plan.spotClears(px) {
		return evaluatedDisclosure{}, false
	}
	return evaluatedDisclosure{item: pf.item, seenUs: pf.filing.seenUs, plan: plan, market: pf.market, spot: px}, true
}

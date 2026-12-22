package main

import (
	"context"
	"errors"
	"sort"
	"strings"

	"parangsae/internal/event"
	"parangsae/internal/event/tender"
	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

type evaluatedDisclosure struct {
	item   opendart.ListItem
	parsed event.ParsedDisclosure
	market instrument.Market
	spot   fixed.Price
}

type pollCycle struct {
	ctx          context.Context
	nowUs        timeline.UtcMicros
	todayDate    timeline.Date
	todayCompact string
	spotCache    map[string]fixed.Price
	mktCache     map[string]instrument.Market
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
	return true
}

func pruneOldRcepts(m, activePending map[string]bool, todayDate timeline.Date) {
	for rc := range m {
		if activePending[rc] || len(rc) < 8 {
			continue
		}
		if dt, err := timeline.ParseDate(rc[:8]); err == nil && todayDate.DaysSince(dt) > 400 {
			delete(m, rc)
		}
	}
}

func (r *liveRunner) clearSymbolTarget(sym string) {
	delete(r.state.targetExit, sym)
	delete(r.state.pendingRcept, sym)
	delete(r.state.entryAvail, sym)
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

func (r *liveRunner) pollIntradayFilings(pc *pollCycle) []opendart.ListItem {
	const maxIntradayPages = 50
	var matched []opendart.ListItem
	batchSeen := make(map[string]bool)
	dts := r.detailTypes
	if len(dts) == 0 {
		dts = []string{""}
	}
	for _, dtTy := range dts {
		for page := 1; page <= maxIntradayPages; page++ {
			resp, err := r.dart.FetchListPage(pc.ctx, opendart.ListPageRequest{
				BgnDe: pc.todayCompact, EndDe: pc.todayCompact, DetailTy: dtTy, Page: page,
			})
			if err != nil {
				r.logger.Error("intraday opendart poll failed", "detail_ty", dtTy, "page", page, "err", err)
				pc.pollFailed = true
				break
			}
			matched = append(matched, r.filterIntradayPage(resp.List, batchSeen, pc)...)
			limit := min(resp.TotalPage, maxIntradayPages)
			if page >= limit || len(resp.List) == 0 {
				break
			}
		}
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].RceptNo < matched[j].RceptNo })
	return matched
}

func (r *liveRunner) filterIntradayPage(items []opendart.ListItem, batchSeen map[string]bool, pc *pollCycle) []opendart.ListItem {
	var out []opendart.ListItem
	for _, item := range items {
		rceptNo := strings.TrimSpace(item.RceptNo)
		if rceptNo == "" || r.state.seenRcept[rceptNo] || batchSeen[rceptNo] {
			continue
		}
		stockCode := strings.TrimSpace(item.StockCode)
		if len(stockCode) != 6 || opendart.ValidateKRXSymbol(stockCode) != nil {
			continue
		}
		if strings.TrimSpace(item.CorpCls) == "N" || strings.Contains(item.Rm, "넥") || !r.parser.Matches(item.ReportNm) {
			r.state.seenRcept[rceptNo] = true
			pc.stateDirty = true
			continue
		}
		item.RceptNo, item.StockCode = rceptNo, stockCode
		item.CorpCode, item.CorpName = strings.TrimSpace(item.CorpCode), strings.TrimSpace(item.CorpName)
		batchSeen[rceptNo] = true
		out = append(out, item)
	}
	return out
}

func (r *liveRunner) resolveLiveSymbolMarket(pc *pollCycle, sym string, item *opendart.ListItem) (instrument.Market, bool) {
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
	meta, err := r.quotes.FetchSymbolMeta(pc.ctx, sym)
	if err != nil {
		r.logger.Error("resolve symbol market failed", "symbol", sym, "err", err)
		pc.pollFailed = true
		return 0, false
	}
	return meta.Market, true
}

func (r *liveRunner) resolveLiveSpot(pc *pollCycle, sym string) (fixed.Price, bool) {
	if px, ok := pc.spotCache[sym]; ok {
		return px, true
	}
	px, err := r.quotes.FetchCurrentPrice(pc.ctx, sym)
	if err != nil || px.IsZero() {
		r.logger.Error("fetch current price failed", "symbol", sym, "err", err)
		pc.pollFailed = true
		return fixed.Price{}, false
	}
	pc.spotCache[sym] = px
	return px, true
}

func (r *liveRunner) evaluateSingleDisclosure(pc *pollCycle, item opendart.ListItem) (evaluatedDisclosure, bool) {
	zipPath, err := r.dart.FetchDocumentZipCached(pc.ctx, item.RceptNo, r.cacheDir)
	if errors.Is(err, opendart.ErrDocumentNotFound) {
		r.logger.Info("skipping opendart filing without xml document", "rcept_no", item.RceptNo, "report_nm", item.ReportNm)
		r.state.seenRcept[item.RceptNo] = true
		pc.stateDirty = true
		return evaluatedDisclosure{}, false
	}
	if err != nil {
		r.logger.Error("fetch opendart document zip failed", "rcept_no", item.RceptNo, "err", err)
		pc.pollFailed = true
		return evaluatedDisclosure{}, false
	}
	plainText, err := opendart.ReadZipPlainText(zipPath)
	if err != nil {
		r.logger.Error("read opendart document zip failed", "rcept_no", item.RceptNo, "err", err)
		pc.pollFailed = true
		return evaluatedDisclosure{}, false
	}
	fdt, err := parseFilingDate(item)
	if err != nil {
		fdt = pc.todayDate
	}
	parsed, err := r.parser.Parse(event.DisclosureInput{
		RceptNo: item.RceptNo, RceptDt: fdt.ISO(), StockCode: item.StockCode,
		CorpName: item.CorpName, ReportName: item.ReportNm, PlainText: plainText,
	})
	if err != nil {
		r.logger.Error("parse opendart disclosure failed", "rcept_no", item.RceptNo, "err", err)
		r.state.seenRcept[item.RceptNo], pc.stateDirty, pc.pollFailed = true, true, true
		return evaluatedDisclosure{}, false
	}
	mkt, ok := r.resolveLiveSymbolMarket(pc, item.StockCode, &item)
	if !ok {
		return evaluatedDisclosure{}, false
	}
	if mkt != instrument.MarketKRXKOSPI && mkt != instrument.MarketKRXKOSDAQ {
		r.logger.Error("unsupported symbol market", "symbol", item.StockCode, "market", mkt)
		pc.pollFailed = true
		return evaluatedDisclosure{}, false
	}
	pc.mktCache[item.StockCode] = mkt
	px, ok := r.resolveLiveSpot(pc, item.StockCode)
	if !ok {
		return evaluatedDisclosure{}, false
	}
	r.logger.Info("intraday disclosure evaluated", "rcept_no", item.RceptNo, "stock_code", item.StockCode, "report_nm", item.ReportNm, "current_price_ticks", px.Ticks())
	return evaluatedDisclosure{item: item, parsed: parsed, market: mkt, spot: px}, true
}

func (r *liveRunner) handleTenderCancellation(pc *pollCycle, cand evaluatedDisclosure, sym string) {
	if int64(pc.nowUs) > r.state.cancelledAvail[sym] {
		r.state.cancelledAvail[sym] = int64(pc.nowUs)
		pc.stateDirty = true
	}
	if cand.item.RceptNo > r.state.cancelledRcept[sym] {
		r.state.cancelledRcept[sym] = cand.item.RceptNo
		pc.stateDirty = true
	}
	if r.state.markAllSymbolOffersFilled(sym) {
		pc.stateDirty = true
	}
	delete(r.state.activeOffers, sym)
	for _, buyCID := range r.openWorkingBuyOrderIDs(sym) {
		if cErr := r.cancelWorkingOrder(pc.ctx, pc.todayDate, buyCID); cErr != nil {
			r.logger.Error("cancel working buy on withdrawn tender failed", "symbol", sym, "client_order_id", buyCID, "err", cErr)
			pc.pollFailed = true
		}
	}
	stillActive := r.hasActiveSymbolOrder(sym)
	if livePosQty(r.led, sym).IsZero() && !stillActive {
		r.clearSymbolTarget(sym)
		r.state.seenRcept[cand.item.RceptNo] = true
		pc.stateDirty = true
		return
	}
	entryAv := r.state.entryAvail[sym]
	if (cand.parsed.Supersedes != "" && cand.parsed.Supersedes == r.state.pendingRcept[sym]) || entryAv == 0 || int64(pc.nowUs) >= entryAv {
		r.state.targetExit[sym] = pc.todayDate
		r.state.symbolMarket[sym] = cand.market
		pc.stateDirty = true
	}
	if !stillActive {
		r.state.seenRcept[cand.item.RceptNo] = true
		pc.stateDirty = true
	}
}

func (r *liveRunner) handleTenderDisclosure(pc *pollCycle, cand evaluatedDisclosure) bool {
	if r.strategyName != "kr_tender_exchange_v1" {
		return false
	}
	if od, isOffer := cand.parsed.Detail.(tender.OfferDoc); isOffer && od.StockCode != "" {
		r.state.recordActiveOffer(od.StockCode, cand.item.RceptNo)
		if !r.state.isPostCancelRivalOffer(od.StockCode, cand.item.RceptNo) &&
			(!livePosQty(r.led, od.StockCode).IsZero() || r.hasActiveSymbolOrder(od.StockCode)) {
			r.state.markAllSymbolOffersFilled(od.StockCode)
		}
		pc.stateDirty = true
		return false
	}
	resDoc, isRes := cand.parsed.Detail.(tender.ResultDoc)
	if !isRes {
		return false
	}
	if resDoc.WasCancelled && resDoc.StockCode != "" {
		r.handleTenderCancellation(pc, cand, resDoc.StockCode)
		return true
	}
	r.state.seenRcept[cand.item.RceptNo] = true
	pc.stateDirty = true
	return true
}

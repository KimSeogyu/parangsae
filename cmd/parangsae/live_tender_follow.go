package main

import (
	"errors"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (st *liveRuntimeState) lineageFilingsNewestFirst(rceptNo string) []liveFiling {
	root := st.lineageRoot(rceptNo)
	var out []liveFiling
	for rc, f := range st.filings {
		if f.hasDocument() && st.lineageRoot(rc) == root {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].seenUs != out[j].seenUs {
			return out[i].seenUs > out[j].seenUs
		}
		return out[i].item.RceptNo > out[j].item.RceptNo
	})
	return out
}

func (r *liveRunner) latestLineageOffer(pc *pollCycle, rceptNo string) (activeOfferInfo, bool, error) {
	for _, f := range r.state.lineageFilingsNewestFirst(rceptNo) {
		text, err := r.filingText(pc.ctx, f.item.RceptNo, pc.texts)
		if errors.Is(err, opendart.ErrDocumentNotFound) {
			continue
		}
		if err != nil {
			return activeOfferInfo{}, false, err
		}
		parsed, err := r.parseFilingText(pc, f.item, text)
		if err != nil {
			return activeOfferInfo{}, false, err
		}
		if doc, ok := parsed.Detail.(tender.OfferDoc); ok {
			return activeOfferInfo{doc: doc, avail: timeline.NewAvailableTs(timeline.UtcMicros(f.seenUs)), rceptNo: f.item.RceptNo}, true, nil
		}
	}
	return activeOfferInfo{}, false, nil
}

func (r *liveRunner) followHeldTenderOffers(pc *pollCycle) {
	if r.strategyName != "kr_tender_exchange_v1" {
		return
	}
	for _, sym := range liveHeldSymbols(r.led) {
		if r.state.entryEndDate[sym].IsZero() {
			continue
		}
		offer, ok, err := r.latestLineageOffer(pc, r.state.pendingRcept[sym])
		if err != nil {
			r.logger.Error("read the latest amendment of a held tender offer failed; keeping its exit date", "symbol", sym, "target_exit", r.state.targetExit[sym].ISO(), "err", err)
			pc.pollFailed = true
			continue
		}
		if ok {
			r.applyCourtHeldExitRule(pc, sym, offer)
		}
	}
}

func (r *liveRunner) applyCourtHeldExitRule(pc *pollCycle, sym string, offer activeOfferInfo) {
	exitBefore, endBefore := r.state.targetExit[sym], r.state.entryEndDate[sym]
	root := r.state.lineageRoot(offer.rceptNo)
	court := &tenderExchangeStrat{
		targetExit:   r.state.targetExit,
		entryEndDate: r.state.entryEndDate,
		entryRoot:    map[string]string{sym: root},
		entryAvail:   map[string]timeline.AvailableTs{sym: timeline.NewAvailableTs(timeline.UtcMicros(r.state.entryAvail[sym]))},
	}
	court.updateSingleHeldExit(sym, pc.todayDate, map[string]activeOfferInfo{root: offer})
	exitAfter := r.state.targetExit[sym]
	if exitAfter == exitBefore && r.state.entryEndDate[sym] == endBefore {
		return
	}
	r.logger.Info("held tender offer was amended; exit rescheduled by the court rule", "symbol", sym, "rcept_no", offer.rceptNo, "from", exitBefore.ISO(), "to", exitAfter.ISO())
	pc.stateDirty = true
}

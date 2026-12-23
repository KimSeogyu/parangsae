package main

import (
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liveRuntimeState struct {
	strategy       string
	venue          liveVenue
	currentKSTDay  string
	seenRcept      map[string]bool
	targetExit     map[string]timeline.Date
	symbolMarket   map[string]instrument.Market
	pendingRcept   map[string]string
	entryAvail     map[string]int64
	entryEndDate   map[string]timeline.Date
	cancelledAvail map[string]int64
	cancelledRcept map[string]string
	activeOffers   map[string]map[string]bool
	filledRcepts   map[string]bool
	exitEpoch      map[string]int
	appliedFills   map[string]liveAppliedFill
	bookedLoss     map[string]int64
	distributions  []liveBookedDistribution
	listWatermark  timeline.Date
	filings        map[string]liveFiling
	adapter        *liveAdapterState
	lastOrderUs    int64
}

func newLiveRuntimeState() *liveRuntimeState {
	return &liveRuntimeState{
		seenRcept:      make(map[string]bool),
		targetExit:     make(map[string]timeline.Date),
		symbolMarket:   make(map[string]instrument.Market),
		pendingRcept:   make(map[string]string),
		entryAvail:     make(map[string]int64),
		entryEndDate:   make(map[string]timeline.Date),
		cancelledAvail: make(map[string]int64),
		cancelledRcept: make(map[string]string),
		activeOffers:   make(map[string]map[string]bool),
		filledRcepts:   make(map[string]bool),
		exitEpoch:      make(map[string]int),
		appliedFills:   make(map[string]liveAppliedFill),
		bookedLoss:     make(map[string]int64),
		filings:        make(map[string]liveFiling),
	}
}

func (st *liveRuntimeState) lineageRoot(rceptNo string) string {
	cur := rceptNo
	for hops := 0; hops <= len(st.filings); hops++ {
		f, ok := st.filings[cur]
		if !ok || f.parent == "" {
			return cur
		}
		cur = f.parent
	}
	return cur
}

func (st *liveRuntimeState) markFilled(rceptNo string) bool {
	changed := false
	for _, rc := range []string{rceptNo, st.lineageRoot(rceptNo)} {
		if rc != "" && !st.filledRcepts[rc] {
			st.filledRcepts[rc] = true
			changed = true
		}
	}
	return changed
}

func (st *liveRuntimeState) isConsumed(rceptNo string) bool {
	return st.filledRcepts[rceptNo] || st.filledRcepts[st.lineageRoot(rceptNo)]
}

func (st *liveRuntimeState) settleFiling(rceptNo string) bool {
	f, ok := st.filings[rceptNo]
	if !ok || f.status != liveFilingActive {
		return false
	}
	f.status = liveFilingDone
	st.filings[rceptNo] = f
	return true
}

func (st *liveRuntimeState) recordActiveOffer(sym, rceptNo string) bool {
	if st == nil || sym == "" || rceptNo == "" {
		return false
	}
	if st.activeOffers == nil {
		st.activeOffers = make(map[string]map[string]bool)
	}
	if st.activeOffers[sym] == nil {
		st.activeOffers[sym] = make(map[string]bool)
	}
	if st.activeOffers[sym][rceptNo] {
		return false
	}
	st.activeOffers[sym][rceptNo] = true
	return true
}

func (st *liveRuntimeState) isPostCancelRivalOffer(sym, rceptNo string) bool {
	if st == nil || sym == "" || rceptNo == "" {
		return false
	}
	cancelRc := st.cancelledRcept[sym]
	return cancelRc != "" && rceptNo > cancelRc && st.pendingRcept[sym] <= cancelRc
}

func (st *liveRuntimeState) withdrawalMatchesEntry(sym string, withdrawal liveFiling, citedRc string) bool {
	entryRc := st.pendingRcept[sym]
	if withdrawal.parent != "" && entryRc != "" {
		return st.lineageRoot(withdrawal.parent) == st.lineageRoot(entryRc)
	}
	if entryRc != "" && !st.unlinkedWithdrawalMayEnd(entryRc, withdrawal.item, citedRc) {
		return false
	}
	entryAv := st.entryAvail[sym]
	return entryAv == 0 || withdrawal.seenUs >= entryAv
}

func (st *liveRuntimeState) consumeWithdrawnRival(sym, parent string) {
	if parent == "" {
		return
	}
	st.markFilled(parent)
	root := st.lineageRoot(parent)
	for rc := range st.activeOffers[sym] {
		if st.lineageRoot(rc) == root {
			delete(st.activeOffers[sym], rc)
		}
	}
	if len(st.activeOffers[sym]) == 0 {
		delete(st.activeOffers, sym)
	}
}

func (st *liveRuntimeState) bumpExitEpoch(sym string) {
	if st == nil || sym == "" {
		return
	}
	if st.exitEpoch == nil {
		st.exitEpoch = make(map[string]int)
	}
	st.exitEpoch[sym]++
}

func (st *liveRuntimeState) markAllSymbolOffersFilled(sym string) bool {
	if st == nil || sym == "" {
		return false
	}
	if rc := st.pendingRcept[sym]; rc != "" {
		return st.markFilled(rc)
	}
	changed := false
	for rc, ok := range st.activeOffers[sym] {
		if !ok || rc == "" || st.isPostCancelRivalOffer(sym, rc) {
			continue
		}
		if st.markFilled(rc) {
			changed = true
		}
	}
	return changed
}

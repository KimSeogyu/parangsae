package main

import (
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

type liveRuntimeState struct {
	currentKSTDay  string
	seenRcept      map[string]bool
	targetExit     map[string]timeline.Date
	symbolMarket   map[string]instrument.Market
	pendingRcept   map[string]string
	entryAvail     map[string]int64
	cancelledAvail map[string]int64
	cancelledRcept map[string]string
	activeOffers   map[string]map[string]bool
	filledRcepts   map[string]bool
	exitEpoch      map[string]int
	lastOrderUs    int64
}

func newLiveRuntimeState() *liveRuntimeState {
	return &liveRuntimeState{
		seenRcept:      make(map[string]bool),
		targetExit:     make(map[string]timeline.Date),
		symbolMarket:   make(map[string]instrument.Market),
		pendingRcept:   make(map[string]string),
		entryAvail:     make(map[string]int64),
		cancelledAvail: make(map[string]int64),
		cancelledRcept: make(map[string]string),
		activeOffers:   make(map[string]map[string]bool),
		filledRcepts:   make(map[string]bool),
		exitEpoch:      make(map[string]int),
	}
}

func (st *liveRuntimeState) recordActiveOffer(sym, rceptNo string) {
	if st == nil || sym == "" || rceptNo == "" {
		return
	}
	if st.activeOffers == nil {
		st.activeOffers = make(map[string]map[string]bool)
	}
	if st.activeOffers[sym] == nil {
		st.activeOffers[sym] = make(map[string]bool)
	}
	st.activeOffers[sym][rceptNo] = true
}

func (st *liveRuntimeState) isPostCancelRivalOffer(sym, rceptNo string) bool {
	if st == nil || sym == "" || rceptNo == "" {
		return false
	}
	cancelRc := st.cancelledRcept[sym]
	return cancelRc != "" && rceptNo > cancelRc && st.pendingRcept[sym] <= cancelRc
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
	changed := false
	if rc := st.pendingRcept[sym]; rc != "" && !st.filledRcepts[rc] {
		st.filledRcepts[rc] = true
		changed = true
	}
	for rc, ok := range st.activeOffers[sym] {
		if ok && rc != "" && !st.filledRcepts[rc] && !st.isPostCancelRivalOffer(sym, rc) {
			st.filledRcepts[rc] = true
			changed = true
		}
	}
	return changed
}

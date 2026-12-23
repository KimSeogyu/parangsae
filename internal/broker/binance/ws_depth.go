package binance

import (
	"time"

	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const maxDepthBufferLen = 4096

type symbolDepthSync struct {
	synced         bool
	hasSynced      bool
	haveFirstDelta bool
	fetching       bool
	lastUpdateID   uint64
	buffer         []depthUpdateEvent
}

type depthSnapResult struct {
	symbol     string
	snapshot   pit.OrderBookL2
	eventMs    int64
	retryAfter time.Duration
	err        error
}

type depthTracker struct {
	venue  Venue
	states map[string]*symbolDepthSync
}

func newDepthTracker(venue Venue) *depthTracker {
	return &depthTracker{
		venue:  venue,
		states: make(map[string]*symbolDepthSync),
	}
}

func (dt *depthTracker) state(symbol string) *symbolDepthSync {
	st := dt.states[symbol]
	if st == nil {
		st = &symbolDepthSync{}
		dt.states[symbol] = st
	}
	return st
}

func (dt *depthTracker) onUpdate(ev depthUpdateEvent, now time.Time, nextSeq func() uint64) ([]timeline.Fact, bool, bool) {
	st := dt.state(ev.Symbol)
	if !st.synced {
		bufferDepthEvent(st, ev)
		needSnap := !st.fetching
		if needSnap {
			st.fetching = true
		}
		return nil, needSnap, false
	}
	facts, resync := dt.applySyncedEvent(st, ev, now, nextSeq)
	if !resync {
		return facts, false, false
	}
	st.synced = false
	st.haveFirstDelta = false
	st.buffer = append(st.buffer[:0], ev)
	needSnap := !st.fetching
	if needSnap {
		st.fetching = true
	}
	return nil, needSnap, true
}

func bufferDepthEvent(st *symbolDepthSync, ev depthUpdateEvent) {
	if len(st.buffer) >= maxDepthBufferLen {
		st.buffer = st.buffer[1:]
	}
	st.buffer = append(st.buffer, ev)
}

func (dt *depthTracker) onSnapshot(res depthSnapResult, now time.Time, nextSeq func() uint64) ([]timeline.Fact, bool) {
	st := dt.state(res.symbol)
	st.fetching = false
	if res.err != nil {
		return nil, false
	}
	snapSeq := res.snapshot.Sequence
	filtered, staleSnap := dt.filterBufferForSnapshot(st.buffer, snapSeq)
	if staleSnap {
		st.fetching = true
		return nil, true
	}
	st.buffer = nil
	st.synced = true
	st.hasSynced = true
	st.haveFirstDelta = false
	st.lastUpdateID = snapSeq

	out := make([]timeline.Fact, 0, 1+len(filtered))
	snapTS := buildCausalTimestamps(res.eventMs, now)
	res.snapshot.TimestampUs = snapTS.Event.Micros()
	out = append(out, timeline.Fact{
		TS:      snapTS,
		Seq:     nextSeq(),
		Symbol:  res.symbol,
		Kind:    timeline.FactOrderBookL2,
		Payload: res.snapshot,
	})
	for _, ev := range filtered {
		facts, gap := dt.applySyncedEvent(st, ev, now, nextSeq)
		if gap {
			st.synced = false
			st.haveFirstDelta = false
			st.buffer = append(st.buffer[:0], ev)
			st.fetching = true
			return out, true
		}
		out = append(out, facts...)
	}
	return out, false
}

func (dt *depthTracker) filterBufferForSnapshot(buf []depthUpdateEvent, snapSeq uint64) ([]depthUpdateEvent, bool) {
	var out []depthUpdateEvent
	for _, ev := range buf {
		if dt.isBeforeSnapshot(ev.FinalU, snapSeq) {
			continue
		}
		if len(out) == 0 && !dt.matchesSnapshotBridge(ev, snapSeq) {
			if isAfterSnapshotBridge(ev, snapSeq) {
				return nil, true
			}
			continue
		}
		out = append(out, ev)
	}
	return out, false
}

func (dt *depthTracker) isBeforeSnapshot(finalU, snapSeq uint64) bool {
	if dt.venue == VenuePerp {
		return finalU < snapSeq
	}
	return finalU <= snapSeq
}

func (dt *depthTracker) matchesSnapshotBridge(ev depthUpdateEvent, snapSeq uint64) bool {
	if dt.venue == VenuePerp {
		return (ev.FirstU <= snapSeq && ev.FinalU >= snapSeq) || ev.FirstU == snapSeq+1
	}
	return ev.FirstU <= snapSeq+1 && ev.FinalU >= snapSeq+1
}

func isAfterSnapshotBridge(ev depthUpdateEvent, snapSeq uint64) bool {
	return ev.FirstU > snapSeq+1
}

func (dt *depthTracker) applySyncedEvent(st *symbolDepthSync, ev depthUpdateEvent, now time.Time, nextSeq func() uint64) ([]timeline.Fact, bool) {
	if !st.haveFirstDelta {
		if dt.isBeforeSnapshot(ev.FinalU, st.lastUpdateID) {
			return nil, false
		}
		if !dt.matchesSnapshotBridge(ev, st.lastUpdateID) {
			return nil, true
		}
		st.haveFirstDelta = true
		if ev.FinalU == st.lastUpdateID {
			return nil, false
		}
	} else {
		if ev.FinalU <= st.lastUpdateID {
			return nil, false
		}
		if !dt.continuesSequence(st.lastUpdateID, ev) {
			return nil, true
		}
	}
	st.lastUpdateID = ev.FinalU
	ts := buildCausalTimestamps(ev.EventMs, now)
	ob := pit.OrderBookL2{
		Symbol:      ev.Symbol,
		Market:      venueMarket(dt.venue),
		IsSnapshot:  false,
		Sequence:    ev.FinalU,
		Bids:        ev.Bids,
		Asks:        ev.Asks,
		TimestampUs: ts.Event.Micros(),
	}
	return []timeline.Fact{{
		TS:      ts,
		Seq:     nextSeq(),
		Symbol:  ev.Symbol,
		Kind:    timeline.FactOrderBookL2,
		Payload: ob,
	}}, false
}

func (dt *depthTracker) continuesSequence(prevU uint64, ev depthUpdateEvent) bool {
	if dt.venue == VenuePerp && ev.PrevFinalU > 0 {
		return ev.PrevFinalU == prevU
	}
	return ev.FirstU == prevU+1
}

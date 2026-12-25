package execution

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func canonicalSortFeedEvents(evs []FeedEvent) {
	slices.SortStableFunc(evs, func(a, b FeedEvent) int {
		return cmp.Or(
			cmp.Compare(a.Fact.TS.SourceAvailable, b.Fact.TS.SourceAvailable),
			cmp.Compare(a.Fact.TS.LocalReceived, b.Fact.TS.LocalReceived),
			cmp.Compare(a.Fact.TS.IngestSeq, b.Fact.TS.IngestSeq),
			strings.Compare(a.InstrumentID.String(), b.InstrumentID.String()),
			cmp.Compare(a.Fact.Kind, b.Fact.Kind),
		)
	})
}

func computeBackfillFromMap(st *runtime.RuntimeState, ids []spec.InstrumentID, barInterval string, fallbackUs int64) map[spec.InstrumentID]map[timeline.FactKind]int64 {
	var seen map[spec.InstrumentID]map[timeline.FactKind]runtime.FactWatermark
	if st != nil {
		if snap, err := st.Snapshot(); err == nil {
			seen = snap.LastFactAvailUsByInstrument
		}
	}
	kind := timeline.FactBar
	if barInterval == "tick" {
		kind = timeline.FactTradeTick
	}
	out := make(map[spec.InstrumentID]map[timeline.FactKind]int64, len(ids))
	for _, id := range ids {
		fromUs := fallbackUs
		if byKind := seen[id]; byKind != nil {
			if wm, ok := byKind[kind]; ok && wm.LastAvailUs > fromUs {
				fromUs = wm.LastAvailUs
			}
		}
		out[id] = map[timeline.FactKind]int64{kind: fromUs}
	}
	return out
}

type watermarkEmitReq struct {
	wal      *FramedLog
	interner spec.InstrumentInterner
	realm    spec.Realm
	reason   string
	tsUs     int64
	applyFn  func(timeline.Fact) error
}

func emitWarmupMarker(req watermarkEmitReq) error {
	ts := timeline.Timestamps{SourceEvent: req.tsUs, SourceAvailable: req.tsUs, LocalReceived: req.tsUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceWarmup, ReasonCode: req.reason, RealmKey: req.realm.String(),
	})
	if req.wal != nil {
		rec, err := EncodeFactWALRecord(f, WALTransition{Kind: WALKindEvent}, req.interner)
		if err != nil {
			return err
		}
		if _, err := req.wal.AppendAndSync(rec); err != nil {
			return err
		}
	}
	return req.applyFn(f)
}

func (h *singleHost) runStep3AndStartWatchdog(ctx context.Context, nowUs int64) error {
	if h.ports.Feed == nil || len(h.cfg.Universe) == 0 {
		h.watchdog.Enable(nowUs)
		return nil
	}
	fromMap := computeBackfillFromMap(h.state, h.cfg.Universe, h.cfg.BarInterval, h.startAvailUs)
	evs, err := h.ports.Feed.BackfillRange(ctx, fromMap, nowUs)
	if err != nil {
		return err
	}
	canonicalSortFeedEvents(evs)
	if err := h.replaySortedWarmup(evs, nowUs); err != nil {
		return err
	}
	h.watchdog.Enable(nowUs)
	return nil
}

func (h *singleHost) replaySortedWarmup(evs []FeedEvent, nowUs int64) error {
	startUs := nowUs
	if len(evs) > 0 && evs[0].Fact.TS.SourceAvailable > 0 {
		startUs = evs[0].Fact.TS.SourceAvailable
	}
	if err := emitWarmupMarker(watermarkEmitReq{
		wal: h.wal, interner: h.interner, realm: h.cfg.Realm, reason: "warmup_start", tsUs: startUs,
		applyFn: func(f timeline.Fact) error { _, err := runtime.Step(h.state, f); return err },
	}); err != nil {
		return err
	}
	dedup := newWarmupDedup(h.state)
	for _, ev := range evs {
		if dedup.seenOrRecord(ev) {
			continue
		}
		key := h.interner.Intern(ev.InstrumentID, ev.Board)
		wf := ev.Fact
		wf.InstrumentKey = key
		wf = wf.WithWarmup()
		if err := h.commitFactAndStep(wf); err != nil {
			return err
		}
	}
	return emitWarmupMarker(watermarkEmitReq{
		wal: h.wal, interner: h.interner, realm: h.cfg.Realm, reason: "warmup_end", tsUs: nowUs,
		applyFn: func(f timeline.Fact) error { _, err := runtime.Step(h.state, f); return err },
	})
}

type warmupDedup struct {
	lastAvail map[spec.InstrumentID]map[timeline.FactKind]int64
	seenDisc  map[spec.InstrumentID]map[timeline.FactKind]map[string]bool
}

func newWarmupDedup(st *runtime.RuntimeState) *warmupDedup {
	d := &warmupDedup{
		lastAvail: make(map[spec.InstrumentID]map[timeline.FactKind]int64),
		seenDisc:  make(map[spec.InstrumentID]map[timeline.FactKind]map[string]bool),
	}
	if st == nil {
		return d
	}
	snap, err := st.Snapshot()
	if err != nil {
		return d
	}
	for id, byKind := range snap.LastFactAvailUsByInstrument {
		d.lastAvail[id] = make(map[timeline.FactKind]int64, len(byKind))
		d.seenDisc[id] = make(map[timeline.FactKind]map[string]bool, len(byKind))
		for k, wm := range byKind {
			d.lastAvail[id][k] = wm.LastAvailUs
			if len(wm.SeenDiscriminators) > 0 {
				m := make(map[string]bool, len(wm.SeenDiscriminators))
				for _, disc := range wm.SeenDiscriminators {
					m[disc] = true
				}
				d.seenDisc[id][k] = m
			}
		}
	}
	return d
}

func (d *warmupDedup) seenOrRecord(ev FeedEvent) bool {
	ts := ev.Fact.TS.SourceAvailable
	if ts <= 0 {
		return false
	}
	byKind := d.lastAvail[ev.InstrumentID]
	last := int64(0)
	if byKind != nil {
		last = byKind[ev.Fact.Kind]
	}
	disc := timeline.FactDiscriminator(ev.Fact)
	if ts < last {
		return true
	}
	if ts == last && (disc == "" || d.seenDisc[ev.InstrumentID][ev.Fact.Kind][disc]) {
		return true
	}
	if byKind == nil {
		d.lastAvail[ev.InstrumentID] = make(map[timeline.FactKind]int64)
	}
	d.lastAvail[ev.InstrumentID][ev.Fact.Kind] = ts
	if disc != "" {
		if d.seenDisc[ev.InstrumentID] == nil {
			d.seenDisc[ev.InstrumentID] = make(map[timeline.FactKind]map[string]bool)
		}
		if d.seenDisc[ev.InstrumentID][ev.Fact.Kind] == nil {
			d.seenDisc[ev.InstrumentID][ev.Fact.Kind] = make(map[string]bool)
		}
		d.seenDisc[ev.InstrumentID][ev.Fact.Kind][disc] = true
	}
	return false
}

func (h *singleHost) commitFactAndStep(f timeline.Fact) error {
	if err := h.prevalidateFact(f); err != nil {
		return h.haltOnProtocolError(err.Error())
	}
	rec, err := EncodeFactWALRecord(f, WALTransition{Kind: WALKindFACT}, h.interner)
	if err != nil {
		return err
	}
	if _, err := h.wal.AppendAndSync(rec); err != nil {
		return err
	}
	out, err := runtime.Step(h.state, f)
	if err != nil {
		return h.haltOnProtocolError(err.Error())
	}
	return h.dispatchStepIntents(out.Intents)
}

func (h *singleHost) prevalidateFact(f timeline.Fact) error {
	return prevalidateStateFact(h.state, f)
}

func prevalidateStateFact(st *runtime.RuntimeState, f timeline.Fact) error {
	if !f.Kind.Valid() {
		return fmt.Errorf("invalid fact kind %d", f.Kind)
	}
	if f.TS.SourceAvailable > 0 && f.TS.SourceAvailable < st.LastAvailUs() {
		return fmt.Errorf("non-monotonic fact avail_us %d < %d", f.TS.SourceAvailable, st.LastAvailUs())
	}
	return nil
}

func (h *singleHost) commitAndStepControl(f timeline.Fact, walKind string, stateAfter spec.OrderState) error {
	meta, _ := f.ControlMeta()
	var stateBefore spec.OrderState
	if meta.ClientOrderID != "" {
		if wo, ok := h.state.OrderIncludingTerminal(meta.ClientOrderID); ok {
			stateBefore = wo.State
		}
	}
	rec, err := EncodeFactWALRecord(f, WALTransition{Kind: walKind, Before: stateBefore, After: stateAfter}, h.interner)
	if err != nil {
		return err
	}
	if _, err := h.wal.AppendAndSync(rec); err != nil {
		return err
	}
	_, err = runtime.Step(h.state, f)
	return err
}

func (h *singleHost) haltOnProtocolError(msg string) error {
	nowUs := h.nowUs()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceBackpressure, ReasonCode: "halt_triggered",
		HaltReasonMask: uint16(runtime.HaltManual), RealmKey: h.cfg.Realm.String(),
	})
	if err := h.commitAndStepControl(f, WALKindHalt, spec.StateNone); err != nil {
		return err
	}
	sendAlert(context.Background(), h.cfg.AlertSink, AlertEvent{
		Severity: "CRITICAL", Code: "protocol_anomaly", Message: msg,
		Realm: h.cfg.Realm, AvailUs: nowUs, Correlation: spec.CorrelationEnvelope{Realm: h.cfg.Realm},
	})
	return nil
}

func (h *singleHost) processFeedEvent(ctx context.Context, ev FeedEvent) error {
	nowUs := h.nowUs()
	if px := markPriceFromFact(ev.Fact); px.Sign() > 0 {
		if jump, msg := h.watchdog.RecordMarketMark(ev.InstrumentID, ev.Fact.TS.SourceAvailable, px); jump {
			if err := h.triggerWatchdogHalt(ctx, "mark_jump", msg, runtime.HaltManual); err != nil {
				return err
			}
		}
	}
	key := h.interner.Intern(ev.InstrumentID, ev.Board)
	f := resolveFeedFactCloid(h.state, h.reg, h.cfg.Realm, ev.Fact)
	f.InstrumentKey = key
	if err := h.commitFactAndStep(f); err != nil {
		return err
	}
	return h.evaluatePostFeedSafety(ctx, nowUs)
}

func markPriceFromFact(f timeline.Fact) fixed.Int128 {
	switch f.Kind {
	case timeline.FactBar:
		b, _ := f.Bar()
		return b.Close
	case timeline.FactTradeTick:
		t, _ := f.TradeTick()
		return t.Price
	case timeline.FactMarkIndex:
		m, _ := f.MarkIndex()
		return m.Mark
	case timeline.FactQuoteL1:
		q, _ := f.QuoteL1()
		sum, err := q.BidPrice.Add(q.AskPrice)
		if err != nil || sum.Sign() <= 0 {
			return fixed.Int128{}
		}
		mid, _ := sum.MulDivFloor(fixed.Int128FromRaw(1), fixed.Int128FromRaw(2))
		return mid
	default:
		return fixed.Int128{}
	}
}

package execution

import (
	"context"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type groupFeedMsg struct {
	realm spec.Realm
	ev    FeedEvent
	err   error
	eof   bool
}

func (h *groupHost) runGroupStep3AndWatchdogs(ctx context.Context, nowUs int64) error {
	byRealm := legsByRealm(h.doc)
	for _, r := range h.realms {
		ports := h.ports[r]
		ids := legIDs(byRealm[r])
		if ports.Feed != nil && len(ids) > 0 {
			fromMap := computeBackfillFromMap(h.state, ids, h.doc.BarInterval, h.startAvailUs)
			evs, err := ports.Feed.BackfillRange(ctx, fromMap, nowUs)
			if err != nil {
				return err
			}
			canonicalSortFeedEvents(evs)
			if err := h.replaySortedGroupWarmup(r, evs, nowUs); err != nil {
				return err
			}
		}
		h.watchdogs[r].Enable(nowUs)
	}
	return nil
}

func (h *groupHost) replaySortedGroupWarmup(r spec.Realm, evs []FeedEvent, nowUs int64) error {
	startUs := nowUs
	if len(evs) > 0 && evs[0].Fact.TS.SourceAvailable > 0 {
		startUs = evs[0].Fact.TS.SourceAvailable
	}
	if err := h.commitAndStepWarmupMarker(r, "warmup_start", startUs); err != nil {
		return err
	}
	dedup := newWarmupDedup(h.state)
	for _, ev := range evs {
		if dedup.seenOrRecord(ev) {
			continue
		}
		if err := h.commitOneWarmupFact(ev); err != nil {
			return err
		}
	}
	return h.commitAndStepWarmupMarker(r, "warmup_end", nowUs)
}

func (h *groupHost) commitOneWarmupFact(ev FeedEvent) error {
	wf := ev.Fact
	wf.InstrumentKey = h.interner.Intern(ev.InstrumentID, ev.Board)
	wf = wf.WithWarmup()
	h.ingestSeq++
	wf.TS.IngestSeq = h.ingestSeq
	if err := prevalidateStateFact(h.state, h.reg, wf); err != nil {
		return err
	}
	rec, err := EncodeFactWALRecord(wf, WALTransition{Kind: walKindForFeedFact(wf)}, h.interner)
	if err != nil {
		return err
	}
	if _, err := h.wal.AppendAndSync(rec); err != nil {
		return err
	}
	_, err = runtime.Step(h.state, wf)
	return err
}

func (h *groupHost) commitAndStepWarmupMarker(r spec.Realm, reason string, tsUs int64) error {
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
	f := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceWarmup, ReasonCode: reason, RealmKey: r.String(),
	})
	return h.commitAndStepControlFact(f, WALKindEvent, spec.StateNone)
}

func (h *groupHost) runLoop(ctx context.Context) error {
	if h.cfg.Once || !h.anyFeedPresent() {
		return h.drainAllOnce(ctx)
	}
	pollDur := h.cfg.PollInterval
	if pollDur <= 0 {
		pollDur = 500 * time.Millisecond
	}
	feedCtx, cancelFeeds := context.WithCancel(ctx)
	msgCh := make(chan groupFeedMsg, 256)
	var wg sync.WaitGroup
	activeFeeds := h.launchGroupFeeders(feedCtx, msgCh, &wg)
	defer func() {
		cancelFeeds()
		wg.Wait()
	}()
	return h.muxGroupStreamLoop(ctx, msgCh, pollDur, activeFeeds)
}

func (h *groupHost) anyFeedPresent() bool {
	for _, r := range h.realms {
		if h.ports[r].Feed != nil {
			return true
		}
	}
	return false
}

func (h *groupHost) launchGroupFeeders(ctx context.Context, msgCh chan<- groupFeedMsg, wg *sync.WaitGroup) int {
	n := 0
	for _, r := range h.realms {
		feed := h.ports[r].Feed
		if feed == nil {
			continue
		}
		n++
		evCh, errCh := feed.Stream(ctx)
		wg.Add(1)
		go pumpRealmFeed(ctx, pumpFeedArgs{realm: r, evCh: evCh, errCh: errCh, out: msgCh, wg: wg})
	}
	return n
}

type pumpFeedArgs struct {
	realm spec.Realm
	evCh  <-chan FeedEvent
	errCh <-chan error
	out   chan<- groupFeedMsg
	wg    *sync.WaitGroup
}

func pumpRealmFeed(ctx context.Context, a pumpFeedArgs) {
	defer a.wg.Done()
	for a.evCh != nil || a.errCh != nil {
		select {
		case <-ctx.Done():
			return
		case err, ok := <-a.errCh:
			if !ok {
				a.errCh = nil
				continue
			}
			if err != nil {
				a.out <- groupFeedMsg{realm: a.realm, err: err}
			}
		case ev, ok := <-a.evCh:
			if !ok {
				a.out <- groupFeedMsg{realm: a.realm, eof: true}
				return
			}
			a.out <- groupFeedMsg{realm: a.realm, ev: ev}
		}
	}
}

func startMemberIPCServers(realmRoot string, realms []spec.Realm, handler func(IPCFlattenRequest) IPCFlattenResponse) ([]*RealmIPCServer, error) {
	servers := make([]*RealmIPCServer, 0, len(realms))
	for _, r := range realms {
		srv, err := StartRealmIPC(RealmSockPath(RealmDir(realmRoot, r)), handler)
		if err != nil {
			closeMemberIPCServers(servers)
			return nil, err
		}
		servers = append(servers, srv)
	}
	return servers, nil
}

func closeMemberIPCServers(servers []*RealmIPCServer) {
	for _, srv := range servers {
		if srv != nil {
			_ = srv.Close()
		}
	}
}

type submitErrArgs struct {
	leg   HedgeGroupLegConfig
	key   uint32
	cid   string
	err   error
	nowUs int64
}

func (h *groupHost) recordDeleverageSubmitError(a submitErrArgs) (bool, error) {
	ts := timeline.Timestamps{SourceEvent: a.nowUs, SourceAvailable: a.nowUs, LocalReceived: a.nowUs}
	if code, isRej := extractVenueRejectCode(a.err); isRej {
		rf := timeline.NewControlFact(ts, timeline.FactOrderReject, a.key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: a.leg.Realm.String(),
			SleeveID: a.leg.SleeveID, ClientOrderID: a.cid, ReasonCode: code,
		})
		return false, h.commitAndStepControlFact(rf, WALKindEvent, spec.StateRejected)
	}
	uf := timeline.NewControlFact(ts, timeline.FactOrderUnknown, a.key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: a.leg.Realm.String(), SleeveID: a.leg.SleeveID, ClientOrderID: a.cid,
	})
	_ = h.commitAndStepControlFact(uf, WALKindEvent, spec.StateUnknownSubmit)
	return true, nil
}

type roRespArgs struct {
	leg   HedgeGroupLegConfig
	key   uint32
	cid   string
	resp  SubmitOrderResp
	nowUs int64
}

func (h *groupHost) reconcileReduceOnlyResp(ctx context.Context, a roRespArgs) (bool, error) {
	if a.resp.VenueOrderID != "" {
		ts := timeline.Timestamps{SourceEvent: a.nowUs, SourceAvailable: a.nowUs, LocalReceived: a.nowUs}
		af := timeline.NewControlFact(ts, timeline.FactOrderAck, a.key, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: a.leg.Realm.String(),
			SleeveID: a.leg.SleeveID, ClientOrderID: a.cid, VenueOrderID: a.resp.VenueOrderID,
		})
		if err := h.commitAndStepControlFact(af, WALKindEvent, spec.StateAcked); err != nil {
			return true, err
		}
	}
	ports := h.ports[a.leg.Realm]
	rep, qerr := ports.Exec.QueryOrder(ctx, QueryOrderReq{
		InstrumentID: a.leg.InstrumentID, ClientOrderID: a.cid, VenueOrderID: a.resp.VenueOrderID, SubmittedAtUs: a.nowUs,
	})
	if qerr != nil {
		if wo, ok := h.state.OrderIncludingTerminal(a.cid); ok && (wo.State == spec.StateDispatching || wo.State == spec.StateSigned || wo.State == spec.StateSubmitted) {
			ts := timeline.Timestamps{SourceEvent: a.nowUs, SourceAvailable: a.nowUs, LocalReceived: a.nowUs}
			uf := timeline.NewControlFact(ts, timeline.FactOrderUnknown, a.key, timeline.ControlMeta{
				ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
				RealmKey: a.leg.Realm.String(), SleeveID: a.leg.SleeveID, ClientOrderID: a.cid,
			})
			_ = h.commitAndStepControlFact(uf, WALKindEvent, spec.StateUnknownSubmit)
		}
		return true, qerr
	}
	wo, ok := h.state.OrderIncludingTerminal(a.cid)
	if !ok {
		return false, nil
	}
	if err := h.newStep2CtxForRealm(a.leg.Realm).applyOrderStatusReport(ctx, wo, rep); err != nil {
		return true, err
	}
	return false, nil
}

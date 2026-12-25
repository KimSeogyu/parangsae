package binance

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type symbolDepthState struct {
	synced       bool
	haltedForGap bool
	lastUpdateID uint64
}

type depthManager struct {
	client *Client
	states map[string]*symbolDepthState
}

type depthStepCtx struct {
	st    *symbolDepthState
	id    spec.InstrumentID
	board spec.Board
	up    wireDepthUpdate
	book  timeline.BookL2Payload
}

func newDepthManager(c *Client) *depthManager {
	return &depthManager{
		client: c,
		states: make(map[string]*symbolDepthState),
	}
}

func (d *depthManager) ApplyDepthUpdate(ctx context.Context, raw []byte) ([]execution.FeedEvent, bool, error) {
	up, book, err := parseDepthUpdate(raw)
	if err != nil {
		return nil, false, err
	}
	sc := depthStepCtx{
		st:    d.stateFor(up.Symbol),
		id:    spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: d.client.cfg.MarketType, NativeSymbol: up.Symbol},
		board: boardForMarket(d.client.cfg.MarketType),
		up:    up,
		book:  book,
	}
	if !sc.st.synced {
		evs, err := d.resyncWithSnapshot(ctx, sc)
		return evs, false, err
	}
	if up.FinalU <= sc.st.lastUpdateID {
		return nil, false, nil
	}
	if !isSequentialUpdate(d.client.cfg.MarketType, sc.st.lastUpdateID, up) {
		return d.handleSequenceGap(ctx, sc)
	}
	sc.st.lastUpdateID = up.FinalU
	tsUs := up.EventTime * 1000
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
	ev := execution.FeedEvent{InstrumentID: sc.id, Board: sc.board, Fact: timeline.NewBookL2DeltaFact(ts, 0, up.FinalU, book)}
	return []execution.FeedEvent{ev}, false, nil
}

func (d *depthManager) stateFor(symbol string) *symbolDepthState {
	st := d.states[symbol]
	if st == nil {
		st = &symbolDepthState{}
		d.states[symbol] = st
	}
	return st
}

func isSequentialUpdate(marketType spec.MarketType, prevU uint64, up wireDepthUpdate) bool {
	if marketType == spec.MarketPerp {
		if up.PrevU != 0 {
			return up.PrevU == prevU
		}
		return up.FirstU == prevU+1
	}
	return up.FirstU == prevU+1
}

func isFirstSyncedUpdate(marketType spec.MarketType, snapLastU uint64, up wireDepthUpdate) bool {
	if marketType == spec.MarketPerp {
		return up.FinalU >= snapLastU && up.FirstU <= snapLastU
	}
	return up.FinalU >= snapLastU+1 && up.FirstU <= snapLastU+1
}

func (d *depthManager) handleSequenceGap(ctx context.Context, sc depthStepCtx) ([]execution.FeedEvent, bool, error) {
	sc.st.synced = false
	sc.st.haltedForGap = true
	tsUs := sc.up.EventTime * 1000
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
	haltEvs := d.buildGapHaltEvents(sc.id, sc.board, ts)
	syncEvs, err := d.resyncWithSnapshot(ctx, sc)
	out := append(haltEvs, syncEvs...)
	return out, true, err
}

func (d *depthManager) buildGapHaltEvents(id spec.InstrumentID, board spec.Board, ts timeline.Timestamps) []execution.FeedEvent {
	return []execution.FeedEvent{
		{InstrumentID: id, Board: board, Fact: timeline.NewUniverseStatusFact(ts, 0, timeline.UniverseHalted)},
		{Fact: timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, ReasonCode: "halt_triggered",
			HaltReasonMask: 1, RealmKey: d.client.cfg.Realm.String(),
		})},
	}
}

func (d *depthManager) buildGapClearEvents(id spec.InstrumentID, board spec.Board, ts timeline.Timestamps) []execution.FeedEvent {
	return []execution.FeedEvent{
		{InstrumentID: id, Board: board, Fact: timeline.NewUniverseStatusFact(ts, 0, timeline.UniverseListed)},
		{Fact: timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, ReasonCode: "halt_cleared",
			RealmKey: d.client.cfg.Realm.String(),
		})},
	}
}

func (d *depthManager) resyncWithSnapshot(ctx context.Context, sc depthStepCtx) ([]execution.FeedEvent, error) {
	snapID, snapBook, err := d.fetchDepthSnapshot(ctx, sc.up.Symbol)
	if err != nil {
		return nil, err
	}
	tsUs := sc.up.EventTime * 1000
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
	out := []execution.FeedEvent{
		{InstrumentID: sc.id, Board: sc.board, Fact: timeline.NewBookL2SnapshotFact(ts, 0, snapID, snapBook)},
	}
	sc.st.lastUpdateID = snapID
	sc.st.synced = true
	if isFirstSyncedUpdate(d.client.cfg.MarketType, snapID, sc.up) {
		sc.st.lastUpdateID = sc.up.FinalU
		out = append(out, execution.FeedEvent{InstrumentID: sc.id, Board: sc.board, Fact: timeline.NewBookL2DeltaFact(ts, 0, sc.up.FinalU, sc.book)})
	}
	if sc.st.haltedForGap {
		sc.st.haltedForGap = false
		out = append(out, d.buildGapClearEvents(sc.id, sc.board, ts)...)
	}
	return out, nil
}

func (d *depthManager) fetchDepthSnapshot(ctx context.Context, symbol string) (uint64, timeline.BookL2Payload, error) {
	path := "/api/v3/depth"
	if d.client.cfg.MarketType == spec.MarketPerp {
		path = "/fapi/v1/depth"
	}
	q := url.Values{}
	q.Set("symbol", symbol)
	q.Set("limit", "1000")
	res, err := d.client.http.do(ctx, restRequest{method: http.MethodGet, path: path, query: q})
	if err != nil {
		return 0, timeline.BookL2Payload{}, err
	}
	if res.statusCode != http.StatusOK {
		return 0, timeline.BookL2Payload{}, fmt.Errorf("%w: depth snapshot status=%d", ErrAPIRejected, res.statusCode)
	}
	return parseDepthSnapshot(res.body)
}

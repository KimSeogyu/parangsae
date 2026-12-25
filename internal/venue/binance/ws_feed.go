package binance

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type WSFeed struct {
	client *Client
	wsCfg  WSConfig
}

type wsChannels struct {
	msgCh  chan []byte
	feedCh chan execution.FeedEvent
	errCh  chan error
	depth  *depthManager
	cal    spec.Calendar
}

func NewWSFeed(c *Client, wsCfg WSConfig) *WSFeed {
	wsCfg.normalize()
	return &WSFeed{client: c, wsCfg: wsCfg}
}

func (f *WSFeed) BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]execution.FeedEvent, error) {
	return f.client.quote.BackfillRange(ctx, fromByInstrumentKind, toUs)
}

func (f *WSFeed) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	cal, _ := spec.CalendarByName("24x7")
	ch := &wsChannels{
		msgCh:  make(chan []byte, 256),
		feedCh: make(chan execution.FeedEvent, 256),
		errCh:  make(chan error, 16),
		depth:  newDepthManager(f.client),
		cal:    cal,
	}
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		f.superviseSession(ctx, false, ch)
	}()
	go func() {
		defer wg.Done()
		f.superviseSession(ctx, true, ch)
	}()
	go func() {
		defer wg.Done()
		f.consumeMessages(ctx, ch)
	}()
	go func() {
		wg.Wait()
		close(ch.feedCh)
		close(ch.errCh)
	}()
	return ch.feedCh, ch.errCh
}

func (f *WSFeed) superviseSession(ctx context.Context, user bool, ch *wsChannels) {
	delay := f.wsCfg.ReconnectBaseDelay
	for attempt := 0; ctx.Err() == nil; attempt++ {
		if err := f.runSessionAttempt(ctx, user, attempt, ch); err != nil {
			sendStreamErr(ctx, ch.errCh, err)
		}
		if ctx.Err() != nil {
			return
		}
		if err := sleepCtx(ctx, delay); err != nil {
			return
		}
		delay = min(delay*2, f.wsCfg.ReconnectMaxDelay)
	}
}

func (f *WSFeed) runSessionAttempt(ctx context.Context, user bool, attempt int, ch *wsChannels) error {
	if attempt > 0 && user {
		if err := f.reconcileGap(ctx, ch.feedCh); err != nil {
			sendStreamErr(ctx, ch.errCh, err)
		}
	}
	if user {
		return f.client.runUserWSSession(ctx, f.wsCfg, ch.msgCh)
	}
	return f.client.runMarketWSSession(ctx, f.wsCfg, ch.msgCh)
}

func (f *WSFeed) consumeMessages(ctx context.Context, ch *wsChannels) {
	for {
		select {
		case <-ctx.Done():
			return
		case raw, ok := <-ch.msgCh:
			if !ok {
				return
			}
			f.handleOneMessage(ctx, raw, ch)
		}
	}
}

func (f *WSFeed) handleOneMessage(ctx context.Context, raw []byte, ch *wsChannels) {
	res, err := parseWSMessage(raw, f.wsCfg.Realm, f.wsCfg.MarketType, ch.cal)
	if err != nil {
		sendStreamErr(ctx, ch.errCh, err)
		return
	}
	if res.isDepth {
		evs, _, derr := ch.depth.ApplyDepthUpdate(ctx, res.depth)
		if derr != nil {
			sendStreamErr(ctx, ch.errCh, derr)
		}
		emitFeedEvents(ctx, ch.feedCh, evs)
		return
	}
	emitFeedEvents(ctx, ch.feedCh, res.events)
}

func (f *WSFeed) reconcileGap(ctx context.Context, feedCh chan<- execution.FeedEvent) error {
	openOrders, err := f.client.QueryOpenOrders(ctx, f.wsCfg.Universe)
	if err != nil {
		return err
	}
	nowUs := f.client.http.nowFn().UnixMicro()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	board := boardForMarket(f.wsCfg.MarketType)
	for _, oo := range openOrders {
		meta := timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: f.wsCfg.Realm.String(),
			ClientOrderID: oo.ClientOrderID, VenueOrderID: oo.VenueOrderID,
		}
		emitFeedEvents(ctx, feedCh, []execution.FeedEvent{{
			InstrumentID: oo.InstrumentID, Board: board, Fact: timeline.NewControlFact(ts, timeline.FactOrderAck, 0, meta),
		}})
	}
	bal, _, err := f.client.QueryAccountState(ctx, f.wsCfg.Universe)
	if err != nil {
		return err
	}
	return f.emitReconcileMarksEvent(ctx, feedCh, bal, nowUs)
}

type reconcileMarkPayload struct {
	Price              fixed.Int128
	BidPrice           fixed.Int128
	AskPrice           fixed.Int128
	IndexPrice         fixed.Int128
	UnderlyingRefClose fixed.Int128
	TsUtcUs            int64
	BidTsUtcUs         int64
	AskTsUtcUs         int64
	HasBid             bool
	HasAsk             bool
}

type reconcileFXPayload struct {
	Rate    fixed.Int128 `json:"rate"`
	TsUtcUs int64        `json:"ts_utc_us"`
}

func (f *WSFeed) emitReconcileMarksEvent(ctx context.Context, feedCh chan<- execution.FeedEvent, bal execution.AccountBalanceReport, nowUs int64) error {
	if len(bal.Marks) == 0 && len(bal.FX) == 0 {
		return nil
	}
	marks := make(map[spec.InstrumentID]reconcileMarkPayload, len(bal.Marks))
	for id, m := range bal.Marks {
		ts := m.TsUtcUs
		if ts == 0 {
			ts = nowUs
		}
		marks[id] = reconcileMarkPayload{
			Price: m.Price, BidPrice: m.BidPrice, AskPrice: m.AskPrice,
			IndexPrice: m.IndexPrice, UnderlyingRefClose: m.UnderlyingRefClose,
			TsUtcUs: ts, BidTsUtcUs: ts, AskTsUtcUs: ts, HasBid: m.HasBid, HasAsk: m.HasAsk,
		}
	}
	fxMap := make(map[string]reconcileFXPayload, len(bal.FX))
	for k, v := range bal.FX {
		ts := v.TsUtcUs
		if ts == 0 {
			ts = nowUs
		}
		fxMap[k] = reconcileFXPayload{Rate: v.Rate, TsUtcUs: ts}
	}
	raw, err := json.Marshal(struct {
		Marks map[spec.InstrumentID]reconcileMarkPayload `json:"marks"`
		FX    map[string]reconcileFXPayload              `json:"fx"`
	}{Marks: marks, FX: fxMap})
	if err != nil {
		return err
	}
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	fact := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "reconcile_mark_snapshot",
		RealmKey: f.wsCfg.Realm.String(), RawJSON: raw,
	})
	emitFeedEvents(ctx, feedCh, []execution.FeedEvent{{Fact: fact}})
	return nil
}

func emitFeedEvents(ctx context.Context, feedCh chan<- execution.FeedEvent, evs []execution.FeedEvent) {
	for _, ev := range evs {
		select {
		case <-ctx.Done():
			return
		case feedCh <- ev:
		}
	}
}

func sendStreamErr(ctx context.Context, errCh chan<- error, err error) {
	select {
	case <-ctx.Done():
	case errCh <- err:
	default:
	}
}

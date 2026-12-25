package hyperliquid

import (
	"context"
	"encoding/json"
	"time"

	"github.com/coder/websocket"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	defaultWSReconnectBase = 250 * time.Millisecond
	defaultWSReconnectMax  = 15 * time.Second
)

type WSFeed struct {
	client             *Client
	cal                spec.Calendar
	ReconnectBaseDelay time.Duration
	ReconnectMaxDelay  time.Duration
}

func NewWSFeed(c *Client) *WSFeed {
	cal, _ := spec.CalendarByName("24x7")
	return &WSFeed{
		client:             c,
		cal:                cal,
		ReconnectBaseDelay: defaultWSReconnectBase,
		ReconnectMaxDelay:  defaultWSReconnectMax,
	}
}

func (f *WSFeed) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	feedCh := make(chan execution.FeedEvent, 256)
	errCh := make(chan error, 16)
	go func() {
		defer close(feedCh)
		defer close(errCh)
		f.runSupervisorLoop(ctx, feedCh, errCh)
	}()
	return feedCh, errCh
}

func (f *WSFeed) runSupervisorLoop(ctx context.Context, feedCh chan<- execution.FeedEvent, errCh chan<- error) {
	delay := f.ReconnectBaseDelay
	for attempt := 0; ctx.Err() == nil; attempt++ {
		if attempt > 0 {
			if err := f.reconcileGap(ctx, feedCh); err != nil {
				sendErr(ctx, errCh, err)
			}
		}
		if err := f.runSingleSession(ctx, feedCh); err != nil && ctx.Err() == nil {
			sendErr(ctx, errCh, err)
		}
		if ctx.Err() != nil {
			return
		}
		if err := sleepCtx(ctx, delay); err != nil {
			return
		}
		delay = min(delay*2, f.ReconnectMaxDelay)
	}
}

func (f *WSFeed) runSingleSession(ctx context.Context, feedCh chan<- execution.FeedEvent) error {
	conn, _, err := websocket.Dial(ctx, f.client.cfg.WSBaseURL, nil)
	if err != nil {
		return f.client.http.scrubErr(err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "closing") }()
	conn.SetReadLimit(MaxResponseBytes)
	if err := f.sendSubscriptions(ctx, conn); err != nil {
		return err
	}
	lastCandles := make(map[string]wireCandle)
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return f.client.http.scrubErr(err)
		}
		evs, err := f.parseWSMessage(data, lastCandles)
		if err != nil {
			return err
		}
		emitEvents(ctx, feedCh, evs)
	}
}

func (f *WSFeed) sendSubscriptions(ctx context.Context, conn *websocket.Conn) error {
	subs := f.buildSubscriptions()
	for _, sub := range subs {
		raw, err := json.Marshal(map[string]any{"method": "subscribe", "subscription": sub})
		if err != nil {
			return err
		}
		if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
			return f.client.http.scrubErr(err)
		}
	}
	return nil
}

func (f *WSFeed) buildSubscriptions() []map[string]any {
	user := f.client.cfg.Creds.TradingAddress()
	subs := []map[string]any{
		{"type": "userFills", "user": user},
		{"type": "orderUpdates", "user": user},
	}
	for _, id := range f.client.cfg.Universe {
		coin := f.wireCoinForID(id)
		subs = append(subs,
			map[string]any{"type": "candle", "coin": coin, "interval": f.client.cfg.BarInterval},
			map[string]any{"type": "activeAssetCtx", "coin": coin},
		)
		if f.client.cfg.EnableL2Book {
			subs = append(subs, map[string]any{"type": "l2Book", "coin": coin})
		}
	}
	return subs
}

func (f *WSFeed) wireCoinForID(id spec.InstrumentID) string {
	f.client.metaMu.RLock()
	m, ok := f.client.metaByID[id]
	f.client.metaMu.RUnlock()
	if ok && m.Coin != "" {
		return m.Coin
	}
	if d := f.client.cfg.DexByInstrument[id]; d != "" {
		return d + ":" + id.NativeSymbol
	}
	if f.client.cfg.HIP3Dex != "" {
		return f.client.cfg.HIP3Dex + ":" + id.NativeSymbol
	}
	return id.NativeSymbol
}

func (f *WSFeed) reconcileGap(ctx context.Context, feedCh chan<- execution.FeedEvent) error {
	openOrders, err := f.client.QueryOpenOrders(ctx, f.client.cfg.Universe)
	if err != nil {
		return err
	}
	nowUs := f.client.nowUs()
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	for _, oo := range openOrders {
		meta := timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile, RealmKey: f.client.cfg.Realm.String(),
			ClientOrderID: oo.ClientOrderID, VenueOrderID: oo.VenueOrderID,
		}
		emitEvents(ctx, feedCh, []execution.FeedEvent{{
			InstrumentID: oo.InstrumentID, Board: spec.BoardPERP, Fact: timeline.NewControlFact(ts, timeline.FactOrderAck, 0, meta),
		}})
	}
	bal, _, err := f.client.QueryAccountState(ctx, f.client.cfg.Universe)
	if err != nil {
		return err
	}
	return f.emitReconcileMarks(ctx, feedCh, bal, nowUs)
}

type hlReconcileMark struct {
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

func (f *WSFeed) emitReconcileMarks(ctx context.Context, feedCh chan<- execution.FeedEvent, bal execution.AccountBalanceReport, nowUs int64) error {
	if len(bal.Marks) == 0 {
		return nil
	}
	marks := make(map[spec.InstrumentID]hlReconcileMark, len(bal.Marks))
	for id, m := range bal.Marks {
		ts := m.TsUtcUs
		if ts == 0 {
			ts = nowUs
		}
		marks[id] = hlReconcileMark{
			Price: m.Price, BidPrice: m.BidPrice, AskPrice: m.AskPrice,
			IndexPrice: m.IndexPrice, UnderlyingRefClose: m.UnderlyingRefClose,
			TsUtcUs: ts, BidTsUtcUs: ts, AskTsUtcUs: ts, HasBid: m.HasBid, HasAsk: m.HasAsk,
		}
	}
	raw, err := json.Marshal(struct {
		Marks map[spec.InstrumentID]hlReconcileMark `json:"marks"`
		FX    map[string]any                        `json:"fx"`
	}{Marks: marks, FX: map[string]any{}})
	if err != nil {
		return err
	}
	ts := timeline.Timestamps{SourceEvent: nowUs, SourceAvailable: nowUs, LocalReceived: nowUs}
	fact := timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "reconcile_mark_snapshot",
		RealmKey: f.client.cfg.Realm.String(), RawJSON: raw,
	})
	emitEvents(ctx, feedCh, []execution.FeedEvent{{Fact: fact}})
	return nil
}

func emitEvents(ctx context.Context, feedCh chan<- execution.FeedEvent, evs []execution.FeedEvent) {
	for _, ev := range evs {
		select {
		case <-ctx.Done():
			return
		case feedCh <- ev:
		}
	}
}

func sendErr(ctx context.Context, errCh chan<- error, err error) {
	select {
	case <-ctx.Done():
	case errCh <- err:
	default:
	}
}

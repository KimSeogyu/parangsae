package binance

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type Feed struct {
	cfg        FeedConfig
	quote      *QuoteClient
	nowFn      func() time.Time
	seq        atomic.Uint64
	resyncs    atomic.Int64
	reconnects atomic.Int64
	errMu      sync.Mutex
	lastErr    error
}

func NewFeed(cfg FeedConfig) (*Feed, error) {
	if err := validateFeedConfig(&cfg); err != nil {
		return nil, err
	}
	q, err := NewQuoteClient(QuoteConfig{
		Venue:   cfg.Venue,
		BaseURL: cfg.RESTBaseURL,
		WSURL:   cfg.WSURL,
	})
	if err != nil {
		return nil, err
	}
	return &Feed{
		cfg:   cfg,
		quote: q,
		nowFn: time.Now,
	}, nil
}

func (f *Feed) SetNowFn(fn func() time.Time) {
	if fn == nil {
		f.nowFn = time.Now
		return
	}
	f.nowFn = fn
}

func (f *Feed) ResyncCount() int64 {
	return f.resyncs.Load()
}

func (f *Feed) ReconnectCount() int64 {
	return f.reconnects.Load()
}

func (f *Feed) LastError() error {
	f.errMu.Lock()
	defer f.errMu.Unlock()
	return f.lastErr
}

func (f *Feed) setLastError(err error) {
	f.errMu.Lock()
	f.lastErr = err
	f.errMu.Unlock()
}

func (f *Feed) streamNames() []string {
	var streams []string
	for _, sym := range f.cfg.Symbols {
		low := strings.ToLower(sym)
		if f.cfg.SubscribeTrades {
			streams = append(streams, low+"@trade")
		}
		if f.cfg.SubscribeBookTicker {
			streams = append(streams, low+"@bookTicker")
		}
		if f.cfg.SubscribeDepth {
			streams = append(streams, low+"@depth@100ms")
		}
	}
	return streams
}

func (f *Feed) Run(ctx context.Context, out chan<- timeline.Fact) error {
	if ctx == nil {
		ctx = context.Background()
	}
	backoff := f.cfg.InitialBackoff
	attempt := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if attempt > 0 {
			f.reconnects.Add(1)
		}
		attempt++
		hadMsg, err := f.runOnce(ctx, out)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if hadMsg {
			backoff = f.cfg.InitialBackoff
		}
		if err != nil {
			f.setLastError(err)
		}
		if sleepErr := sleepCtx(ctx, backoff); sleepErr != nil {
			return sleepErr
		}
		backoff = min(backoff*2, f.cfg.MaxBackoff)
	}
}

func (f *Feed) runOnce(ctx context.Context, out chan<- timeline.Fact) (bool, error) {
	dialCtx, cancelDial := context.WithTimeout(ctx, 15*time.Second)
	conn, resp, err := websocket.Dial(dialCtx, f.cfg.WSURL, &websocket.DialOptions{})
	cancelDial()
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
	conn.SetReadLimit(maxWSMessageBytes)
	if err := f.sendSubscribe(ctx, conn); err != nil {
		return false, err
	}
	return f.pumpSession(ctx, conn, out)
}

func (f *Feed) sendSubscribe(ctx context.Context, conn *websocket.Conn) error {
	sub := struct {
		Method string   `json:"method"`
		Params []string `json:"params"`
		ID     int64    `json:"id"`
	}{
		Method: "SUBSCRIBE",
		Params: f.streamNames(),
		ID:     1,
	}
	raw, err := json.Marshal(sub)
	if err != nil {
		return err
	}
	wCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(wCtx, websocket.MessageText, raw)
}

type wsReadMsg struct {
	data []byte
	err  error
}

type wsSession struct {
	feed    *Feed
	tracker *depthTracker
	snapCh  chan depthSnapResult
	out     chan<- timeline.Fact
}

func (f *Feed) pumpSession(ctx context.Context, conn *websocket.Conn, out chan<- timeline.Fact) (bool, error) {
	sessCtx, cancelSess := context.WithCancel(ctx)
	defer cancelSess()

	readCh := make(chan wsReadMsg, 32)
	sess := &wsSession{
		feed:    f,
		tracker: newDepthTracker(f.cfg.Venue),
		snapCh:  make(chan depthSnapResult, 8),
		out:     out,
	}
	go readWSLoop(sessCtx, conn, readCh)

	hadMsg := false
	for {
		select {
		case <-ctx.Done():
			return hadMsg, ctx.Err()
		case msg := <-readCh:
			if msg.err != nil {
				return hadMsg, msg.err
			}
			hadMsg = true
			if err := sess.handleData(sessCtx, msg.data); err != nil {
				return hadMsg, err
			}
		case snap := <-sess.snapCh:
			if snap.err != nil {
				return hadMsg, snap.err
			}
			if err := sess.handleSnapshot(sessCtx, snap); err != nil {
				return hadMsg, err
			}
		}
	}
}

func readWSLoop(ctx context.Context, conn *websocket.Conn, readCh chan<- wsReadMsg) {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			select {
			case readCh <- wsReadMsg{err: err}:
			case <-ctx.Done():
			}
			return
		}
		select {
		case readCh <- wsReadMsg{data: data}:
		case <-ctx.Done():
			return
		}
	}
}

func (s *wsSession) handleData(ctx context.Context, data []byte) error {
	ev, err := parseWSMessage(s.feed.cfg.Venue, s.feed.nowFn(), &s.feed.seq, data)
	if err != nil {
		return err
	}
	if ev.hasFact {
		return emitFact(ctx, s.out, ev.fact)
	}
	if !ev.hasDepth {
		return nil
	}
	facts, needSnap, isResync := s.tracker.onUpdate(ev.depthUpdate, s.feed.nowFn(), func() uint64 { return s.feed.seq.Add(1) })
	if isResync {
		s.feed.resyncs.Add(1)
	}
	if needSnap {
		go s.feed.fetchDepthSnapshotAsync(ctx, ev.depthUpdate.Symbol, s.snapCh)
	}
	return emitFacts(ctx, s.out, facts)
}

func (s *wsSession) handleSnapshot(ctx context.Context, snap depthSnapResult) error {
	facts, needResnap := s.tracker.onSnapshot(snap, s.feed.nowFn(), func() uint64 { return s.feed.seq.Add(1) })
	if err := emitFacts(ctx, s.out, facts); err != nil {
		return err
	}
	if needResnap {
		go s.feed.fetchDepthSnapshotAsync(ctx, snap.symbol, s.snapCh)
	}
	return nil
}

func (f *Feed) fetchDepthSnapshotAsync(ctx context.Context, symbol string, snapCh chan<- depthSnapResult) {
	endpoint := "/api/v3/depth"
	if f.cfg.Venue == VenuePerp {
		endpoint = "/fapi/v1/depth"
	}
	params := url.Values{}
	params.Set("symbol", symbol)
	params.Set("limit", strconv.Itoa(f.cfg.DepthLimit))

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	res, err := f.quote.inner.getPublic(reqCtx, endpoint, params)
	cancel()
	var out depthSnapResult
	if err != nil {
		out = depthSnapResult{symbol: symbol, err: err}
	} else if res.statusCode != http.StatusOK {
		out = depthSnapResult{symbol: symbol, err: f.quote.inner.apiError("ws_depth_snapshot", res)}
	} else {
		ob, evMs, pErr := parseRESTDepthSnapshot(symbol, venueMarket(f.cfg.Venue), f.nowFn(), res.body)
		out = depthSnapResult{symbol: symbol, snapshot: ob, eventMs: evMs, err: pErr}
	}
	select {
	case snapCh <- out:
	case <-ctx.Done():
	}
}

func emitFacts(ctx context.Context, out chan<- timeline.Fact, facts []timeline.Fact) error {
	for _, fact := range facts {
		if err := emitFact(ctx, out, fact); err != nil {
			return err
		}
	}
	return nil
}

func emitFact(ctx context.Context, out chan<- timeline.Fact, fact timeline.Fact) error {
	if out == nil {
		return nil
	}
	select {
	case out <- fact:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

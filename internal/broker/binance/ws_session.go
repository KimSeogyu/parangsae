package binance

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wsReadMsg struct {
	data []byte
	err  error
}

type sessionResult struct {
	resetBackoff bool
	retryAfter   time.Duration
	err          error
}

type wsSession struct {
	feed        *Feed
	tracker     *depthTracker
	snapCh      chan depthSnapResult
	out         chan<- timeline.Fact
	resnapDelay map[string]time.Duration
	idle        *time.Timer
	progressed  bool
}

func (f *Feed) pumpSession(ctx context.Context, conn *websocket.Conn, out chan<- timeline.Fact) sessionResult {
	sessCtx, cancelSess := context.WithCancel(ctx)
	defer cancelSess()

	readCh := make(chan wsReadMsg, 32)
	sess := &wsSession{
		feed:        f,
		tracker:     newDepthTracker(f.cfg.Venue),
		snapCh:      make(chan depthSnapResult, 8),
		out:         out,
		resnapDelay: make(map[string]time.Duration),
		idle:        time.NewTimer(f.cfg.IdleTimeout),
	}
	defer sess.idle.Stop()
	go readWSLoop(sessCtx, conn, readCh)

	for {
		select {
		case <-ctx.Done():
			return sess.ended(ctx.Err())
		case <-sess.idle.C:
			return sessionResult{resetBackoff: true, err: fmt.Errorf("%w for %s", ErrFeedIdle, f.cfg.IdleTimeout)}
		case msg := <-readCh:
			if msg.err != nil {
				return sess.ended(msg.err)
			}
			if err := sess.handleData(sessCtx, msg.data); err != nil {
				return sess.ended(err)
			}
		case snap := <-sess.snapCh:
			if snap.err != nil {
				return sessionResult{resetBackoff: sess.tracker.state(snap.symbol).hasSynced, retryAfter: snap.retryAfter, err: snap.err}
			}
			if err := sess.handleSnapshot(sessCtx, snap); err != nil {
				return sess.ended(err)
			}
		}
	}
}

func (s *wsSession) ended(err error) sessionResult {
	return sessionResult{resetBackoff: s.progressed, err: err}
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
	if !ev.hasFact && !ev.hasDepth {
		return nil
	}
	defer s.idle.Reset(s.feed.cfg.IdleTimeout)
	if ev.hasFact {
		if !s.feed.cfg.SubscribeDepth {
			s.progressed = true
		}
		return emitFact(ctx, s.out, ev.fact)
	}
	facts, needSnap, isResync := s.tracker.onUpdate(ev.depthUpdate, s.feed.nowFn(), func() uint64 { return s.feed.seq.Add(1) })
	if isResync {
		s.feed.resyncs.Add(1)
	}
	if needSnap {
		go s.feed.fetchDepthSnapshotAsync(ctx, ev.depthUpdate.Symbol, 0, s.snapCh)
	}
	return emitFacts(ctx, s.out, facts)
}

func (s *wsSession) handleSnapshot(ctx context.Context, snap depthSnapResult) error {
	facts, needResnap := s.tracker.onSnapshot(snap, s.feed.nowFn(), func() uint64 { return s.feed.seq.Add(1) })
	if err := emitFacts(ctx, s.out, facts); err != nil {
		return err
	}
	synced := len(facts) > 0
	if synced {
		s.progressed = true
		s.idle.Reset(s.feed.cfg.IdleTimeout)
		delete(s.resnapDelay, snap.symbol)
	}
	if !needResnap {
		return nil
	}
	var delay time.Duration
	if !synced {
		delay = s.nextResnapDelay(snap.symbol)
	}
	go s.feed.fetchDepthSnapshotAsync(ctx, snap.symbol, delay, s.snapCh)
	return nil
}

func (s *wsSession) nextResnapDelay(symbol string) time.Duration {
	cfg := s.feed.cfg
	delay := min(max(2*s.resnapDelay[symbol], cfg.InitialBackoff), cfg.MaxBackoff)
	s.resnapDelay[symbol] = delay
	return delay
}

func (f *Feed) fetchDepthSnapshotAsync(ctx context.Context, symbol string, delay time.Duration, snapCh chan<- depthSnapResult) {
	if err := sleepCtx(ctx, delay); err != nil {
		return
	}
	select {
	case snapCh <- f.fetchDepthSnapshot(ctx, symbol):
	case <-ctx.Done():
	}
}

func (f *Feed) fetchDepthSnapshot(ctx context.Context, symbol string) depthSnapResult {
	endpoint := "/api/v3/depth"
	if f.cfg.Venue == VenuePerp {
		endpoint = "/fapi/v1/depth"
	}
	params := url.Values{}
	params.Set("symbol", symbol)
	params.Set("limit", strconv.Itoa(f.cfg.DepthLimit))

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := f.quote.inner.getPublic(reqCtx, endpoint, params)
	if err != nil {
		return depthSnapResult{symbol: symbol, err: err}
	}
	if res.statusCode != http.StatusOK {
		snap := depthSnapResult{symbol: symbol, err: f.quote.inner.apiError("ws_depth_snapshot", res)}
		if res.statusCode == http.StatusTooManyRequests {
			snap.retryAfter = parseRetryAfter(res.header, f.cfg.MaxBackoff)
		}
		return snap
	}
	ob, evMs, err := parseRESTDepthSnapshot(symbol, venueMarket(f.cfg.Venue), f.nowFn(), res.body)
	return depthSnapResult{symbol: symbol, snapshot: ob, eventMs: evMs, err: err}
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

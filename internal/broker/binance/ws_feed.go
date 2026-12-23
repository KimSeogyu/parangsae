package binance

import (
	"context"
	"encoding/json"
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
		res := f.runOnce(ctx, out)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if res.resetBackoff {
			backoff = f.cfg.InitialBackoff
		}
		f.setLastError(res.err)
		if sleepErr := sleepCtx(ctx, max(backoff, res.retryAfter)); sleepErr != nil {
			return sleepErr
		}
		backoff = min(backoff*2, f.cfg.MaxBackoff)
	}
}

func (f *Feed) runOnce(ctx context.Context, out chan<- timeline.Fact) sessionResult {
	dialCtx, cancelDial := context.WithTimeout(ctx, 15*time.Second)
	conn, resp, err := websocket.Dial(dialCtx, f.cfg.WSURL, &websocket.DialOptions{})
	cancelDial()
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return sessionResult{err: err}
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
	conn.SetReadLimit(maxWSMessageBytes)
	if err := f.sendSubscribe(ctx, conn); err != nil {
		return sessionResult{err: err}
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

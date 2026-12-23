package binance

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	subscribeAckFrame = `{"result":null,"id":1}`
	spotDepthFrame    = `{"e":"depthUpdate","E":1700000000000,"s":"BTCUSDT","U":100,"u":101,"b":[],"a":[]}`
	spotDepthGapFrame = `{"e":"depthUpdate","E":1700000000200,"s":"BTCUSDT","U":200,"u":201,"b":[],"a":[]}`
	ethDepthFrame     = `{"e":"depthUpdate","E":1700000000000,"s":"ETHUSDT","U":100,"u":101,"b":[],"a":[]}`
	spotTradeFrame    = `{"e":"trade","E":1700000000100,"s":"BTCUSDT","t":1,"p":"65000","q":"0.1","T":1700000000100,"m":false,"M":true}`
)

type feedVenue struct {
	conns        atomic.Int64
	snapshots    atomic.Int64
	frames       []string
	hangUp       bool
	repeat       string
	every        time.Duration
	brokenSymbol string
	depth        func(w http.ResponseWriter, call int64)
}

func (v *feedVenue) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/depth") {
		if r.URL.Query().Get("symbol") == v.brokenSymbol {
			time.Sleep(20 * time.Millisecond)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		v.depth(w, v.snapshots.Add(1))
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	if _, _, err := conn.Read(r.Context()); err != nil {
		return
	}
	v.conns.Add(1)
	for _, frame := range v.frames {
		if err := conn.Write(r.Context(), websocket.MessageText, []byte(frame)); err != nil {
			return
		}
	}
	for v.repeat != "" {
		if err := conn.Write(r.Context(), websocket.MessageText, []byte(v.repeat)); err != nil {
			return
		}
		time.Sleep(v.every)
	}
	if v.hangUp {
		time.Sleep(20 * time.Millisecond)
		return
	}
	_, _, _ = conn.Read(r.Context())
}

func startFeed(t *testing.T, v *feedVenue, cfg FeedConfig) (*Feed, <-chan timeline.Fact) {
	t.Helper()
	srv := httptest.NewServer(v)
	t.Cleanup(srv.Close)
	cfg.WSURL = "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	cfg.RESTBaseURL = srv.URL
	if cfg.Symbols == nil {
		cfg.Symbols = []string{"BTCUSDT"}
	}
	feed, err := NewFeed(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan timeline.Fact, 256)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = feed.Run(ctx, out)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return feed, out
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func serveDepthSnapshot(w http.ResponseWriter, lastUpdateID string) {
	_, _ = w.Write([]byte(`{"lastUpdateId":` + lastUpdateID + `,"bids":[["65000","1"]],"asks":[["65001","1"]]}`))
}

func TestFeedWaitsRetryAfterWhenDepthSnapshotIsRateLimited(t *testing.T) {
	v := &feedVenue{
		frames: []string{subscribeAckFrame, spotDepthFrame},
		depth: func(w http.ResponseWriter, _ int64) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":-1003,"msg":"Too many requests"}`))
		},
	}
	feed, _ := startFeed(t, v, FeedConfig{Venue: VenueSpot, SubscribeDepth: true, InitialBackoff: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond})
	waitUntil(t, "the rate limit error", func() bool { return feed.LastError() != nil })
	time.Sleep(400 * time.Millisecond)
	if v.snapshots.Load() != 1 || v.conns.Load() != 1 {
		t.Fatalf("feed must stay away for Retry-After: snapshots=%d connections=%d", v.snapshots.Load(), v.conns.Load())
	}
}

func TestFeedBacksOffWhileDepthSnapshotsKeepFailing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frames []string
		cfg    FeedConfig
	}{
		{"depth only", []string{subscribeAckFrame, spotDepthFrame}, FeedConfig{Venue: VenueSpot, SubscribeDepth: true}},
		{"trades still arriving", []string{subscribeAckFrame, spotTradeFrame, spotDepthFrame}, FeedConfig{Venue: VenueSpot, SubscribeTrades: true, SubscribeDepth: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &feedVenue{
				frames: tc.frames,
				depth:  func(w http.ResponseWriter, _ int64) { w.WriteHeader(http.StatusInternalServerError) },
			}
			tc.cfg.InitialBackoff = 20 * time.Millisecond
			startFeed(t, v, tc.cfg)
			waitUntil(t, "a retry", func() bool { return v.conns.Load() >= 3 })
			time.Sleep(600 * time.Millisecond)
			if n := v.conns.Load(); n > 8 {
				t.Fatalf("want at most 8 connections with exponential backoff, got %d", n)
			}
		})
	}
}

func TestFeedBacksOffWhenConnectionDropsBeforeDepthSyncs(t *testing.T) {
	v := &feedVenue{
		frames: []string{spotTradeFrame, spotDepthFrame},
		hangUp: true,
		depth:  func(w http.ResponseWriter, _ int64) { serveDepthSnapshot(w, "1") },
	}
	startFeed(t, v, FeedConfig{Venue: VenueSpot, SubscribeTrades: true, SubscribeDepth: true, InitialBackoff: 20 * time.Millisecond})
	waitUntil(t, "a retry", func() bool { return v.conns.Load() >= 3 })
	time.Sleep(600 * time.Millisecond)
	if n := v.conns.Load(); n > 8 {
		t.Fatalf("trades must not reset the delay while depth is unsynced: got %d connections", n)
	}
}

func TestFeedBacksOffWhileDepthSnapshotIsStale(t *testing.T) {
	v := &feedVenue{
		frames: []string{spotDepthFrame},
		depth:  func(w http.ResponseWriter, _ int64) { serveDepthSnapshot(w, "1") },
	}
	startFeed(t, v, FeedConfig{Venue: VenueSpot, SubscribeDepth: true, InitialBackoff: 20 * time.Millisecond})
	waitUntil(t, "a retry", func() bool { return v.snapshots.Load() >= 3 })
	time.Sleep(600 * time.Millisecond)
	if n := v.snapshots.Load(); n > 8 {
		t.Fatalf("want at most 8 snapshot requests with exponential backoff, got %d", n)
	}
}

func TestFeedSyncsOnceStaleDepthSnapshotCatchesUp(t *testing.T) {
	v := &feedVenue{
		frames: []string{spotDepthFrame},
		depth: func(w http.ResponseWriter, call int64) {
			if call < 3 {
				serveDepthSnapshot(w, "1")
				return
			}
			serveDepthSnapshot(w, "100")
		},
	}
	_, out := startFeed(t, v, FeedConfig{Venue: VenueSpot, SubscribeDepth: true, InitialBackoff: 5 * time.Millisecond})
	waitUntil(t, "the snapshot and its delta", func() bool { return len(out) == 2 })
	if v.snapshots.Load() != 3 || v.conns.Load() != 1 {
		t.Fatalf("want 3 snapshot requests on one connection, got %d on %d", v.snapshots.Load(), v.conns.Load())
	}
}

func TestFeedReconnectsQuicklyAfterProductiveSessions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frames []string
		cfg    FeedConfig
	}{
		{"depth synced", []string{spotDepthFrame}, FeedConfig{Venue: VenueSpot, SubscribeDepth: true}},
		{"trades received", []string{spotTradeFrame}, FeedConfig{Venue: VenueSpot, SubscribeTrades: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &feedVenue{
				frames: tc.frames,
				hangUp: true,
				depth:  func(w http.ResponseWriter, _ int64) { serveDepthSnapshot(w, "100") },
			}
			tc.cfg.InitialBackoff = 10 * time.Millisecond
			startFeed(t, v, tc.cfg)
			waitUntil(t, "12 connections", func() bool { return v.conns.Load() >= 12 })
		})
	}
}

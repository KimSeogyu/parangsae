package binance

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wsMockServer struct {
	mu           sync.Mutex
	snapSeq      uint64
	connCount    atomic.Int32
	dropFirst    bool
	perpMode     bool
	sendGapOnRun bool
}

func (s *wsMockServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v3/depth" || r.URL.Path == "/fapi/v1/depth" {
		s.mu.Lock()
		seq := s.snapSeq
		s.mu.Unlock()
		if seq == 0 {
			seq = 100
		}
		_, _ = w.Write([]byte(s.depthSnapshotJSON(seq)))
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	_, _, err = conn.Read(ctx)
	if err != nil {
		return
	}
	n := s.connCount.Add(1)
	if s.dropFirst && n == 1 {
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"e":"trade","E":1700000000100,"s":"BTCUSDT","t":1,"p":"65000.00","q":"0.10","T":1700000000100,"m":false}`))
		_ = conn.Close(websocket.StatusInternalError, "simulated drop")
		return
	}
	s.emitMockStream(ctx, conn)
	<-ctx.Done()
}

func (s *wsMockServer) depthSnapshotJSON(seq uint64) string {
	return `{"lastUpdateId":` + formatUint(seq) + `,"E":1700000000150,"bids":[["65000.00","1.5"]],"asks":[["65001.00","2.0"]]}`
}

func (s *wsMockServer) emitMockStream(ctx context.Context, conn *websocket.Conn) {
	frames := s.spotFrames()
	if s.perpMode {
		frames = s.perpFrames()
	}
	for i, frame := range frames {
		if s.sendGapOnRun && i == 2 {
			s.mu.Lock()
			s.snapSeq = 200
			s.mu.Unlock()
		}
		_ = conn.Write(ctx, websocket.MessageText, []byte(frame))
		time.Sleep(15 * time.Millisecond)
	}
}

func (s *wsMockServer) spotFrames() []string {
	if s.sendGapOnRun {
		return []string{
			`{"e":"depthUpdate","E":1700000000160,"s":"BTCUSDT","U":99,"u":102,"b":[["65000.00","1.7"]],"a":[]}`,
			`{"e":"depthUpdate","E":1700000000170,"s":"BTCUSDT","U":103,"u":104,"b":[["65000.00","1.8"]],"a":[]}`,
			`{"e":"depthUpdate","E":1700000000180,"s":"BTCUSDT","U":198,"u":202,"b":[["65000.50","3.0"]],"a":[]}`,
			`{"e":"depthUpdate","E":1700000000190,"s":"BTCUSDT","U":203,"u":205,"b":[],"a":[["65001.50","1.0"]]}`,
		}
	}
	return []string{
		`{"stream":"btcusdt@trade","data":{"e":"trade","E":1700000000100,"s":"BTCUSDT","t":11,"p":"65000.25","q":"0.20","T":1700000000100,"m":true}}`,
		`{"u":55,"s":"BTCUSDT","b":"65000.00","B":"1.0","a":"65001.00","A":"2.0"}`,
		`{"e":"depthUpdate","E":1700000000160,"s":"BTCUSDT","U":99,"u":102,"b":[["65000.00","1.7"]],"a":[]}`,
		`{"e":"depthUpdate","E":1700000000170,"s":"BTCUSDT","U":103,"u":105,"b":[],"a":[["65001.00","2.5"]]}`,
	}
}

func (s *wsMockServer) perpFrames() []string {
	return []string{
		`{"e":"bookTicker","u":77,"E":1700000000120,"T":1700000000110,"s":"BTCUSDT","b":"65010.00","B":"3.0","a":"65011.00","A":"4.0"}`,
		`{"e":"depthUpdate","E":1700000000160,"T":1700000000155,"s":"BTCUSDT","U":98,"u":103,"pu":97,"b":[["65010.00","3.5"]],"a":[]}`,
		`{"e":"depthUpdate","E":1700000000170,"T":1700000000165,"s":"BTCUSDT","U":104,"u":108,"pu":103,"b":[],"a":[["65011.00","4.5"]]}`,
	}
}

func formatUint(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func TestWSFeedSpotTradesQuotesDepthAndReconnect(t *testing.T) {
	ms := &wsMockServer{snapSeq: 100, dropFirst: true}
	srv := httptest.NewServer(http.HandlerFunc(ms.serveHTTP))
	defer srv.Close()
	wsURL := "ws" + srv.URL[len("http"):]

	feed, err := NewFeed(FeedConfig{
		Venue:               VenueSpot,
		WSURL:               wsURL,
		RESTBaseURL:         srv.URL,
		Symbols:             []string{"BTCUSDT"},
		SubscribeTrades:     true,
		SubscribeBookTicker: true,
		SubscribeDepth:      true,
		InitialBackoff:      10 * time.Millisecond,
		MaxBackoff:          40 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	feed.SetNowFn(func() time.Time { return time.UnixMilli(1700000001000) })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out := make(chan timeline.Fact, 32)
	done := make(chan error, 1)
	go func() {
		done <- feed.Run(ctx, out)
	}()

	var facts []timeline.Fact
	for len(facts) < 6 {
		select {
		case f := <-out:
			facts = append(facts, f)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for 6 facts, got %d (lastErr=%v)", len(facts), feed.LastError())
		}
	}
	cancel()
	if runErr := <-done; !errors.Is(runErr, context.Canceled) {
		t.Fatalf("expected context.Canceled on stop, got %v", runErr)
	}

	if feed.ReconnectCount() < 1 {
		t.Fatalf("expected reconnect after first drop, got %d", feed.ReconnectCount())
	}
	stream, err := timeline.NewStream(facts)
	if err != nil || stream.Len() != 6 {
		t.Fatalf("facts must build valid causal timeline.Stream: len=%d err=%v", stream.Len(), err)
	}
	var sawTrade, sawL1, sawSnap, sawDelta bool
	for _, f := range facts {
		if f.TS.Available.Micros() < f.TS.Event.Micros() || f.TS.Event.Micros() <= 0 || f.TS.Received.Micros() <= 0 {
			t.Fatalf("invalid causal timestamps: %+v", f.TS)
		}
		switch p := f.Payload.(type) {
		case pit.TradeTick:
			sawTrade = true
		case pit.QuoteL1:
			sawL1 = true
		case pit.OrderBookL2:
			if p.IsSnapshot {
				sawSnap = true
			} else {
				sawDelta = true
			}
		}
	}
	if !sawTrade || !sawL1 || !sawSnap || !sawDelta {
		t.Fatalf("missing expected fact kinds: trade=%v l1=%v snap=%v delta=%v", sawTrade, sawL1, sawSnap, sawDelta)
	}
}

func TestWSFeedDepthSequenceGapTriggersResync(t *testing.T) {
	ms := &wsMockServer{snapSeq: 100, sendGapOnRun: true}
	srv := httptest.NewServer(http.HandlerFunc(ms.serveHTTP))
	defer srv.Close()
	wsURL := "ws" + srv.URL[len("http"):]

	feed, err := NewFeed(FeedConfig{
		Venue:          VenueSpot,
		WSURL:          wsURL,
		RESTBaseURL:    srv.URL,
		Symbols:        []string{"BTCUSDT"},
		SubscribeDepth: true,
		InitialBackoff: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out := make(chan timeline.Fact, 32)
	done := make(chan error, 1)
	go func() {
		done <- feed.Run(ctx, out)
	}()

	var snapshots int
	var deltas int
	for snapshots < 2 || deltas < 3 {
		select {
		case f := <-out:
			if ob, ok := f.Payload.(pit.OrderBookL2); ok {
				if ob.IsSnapshot {
					snapshots++
				} else {
					deltas++
				}
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for resync snapshot: snaps=%d deltas=%d resyncs=%d", snapshots, deltas, feed.ResyncCount())
		}
	}
	cancel()
	if runErr := <-done; !errors.Is(runErr, context.Canceled) {
		t.Fatalf("expected context.Canceled on stop, got %v", runErr)
	}
	if feed.ResyncCount() < 1 {
		t.Fatalf("expected ResyncCount >= 1, got %d", feed.ResyncCount())
	}
}

func TestWSFeedPerpBookTickerAndPUDepthRule(t *testing.T) {
	ms := &wsMockServer{snapSeq: 100, perpMode: true}
	srv := httptest.NewServer(http.HandlerFunc(ms.serveHTTP))
	defer srv.Close()
	wsURL := "ws" + srv.URL[len("http"):]

	feed, err := NewFeed(FeedConfig{
		Venue:               VenuePerp,
		WSURL:               wsURL,
		RESTBaseURL:         srv.URL,
		Symbols:             []string{"BTCUSDT"},
		SubscribeBookTicker: true,
		SubscribeDepth:      true,
		InitialBackoff:      10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out := make(chan timeline.Fact, 16)
	done := make(chan error, 1)
	go func() {
		done <- feed.Run(ctx, out)
	}()

	var got []timeline.Fact
	for len(got) < 4 {
		select {
		case f := <-out:
			got = append(got, f)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for perp facts, got %d", len(got))
		}
	}
	cancel()
	if runErr := <-done; !errors.Is(runErr, context.Canceled) {
		t.Fatalf("expected context.Canceled on stop, got %v", runErr)
	}
	if feed.ResyncCount() != 0 {
		t.Fatalf("clean perp pu sequence must not resync, got %d", feed.ResyncCount())
	}
}

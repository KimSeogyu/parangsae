package hyperliquid_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/hyperliquid"
)

func TestWSFeedStreamAndReconnectGap(t *testing.T) {
	var connNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/info" {
			body, _ := io.ReadAll(r.Body)
			handleAccountLedgerInfo(w, body)
			return
		}
		if r.URL.Path == "/ws" {
			handleMockWSConn(w, r, int(connNum.Add(1)))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	feed := buildTestWSFeed(t, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	feedCh, errCh := feed.Stream(ctx)
	got := collectFeedKinds(t, ctx, feedCh, errCh)
	cancel()
	drainFeedErrors(errCh)
	for _, want := range []timeline.FactKind{
		timeline.FactBookL2Snapshot, timeline.FactQuoteL1, timeline.FactMarkIndex,
		timeline.FactFundingRate, timeline.FactBar, timeline.FactOrderFill,
		timeline.FactOrderAck, timeline.FactOrderCancel, timeline.FactOrderReject,
		timeline.FactRiskControlEvent,
	} {
		if !got[want] {
			t.Fatalf("missing expected FeedEvent kind %v (got=%v)", want, got)
		}
	}
}

func buildTestWSFeedAndClient(t *testing.T, baseURL string) (*hyperliquid.WSFeed, *hyperliquid.Client) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(baseURL, "http") + "/ws"
	reg := testHLRegistry(t, baseURL, wsURL)
	cfg := hyperliquid.Config{
		Realm:       spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "acct1"},
		MarketType:  spec.MarketPerp,
		Registry:    reg,
		RESTBaseURL: baseURL,
		WSBaseURL:   wsURL,
		Creds: hyperliquid.Credentials{
			AgentPrivateKey: testPrivHex,
			AccountAddress:  testAccountAddr,
		},
		Universe: []spec.InstrumentID{
			{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"},
		},
		EnableL2Book: true,
	}
	ports, err := hyperliquid.NewVenuePorts(cfg)
	if err != nil {
		t.Fatalf("NewVenuePorts: %v", err)
	}
	feed := ports.Feed.(*hyperliquid.WSFeed)
	feed.ReconnectBaseDelay = 20 * time.Millisecond
	feed.ReconnectMaxDelay = 50 * time.Millisecond
	return feed, ports.Exec.(*hyperliquid.Client)
}

func buildTestWSFeed(t *testing.T, baseURL string) *hyperliquid.WSFeed {
	feed, _ := buildTestWSFeedAndClient(t, baseURL)
	return feed
}

func handleMockWSConn(w http.ResponseWriter, r *http.Request, attempt int) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()
	ctx := r.Context()
	for _, msg := range mockWSMessages(attempt) {
		if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			return
		}
	}
	if attempt == 1 {
		_ = conn.Close(websocket.StatusInternalError, "force_reconnect")
		return
	}
	<-ctx.Done()
}

func mockWSMessages(attempt int) []string {
	if attempt == 1 {
		return []string{
			`{"channel":"l2Book","data":{"coin":"BTC","time":1700000000100,"levels":[[{"px":"50000","sz":"1.2"}],[{"px":"50010","sz":"0.8"}]]}}`,
		}
	}
	return []string{
		`{"channel":"activeAssetCtx","data":{"coin":"BTC","time":1700000000200,"ctx":{"markPx":"50005","oraclePx":"50000","funding":"0.0001"}}}`,
		`{"channel":"candle","data":{"t":1700000000000,"T":1700000059999,"s":"BTC","i":"1m","o":"50000","c":"50020","h":"50030","l":"49990","v":"12.5","x":true}}`,
		`{"channel":"userFills","data":{"isSnapshot":true,"fills":[{"coin":"BTC","px":"49000","sz":"0.5","side":"B","time":1700000000000,"oid":1,"tid":1,"fee":"1","feeToken":"USDC"}]}}`,
		`{"channel":"userFills","data":{"isSnapshot":false,"fills":[{"coin":"BTC","px":"50010","sz":"0.1","side":"B","time":1700000000300,"oid":9001,"tid":9002,"fee":"1.2","feeToken":"USDC","cloid":"0x01"}]}}`,
		`{"channel":"orderUpdates","data":[{"order":{"coin":"BTC","side":"B","limitPx":"50000","sz":"0.1","origSz":"0.1","oid":9002,"cloid":"0x02"},"status":"open","statusTimestamp":1700000000400},{"order":{"coin":"BTC","side":"B","limitPx":"50000","sz":"0.1","origSz":"0.1","oid":9003,"cloid":"0x03"},"status":"canceled","statusTimestamp":1700000000401},{"order":{"coin":"BTC","side":"B","limitPx":"50000","sz":"0.1","origSz":"0.1","oid":9004,"cloid":"0x04"},"status":"rejected","statusTimestamp":1700000000402}]}`,
	}
}

func collectFeedKinds(t *testing.T, ctx context.Context, feedCh <-chan execution.FeedEvent, errCh <-chan error) map[timeline.FactKind]bool {
	t.Helper()
	got := make(map[timeline.FactKind]bool)
	seenReconcile := false
	for len(got) < 10 || !seenReconcile {
		select {
		case <-ctx.Done():
			return got
		case err := <-errCh:
			if err != nil {
				t.Logf("stream notice: %v", err)
			}
		case ev, ok := <-feedCh:
			if !ok {
				return got
			}
			got[ev.Fact.Kind] = true
			if ev.Fact.Kind == timeline.FactRiskControlEvent {
				cm, has := ev.Fact.ControlMeta()
				if has && cm.ReasonCode == "reconcile_mark_snapshot" {
					seenReconcile = true
				}
			}
			if ev.Fact.Kind == timeline.FactOrderFill {
				cm, _ := ev.Fact.ControlMeta()
				if cm.VenueFillID == "1" {
					t.Fatalf("userFills snapshot should have been skipped")
				}
			}
		}
	}
	return got
}

func drainFeedErrors(errCh <-chan error) {
	for range errCh {
	}
}

func TestWSBackfillRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(body, &req)
		switch req.Type {
		case "candleSnapshot":
			_, _ = w.Write([]byte(`[{"t":1700000000000,"T":1700000059999,"s":"BTC","i":"1m","o":"50000","c":"50010","h":"50020","l":"49990","v":"5.5","x":true}]`))
		case "fundingHistory":
			_, _ = w.Write([]byte(`[{"coin":"BTC","fundingRate":"0.000125","premium":"0.0001","time":1700000060000}]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()
	feed := buildTestWSFeed(t, srv.URL)
	btc := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"}
	evs, err := feed.BackfillRange(context.Background(), map[spec.InstrumentID]map[timeline.FactKind]int64{
		btc: {timeline.FactBar: 1700000000000000, timeline.FactFundingRate: 1700000000000000},
	}, 1700000120000000)
	if err != nil {
		t.Fatalf("BackfillRange: %v", err)
	}
	if len(evs) != 2 {
		t.Fatalf("expected 2 backfill events, got %+v", evs)
	}
	kinds := map[timeline.FactKind]bool{evs[0].Fact.Kind: true, evs[1].Fact.Kind: true}
	if !kinds[timeline.FactBar] || !kinds[timeline.FactFundingRate] {
		t.Fatalf("unexpected backfill event kinds: %+v", evs)
	}
}

func TestWSCloidRoundTripAndReconnectGap(t *testing.T) {
	origID := "a1b2c3d4e5f60708090a0b0c0d0e0f10"
	wireCloid, _ := execution.NormalizeCloid128(origID)
	var connNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/info" {
			writeCloidRoundTripInfo(w, r, wireCloid)
			return
		}
		if r.URL.Path == "/ws" {
			handleCloidWSConn(w, r, int(connNum.Add(1)), wireCloid)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	feed, client := buildTestWSFeedAndClient(t, srv.URL)
	if _, err := client.FetchVenueMeta(context.Background(), nil); err != nil {
		t.Fatalf("FetchVenueMeta: %v", err)
	}
	btc := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"}
	if _, err := client.PrepareAndSignOrder(execution.SubmitOrderReq{
		ClientOrderID: origID, InstrumentID: btc, Side: spec.SideBuy, OrderType: spec.OrderLimit,
		TIF: spec.TIFGTC, Qty: mustDec("0.1"), LimitPrice: mustDec("50000"), Nonce: 1, ExpiresAfterMs: 2,
	}); err != nil {
		t.Fatalf("PrepareAndSignOrder: %v", err)
	}
	verifyWSCloidEvents(t, feed, origID)
}

func writeCloidRoundTripInfo(w http.ResponseWriter, r *http.Request, wireCloid string) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Type string `json:"type"`
		Dex  string `json:"dex"`
	}
	_ = json.Unmarshal(body, &req)
	switch req.Type {
	case "perpDexs":
		_, _ = w.Write([]byte(`[null]`))
	case "metaAndAssetCtxs":
		writeMockMetaInfo(w, body)
	case "frontendOpenOrders":
		if req.Dex == "" {
			_, _ = w.Write([]byte(`[{"coin":"BTC","side":"B","limitPx":"50000","sz":"0.1","origSz":"0.1","oid":9901,"timestamp":1700000000000,"cloid":"` + wireCloid + `"}]`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	default:
		handleAccountLedgerInfo(w, body)
	}
}

func handleCloidWSConn(w http.ResponseWriter, r *http.Request, attempt int, wireCloid string) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "done") }()
	ctx := r.Context()
	if attempt == 1 {
		_ = conn.Close(websocket.StatusInternalError, "force_gap")
		return
	}
	msgs := []string{
		`{"channel":"userFills","data":{"isSnapshot":false,"fills":[{"coin":"BTC","px":"50000","sz":"0.05","side":"B","time":1700000000300,"oid":9901,"tid":9902,"fee":"1.0","feeToken":"USDC","cloid":"` + wireCloid + `"}]}}`,
		`{"channel":"orderUpdates","data":[{"order":{"coin":"BTC","side":"B","limitPx":"50000","sz":"0.1","origSz":"0.1","oid":9901,"cloid":"` + wireCloid + `"},"status":"open","statusTimestamp":1700000000400},{"order":{"coin":"BTC","side":"B","limitPx":"50000","sz":"0.1","origSz":"0.1","oid":9903,"cloid":"` + wireCloid + `"},"status":"canceled","statusTimestamp":1700000000401},{"order":{"coin":"BTC","side":"B","limitPx":"50000","sz":"0.1","origSz":"0.1","oid":9904,"cloid":"` + wireCloid + `"},"status":"rejected","statusTimestamp":1700000000402}]}`,
	}
	for _, msg := range msgs {
		if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
			return
		}
	}
	<-ctx.Done()
}

func verifyWSCloidEvents(t *testing.T, feed *hyperliquid.WSFeed, origID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	feedCh, errCh := feed.Stream(ctx)
	seen := make(map[timeline.FactKind]int)
	for seen[timeline.FactOrderFill] == 0 || seen[timeline.FactOrderAck] < 2 || seen[timeline.FactOrderCancel] == 0 || seen[timeline.FactOrderReject] == 0 {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for cloid round-trip events: seen=%v", seen)
		case ev, ok := <-feedCh:
			if !ok {
				t.Fatalf("feed closed early: seen=%v", seen)
			}
			switch ev.Fact.Kind {
			case timeline.FactOrderFill, timeline.FactOrderAck, timeline.FactOrderCancel, timeline.FactOrderReject:
				cm, _ := ev.Fact.ControlMeta()
				if cm.ClientOrderID != origID {
					t.Fatalf("kind %v returned wire cloid %q instead of orig %q", ev.Fact.Kind, cm.ClientOrderID, origID)
				}
				seen[ev.Fact.Kind]++
			}
		}
	}
	cancel()
	drainFeedErrors(errCh)
}

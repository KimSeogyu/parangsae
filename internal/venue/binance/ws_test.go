package binance

import (
	"context"
	"encoding/json"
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
)

func TestSpotWSAPIUserStreamAndDepthGapResync(t *testing.T) {
	var snapshotCalls atomic.Int32
	var wsSubReceived atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/depth", func(w http.ResponseWriter, _ *http.Request) {
		n := snapshotCalls.Add(1)
		if n == 1 {
			_, _ = w.Write([]byte(`{"lastUpdateId":100,"bids":[["50000","1"]],"asks":[["50010","1"]]}`))
			return
		}
		_, _ = w.Write([]byte(`{"lastUpdateId":200,"bids":[["50005","2"]],"asks":[["50015","2"]]}`))
	})
	mux.HandleFunc("/api/v3/openOrders", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":555,"clientOrderId":"cid-reconn","price":"50000","origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","time":1700000000000,"updateTime":1700000000000}]`))
	})
	mux.HandleFunc("/api/v3/account", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"balances":[{"asset":"USDT","free":"5000","locked":"0"}]}`))
	})
	mux.HandleFunc("/api/v3/ticker/bookTicker", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","bidPrice":"50000","askPrice":"50010"}`))
	})
	mux.HandleFunc("/ws-api/v3", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, reqRaw, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var req struct {
			ID     string            `json:"id"`
			Method string            `json:"method"`
			Params map[string]string `json:"params"`
		}
		if err := json.Unmarshal(reqRaw, &req); err == nil && req.Method == "userDataStream.subscribe.signature" && req.Params["signature"] != "" {
			wsSubReceived.Store(true)
		}
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"id":"sub-1","status":200,"result":{"subscriptionId":1}}`))
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"subscriptionId":1,"event":{"e":"executionReport","E":1700000000100,"T":1700000000100,"s":"BTCUSDT","c":"cid-1","x":"TRADE","i":555,"t":88,"l":"0.2","L":"50000","n":"0.01","N":"BNB"}}`))
		<-r.Context().Done()
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, _, _ = conn.Read(r.Context())
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"e":"kline","E":1700000060000,"s":"BTCUSDT","k":{"t":1700000000000,"T":1700000059999,"o":"50000","h":"50100","l":"49900","c":"50050","v":"5","x":true}}`))
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"e":"depthUpdate","E":1700000060010,"s":"BTCUSDT","U":101,"u":105,"b":[["50000","1.5"]],"a":[]}`))
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"e":"depthUpdate","E":1700000060020,"s":"BTCUSDT","U":110,"u":112,"b":[["50005","2.0"]],"a":[]}`))
		<-r.Context().Done()
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	wsAPIBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws-api/v3"
	btcSpot := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	reg := testBinanceRegistry(t, srv.URL, wsBase, wsAPIBase)
	cfg := Config{
		Realm: spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, MarketType: spec.MarketSpot,
		Registry: reg, RESTBaseURL: srv.URL, WSBaseURL: wsBase, WSAPIBaseURL: wsAPIBase,
		Creds: Credentials{APIKey: "k1", APISecret: "s1"}, Universe: []spec.InstrumentID{btcSpot},
		EnableDepth: true,
	}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	wsCfg := WSConfigFromConfig(c.cfg)
	wsCfg.ReconnectBaseDelay = 20 * time.Millisecond
	feed := NewWSFeed(c, wsCfg)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	feedCh, errCh := feed.Stream(ctx)

	var gotFill, gotBar, gotHalt, gotClear bool
	deadline := time.After(1500 * time.Millisecond)
	for !gotFill || !gotBar || !gotHalt || !gotClear {
		select {
		case ev := <-feedCh:
			switch ev.Fact.Kind {
			case timeline.FactOrderFill:
				gotFill = true
			case timeline.FactBar:
				gotBar = true
			case timeline.FactRiskControlEvent:
				if m, ok := ev.Fact.ControlMeta(); ok {
					if m.ReasonCode == "halt_triggered" {
						gotHalt = true
					}
					if m.ReasonCode == "halt_cleared" {
						gotClear = true
					}
				}
			}
		case err := <-errCh:
			if err != nil {
				t.Fatalf("unexpected stream error: %v", err)
			}
		case <-deadline:
			t.Fatalf("timed out waiting for events: fill=%v bar=%v halt=%v clear=%v", gotFill, gotBar, gotHalt, gotClear)
		}
	}
	cancel()
	if !wsSubReceived.Load() {
		t.Fatalf("expected userDataStream.subscribe.signature request")
	}
	if snapshotCalls.Load() < 2 {
		t.Fatalf("expected depth snapshot resync on gap, calls=%d", snapshotCalls.Load())
	}
}

func TestPerpListenKeyKeepaliveReconnectAndEvents(t *testing.T) {
	var createCalls, keepaliveCalls, closeCalls, wsAttempt atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/fapi/v1/listenKey", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			createCalls.Add(1)
			_, _ = w.Write([]byte(`{"listenKey":"lk-123"}`))
		case http.MethodPut:
			keepaliveCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		case http.MethodDelete:
			closeCalls.Add(1)
			_, _ = w.Write([]byte(`{}`))
		}
	})
	mux.HandleFunc("/fapi/v1/openOrders", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":666,"clientOrderId":"cid-gap","price":"50000","origQty":"1","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","time":1700000000000,"updateTime":1700000000000}]`))
	})
	mux.HandleFunc("/fapi/v2/account", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"assets":[{"asset":"USDT","walletBalance":"9000"}],"positions":[]}`))
	})
	mux.HandleFunc("/fapi/v1/premiumIndex", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","markPrice":"50500","indexPrice":"50490","time":1700000000100}`))
	})
	mux.HandleFunc("/fapi/v1/ticker/bookTicker", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","bidPrice":"50499","askPrice":"50501"}`))
	})
	mux.HandleFunc("/ws/lk-123", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		n := wsAttempt.Add(1)
		if n == 1 {
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"e":"ORDER_TRADE_UPDATE","E":1700000000100,"T":1700000000100,"o":{"s":"BTCUSDT","c":"cid-liq","x":"CALCULATED","i":99,"t":77,"l":"0.1","L":"49000","n":"0.5","N":"USDT"}}`))
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"e":"ACCOUNT_UPDATE","E":1700000000200,"a":{"m":"DEPOSIT","B":[{"a":"USDT","bc":"500"}]}}`))
			time.Sleep(40 * time.Millisecond)
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"e":"listenKeyExpired","E":1700000000300}`))
			return
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, _, _ = conn.Read(r.Context())
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"e":"markPriceUpdate","E":1700000000050,"s":"BTCUSDT","p":"50500","i":"50490"}`))
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"e":"bookTicker","E":1700000000060,"s":"BTCUSDT","b":"50499","B":"1","a":"50501","A":"1"}`))
		<-r.Context().Done()
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	btcPerp := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	reg := testBinanceRegistry(t, srv.URL, wsBase, "")
	c, err := NewClient(Config{
		Realm: spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, MarketType: spec.MarketPerp,
		Registry: reg, RESTBaseURL: srv.URL, WSBaseURL: wsBase,
		Creds: Credentials{APIKey: "k1", APISecret: "s1"}, Universe: []spec.InstrumentID{btcPerp},
		EnableBookTicker: true, EnableMarkPrice: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	wsCfg := WSConfigFromConfig(c.cfg)
	wsCfg.KeepaliveInterval = 15 * time.Millisecond
	wsCfg.ReconnectBaseDelay = 20 * time.Millisecond
	feed := NewWSFeed(c, wsCfg)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	feedCh, errCh := feed.Stream(ctx)

	var gotLiq, gotMark, gotQuote, gotCashflow, gotReconcileAck, gotReconcileSnap bool
	deadline := time.After(1500 * time.Millisecond)
	for !gotLiq || !gotMark || !gotQuote || !gotCashflow || !gotReconcileAck || !gotReconcileSnap || wsAttempt.Load() < 2 {
		select {
		case ev := <-feedCh:
			switch ev.Fact.Kind {
			case timeline.FactLiquidationOrADL:
				gotLiq = true
			case timeline.FactMarkIndex:
				gotMark = true
			case timeline.FactQuoteL1:
				gotQuote = true
			case timeline.FactOrderAck:
				if m, ok := ev.Fact.ControlMeta(); ok && m.ClientOrderID == "cid-gap" {
					gotReconcileAck = true
				}
			case timeline.FactRiskControlEvent:
				if m, ok := ev.Fact.ControlMeta(); ok {
					if m.ReasonCode == "external_cashflow" {
						gotCashflow = true
					}
					if m.ReasonCode == "reconcile_mark_snapshot" {
						gotReconcileSnap = true
					}
				}
			}
		case err := <-errCh:
			_ = err
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatalf("timed out: liq=%v mark=%v quote=%v cash=%v ack=%v snap=%v ws=%d", gotLiq, gotMark, gotQuote, gotCashflow, gotReconcileAck, gotReconcileSnap, wsAttempt.Load())
		}
	}
	cancel()
	time.Sleep(30 * time.Millisecond)
	if createCalls.Load() < 2 || keepaliveCalls.Load() < 1 || closeCalls.Load() < 1 {
		t.Fatalf("listenKey lifecycle mismatch: create=%d keepalive=%d close=%d", createCalls.Load(), keepaliveCalls.Load(), closeCalls.Load())
	}
	_ = execution.FeedEvent{}
}

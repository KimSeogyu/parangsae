package broker_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/KimSeogyu/parangsae/broker"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/timeline"
)

func TestBinanceFacadeConstructorsAndStreams(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/ticker/price":
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","price":"70000.5"}`))
		case "/fapi/v1/order":
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":55,"clientOrderId":"facade-1","updateTime":1700000000000,"origQty":"0.5","executedQty":"0.5","cumQuote":"35000","avgPrice":"70000","status":"FILLED","type":"MARKET","side":"BUY"}`))
		case "/ws":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()
			_, _, _ = conn.Read(r.Context())
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"e":"trade","E":1700000000100,"s":"BTCUSDT","t":1,"p":"70000.5","q":"0.1","T":1700000000100,"m":false}`))
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store := secrets.LoadFrom(nil, func(k string) string {
		switch k {
		case "BINANCE_API_KEY":
			return "pub-key"
		case "BINANCE_API_SECRET":
			return "sec-key"
		case "BINANCE_FAPI_BASE_URL", "BINANCE_BASE_URL":
			return srv.URL
		default:
			return ""
		}
	})

	cfg, err := broker.LoadBinanceConfig(store, execution.ModePaper, broker.BinancePerp)
	if err != nil {
		t.Fatal(err)
	}
	client, err := broker.NewBinanceClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	qty, _ := fixed.ParseQty("0.5")
	px, _ := fixed.PriceFromInt(70000)
	rep, err := client.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "facade-1",
		Symbol:        "BTCUSDT",
		Market:        instrument.MarketCryptoPerp,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		Qty:           qty,
		ExpectedPrice: px,
	})
	if err != nil || rep.State != execution.StateFilled {
		t.Fatalf("facade perp submit failed: %+v err=%v", rep, err)
	}

	qCfg, err := broker.LoadBinanceQuoteConfig(store, broker.BinanceSpot)
	if err != nil {
		t.Fatal(err)
	}
	qClient, err := broker.NewBinanceQuoteClient(qCfg)
	if err != nil {
		t.Fatal(err)
	}
	gotPx, err := qClient.FetchPrice(context.Background(), "BTCUSDT")
	if err != nil || gotPx.Ticks() != 70000_50000000 {
		t.Fatalf("facade quote price=%d err=%v", gotPx.Ticks(), err)
	}

	wsURL := "ws" + srv.URL[len("http"):] + "/ws"
	feed, err := broker.NewBinanceFeed(broker.BinanceFeedConfig{
		Venue:           broker.BinanceSpot,
		WSURL:           wsURL,
		RESTBaseURL:     srv.URL,
		Symbols:         []string{"BTCUSDT"},
		SubscribeTrades: true,
		InitialBackoff:  10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch := make(chan timeline.Fact, 4)
	errCh := make(chan error, 1)
	go func() { errCh <- feed.Run(ctx, ch) }()
	select {
	case fact := <-ch:
		if fact.Kind != timeline.FactTradeTick {
			t.Fatalf("expected FactTradeTick, got %v", fact.Kind)
		}
	case runErr := <-errCh:
		t.Fatalf("feed.Run exited early: %v", runErr)
	case <-ctx.Done():
		t.Fatal("timed out waiting for facade ws fact")
	}
	cancel()
	if _, err := broker.NewBinanceClient(broker.BinanceConfig{Mode: broker.ModeSim, Venue: broker.BinanceSpot}); err == nil {
		t.Fatal("NewBinanceClient must reject ModeSim")
	}
}

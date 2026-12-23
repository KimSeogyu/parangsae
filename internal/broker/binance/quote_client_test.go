package binance

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
)

type quoteMockServer struct {
	mu       sync.Mutex
	requests []string
}

func (m *quoteMockServer) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.requests = append(m.requests, r.Method+" "+r.URL.Path)
	m.mu.Unlock()
	switch r.URL.Path {
	case "/api/v3/ticker/price", "/fapi/v1/ticker/price":
		_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","price":"65432.125"}`))
	case "/api/v3/ticker/bookTicker", "/fapi/v1/ticker/bookTicker":
		_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","bidPrice":"65432.10","bidQty":"1.25","askPrice":"65432.20","askQty":"2.50","time":1700000000123}`))
	case "/api/v3/depth", "/fapi/v1/depth":
		_, _ = w.Write([]byte(`{"lastUpdateId":42,"bids":[["65432.10","1.5"]],"asks":[["65432.20","2.0"]]}`))
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func TestQuoteClientExposesOnlyMarketDataMethods(t *testing.T) {
	q, err := NewQuoteClient(QuoteConfig{Venue: VenueSpot, BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := any(q).(execution.ExecutionPort); ok {
		t.Fatal("QuoteClient must not implement ExecutionPort")
	}
	if _, ok := any(q).(execution.UnattributedOrderPort); ok {
		t.Fatal("QuoteClient must not implement UnattributedOrderPort")
	}
	if _, ok := any(q).(execution.OrderValidator); ok {
		t.Fatal("QuoteClient must not implement OrderValidator")
	}
	typ := reflect.TypeOf(q)
	var methods []string
	for i := range typ.NumMethod() {
		methods = append(methods, typ.Method(i).Name)
	}
	want := []string{"FetchDepthSnapshot", "FetchPrice", "FetchQuoteL1", "Venue"}
	if !slices.Equal(methods, want) {
		t.Fatalf("QuoteClient methods = %v, want %v", methods, want)
	}
	for i := range typ.Elem().NumField() {
		if field := typ.Elem().Field(i); field.IsExported() || field.Anonymous {
			t.Fatalf("QuoteClient must not expose field %s", field.Name)
		}
	}
}

func TestQuoteClientTransportRefusesOrdersAndAccountEndpoints(t *testing.T) {
	m := &quoteMockServer{}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	defer srv.Close()

	q, err := NewQuoteClient(QuoteConfig{Venue: VenueSpot, BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	refused := []struct{ method, target string }{
		{http.MethodPost, srv.URL + "/api/v3/order"},
		{http.MethodDelete, srv.URL + "/api/v3/order"},
		{http.MethodGet, srv.URL + "/api/v3/order"},
		{http.MethodGet, srv.URL + "/api/v3/openOrders"},
		{http.MethodGet, srv.URL + "/api/v3/account"},
		{http.MethodPost, srv.URL + "/fapi/v1/order"},
		{http.MethodGet, srv.URL + "/fapi/v2/account"},
		{http.MethodPost, srv.URL + "/api/v3/depth"},
		{http.MethodPut, srv.URL + "/api/v3/ticker/price"},
		{http.MethodGet, srv.URL + "/api/v3/ticker"},
		{http.MethodGet, srv.URL + "/api/v3/ticker/"},
		{http.MethodGet, srv.URL + "/api/v3/depth/../order"},
		{http.MethodGet, srv.URL + "/api/v3/ticker/%2e%2e/order"},
		{http.MethodGet, "http://evil.invalid/api/v3/depth"},
	}
	for _, tc := range refused {
		req, err := http.NewRequestWithContext(context.Background(), tc.method, tc.target, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := q.inner.http.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, ErrQuoteOnly) {
			t.Fatalf("%s %s must fail with ErrQuoteOnly, got %v", tc.method, tc.target, err)
		}
	}
	spoofed, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/api/v3/depth", nil)
	if err != nil {
		t.Fatal(err)
	}
	spoofed.Host = "orders.binance.com"
	if resp, err := q.inner.http.Do(spoofed); !errors.Is(err, ErrQuoteOnly) {
		if err == nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("spoofed Host header must be refused, got %v", err)
	}
	one, _ := fixed.QtyFromInt(1)
	if _, err := q.inner.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "blocked-1", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: 1, Type: execution.OrderMarket, Qty: one,
	}); !errors.Is(err, ErrQuoteOnly) {
		t.Fatalf("inner SubmitOrder must be blocked by transport, got %v", err)
	}
	if _, err := q.inner.FetchAccountState(context.Background()); !errors.Is(err, ErrQuoteOnly) {
		t.Fatalf("inner FetchAccountState must be blocked by transport, got %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.requests) != 0 {
		t.Fatalf("refused requests must never reach server, got %v", m.requests)
	}
}

func TestQuoteClientSpotAndPerpMarketDataQueries(t *testing.T) {
	m := &quoteMockServer{}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	defer srv.Close()

	for _, venue := range []Venue{VenueSpot, VenuePerp} {
		q, err := NewQuoteClient(QuoteConfig{Venue: venue, BaseURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		px, err := q.FetchPrice(context.Background(), "BTCUSDT")
		if err != nil || px.Ticks() != 65432_12500000 {
			t.Fatalf("venue=%s price=%d err=%v", venue, px.Ticks(), err)
		}
		l1, err := q.FetchQuoteL1(context.Background(), "BTCUSDT")
		if err != nil || l1.BidPrice.Ticks() != 65432_10000000 || l1.AskQty.Ticks() != 2_50000000 {
			t.Fatalf("venue=%s l1=%+v err=%v", venue, l1, err)
		}
		ob, err := q.FetchDepthSnapshot(context.Background(), "BTCUSDT", 20)
		if err != nil || !ob.IsSnapshot || ob.Sequence != 42 || len(ob.Bids) != 1 || len(ob.Asks) != 1 {
			t.Fatalf("venue=%s depth=%+v err=%v", venue, ob, err)
		}
	}
	if _, err := NewQuoteClient(QuoteConfig{Venue: VenueSpot, BaseURL: srv.URL + "/badpath"}); !errors.Is(err, ErrQuoteServer) {
		t.Fatalf("base URL with path must fail with ErrQuoteServer, got %v", err)
	}
	for _, r := range m.requests {
		if !strings.HasPrefix(r, "GET /api/v3/ticker/") && r != "GET /api/v3/depth" && !strings.HasPrefix(r, "GET /fapi/v1/ticker/") && r != "GET /fapi/v1/depth" {
			t.Fatalf("unexpected quote request: %s", r)
		}
	}
}

package binance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type mockBinanceExchange struct {
	mu           sync.Mutex
	requests     []string
	lastForm     url.Values
	postStatus   int
	postBody     string
	queryStatus  int
	queryBody    string
	cancelStatus int
	cancelBody   string
	allOrders    string
	spotAccount  string
	perpAccount  string
	openOrders   string
	rateLimitN   int
}

func newMockBinanceExchange(t *testing.T) (*mockBinanceExchange, *httptest.Server) {
	t.Helper()
	m := &mockBinanceExchange{
		postStatus:   http.StatusOK,
		queryStatus:  http.StatusOK,
		cancelStatus: http.StatusOK,
		allOrders:    `[]`,
		openOrders:   `[]`,
		spotAccount:  `{"balances":[{"asset":"USDT","free":"10000.00000000","locked":"0.00000000"},{"asset":"BTC","free":"0.50000000","locked":"0.00000000"}]}`,
		perpAccount:  `{"assets":[{"asset":"USDT","walletBalance":"25000.00000000"}],"positions":[{"symbol":"BTCUSDT","positionAmt":"-0.25000000"}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)
	return m, srv
}

func (m *mockBinanceExchange) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, r.Method+" "+r.URL.Path)
	m.lastForm = r.URL.Query()
	switch r.URL.Path {
	case "/api/v3/order", "/fapi/v1/order":
		m.serveOrderPath(w, r.Method)
	case "/api/v3/openOrders", "/fapi/v1/openOrders":
		_, _ = w.Write([]byte(m.openOrders))
	case "/api/v3/allOrders", "/fapi/v1/allOrders":
		_, _ = w.Write([]byte(m.allOrders))
	case "/api/v3/account":
		if m.rateLimitN > 0 {
			m.rateLimitN--
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":-1003,"msg":"Too many requests"}`))
			return
		}
		_, _ = w.Write([]byte(m.spotAccount))
	case "/fapi/v2/account":
		_, _ = w.Write([]byte(m.perpAccount))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (m *mockBinanceExchange) serveOrderPath(w http.ResponseWriter, method string) {
	switch method {
	case http.MethodPost:
		if m.postStatus == http.StatusTeapot {
			w.Header().Set("Retry-After", "120")
		}
		w.WriteHeader(m.postStatus)
		_, _ = w.Write([]byte(m.postBody))
	case http.MethodGet:
		w.WriteHeader(m.queryStatus)
		_, _ = w.Write([]byte(m.queryBody))
	case http.MethodDelete:
		w.WriteHeader(m.cancelStatus)
		_, _ = w.Write([]byte(m.cancelBody))
	}
}

func newTestClient(t *testing.T, srv *httptest.Server, venue Venue, mode execution.Mode) *Client {
	t.Helper()
	c, err := NewClient(Config{
		Mode:      mode,
		Venue:     venue,
		BaseURL:   srv.URL,
		APIKey:    "test-api-key",
		APISecret: "test-api-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newTestGuard(t *testing.T, c *Client, l *ledger.Ledger, mode execution.Mode) (*execution.GuardedExecutor, *execution.WAL) {
	t.Helper()
	walPath := filepath.Join(t.TempDir(), "binance.wal")
	wal, err := execution.OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wal.Close() })
	capAmt, _ := fixed.NotionalFromInt(1_000_000)
	lossAmt, _ := fixed.NotionalFromInt(100_000)
	flags := execution.LiveSafetyFlags{
		Mode:                       mode,
		ConfirmLive:                mode == execution.ModeLive,
		AllowUnverified:            mode == execution.ModeLive,
		StrategyName:               "binance_test",
		BaseCurrency:               ledger.CurrencyUSDT,
		MaxOrderNotionalByCurrency: map[ledger.Currency]fixed.Notional{ledger.CurrencyUSDT: capAmt},
		MaxDailyLossKRW:            lossAmt,
	}
	g, err := execution.NewGuardedExecutor(c, flags, wal)
	if err != nil {
		t.Fatal(err)
	}
	if mode == execution.ModeLive && l != nil {
		if err := g.Reconcile(context.Background(), l, 0); err != nil {
			t.Fatal(err)
		}
	}
	return g, wal
}

func TestSpotAndPerpOrderLifecycleWithGuardedExecutor(t *testing.T) {
	m, srv := newMockBinanceExchange(t)
	spotClient := newTestClient(t, srv, VenueSpot, execution.ModeLive)
	usdtCash, _ := fixed.CashFromInt(10_000)
	spotLedger, err := ledger.NewWithCurrency(usdtCash, ledger.CurrencyUSDT, ledger.AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	btcQty, _ := fixed.NewQty(50_000_000)
	btcPx, _ := fixed.PriceFromInt(60_000)
	spotLedger.Positions["BTCUSDT"] = &ledger.Position{Symbol: "BTCUSDT", Qty: btcQty, CostBasisTicks: 30_000 * fixed.Scale}
	gSpot, _ := newTestGuard(t, spotClient, spotLedger, execution.ModeLive)

	m.mu.Lock()
	m.postBody = `{"symbol":"BTCUSDT","orderId":101,"clientOrderId":"spot-lim-1","transactTime":1700000000000,"price":"65000.50000000","origQty":"0.12500000","executedQty":"0.00000000","cummulativeQuoteQty":"0.00000000","status":"NEW","timeInForce":"IOC","type":"LIMIT","side":"BUY"}`
	m.mu.Unlock()
	limPx, _ := fixed.ParseDecimal("65000.5")
	lp, _ := fixed.NewPrice(limPx)
	ordQty, _ := fixed.NewQty(12_500_000)
	rep, err := gSpot.Dispatch(context.Background(), spotLedger, execution.OrderRequest{
		ClientOrderID: "spot-lim-1",
		Symbol:        "BTCUSDT",
		Market:        instrument.MarketCryptoSpot,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFIOC,
		Qty:           ordQty,
		LimitPrice:    lp,
		ExpectedPrice: lp,
		QuoteCurrency: ledger.CurrencyUSDT,
	})
	if err != nil || rep.State != execution.StateAcked || rep.BrokerOrderID != "101" {
		t.Fatalf("spot dispatch failed: rep=%+v err=%v", rep, err)
	}
	m.mu.Lock()
	gotForm := m.lastForm
	m.mu.Unlock()
	if gotForm.Get("newClientOrderId") != "spot-lim-1" || gotForm.Get("quantity") != "0.125" || gotForm.Get("price") != "65000.5" || gotForm.Get("timeInForce") != "IOC" {
		t.Fatalf("unexpected spot order params: %v", gotForm)
	}

	m.mu.Lock()
	m.cancelBody = `{"symbol":"BTCUSDT","orderId":101,"origClientOrderId":"spot-lim-1","status":"CANCELED","executedQty":"0"}`
	m.mu.Unlock()
	cRep, err := gSpot.CancelOrder(context.Background(), "spot-lim-1")
	if err != nil || cRep.State != execution.StateCanceled {
		t.Fatalf("spot cancel failed: rep=%+v err=%v", cRep, err)
	}

	perpClient := newTestClient(t, srv, VenuePerp, execution.ModeLive)
	perpCash, _ := fixed.CashFromInt(25_000)
	perpLedger, err := ledger.NewWithCurrency(perpCash, ledger.CurrencyUSDT, ledger.AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	if err := perpLedger.RegisterContract(ledger.ContractSpec{
		Symbol: "BTCUSDT", QuoteCurrency: ledger.CurrencyUSDT, Multiplier: fixed.NewRatio(fixed.Scale),
		InitialMarginBps: fixed.NewBps(1000), MaintenanceMarginBps: fixed.NewBps(500), IsPerpetual: true,
	}); err != nil {
		t.Fatal(err)
	}
	perpLedger.DerivPositions = map[string]*ledger.DerivPosition{
		"BTCUSDT": {
			Symbol: "BTCUSDT", SignedQty: fixed.NewSignedQty(-25_000_000), EntryPrice: btcPx,
		},
	}
	gPerp, _ := newTestGuard(t, perpClient, perpLedger, execution.ModeLive)

	m.mu.Lock()
	m.postBody = `{"symbol":"BTCUSDT","orderId":202,"clientOrderId":"perp-red-1","updateTime":1700000001000,"price":"64000","origQty":"0.25000000","executedQty":"0.25000000","cumQuote":"16000.00000000","avgPrice":"64000.00000000","status":"FILLED","timeInForce":"FOK","type":"LIMIT","side":"BUY","reduceOnly":true}`
	m.mu.Unlock()
	perpPx, _ := fixed.PriceFromInt(64_000)
	perpQty, _ := fixed.NewQty(25_000_000)
	pRep, err := gPerp.Dispatch(context.Background(), perpLedger, execution.OrderRequest{
		ClientOrderID: "perp-red-1",
		Symbol:        "BTCUSDT",
		Market:        instrument.MarketCryptoPerp,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFFOK,
		Qty:           perpQty,
		LimitPrice:    perpPx,
		ExpectedPrice: perpPx,
		ReduceOnly:    true,
		QuoteCurrency: ledger.CurrencyUSDT,
	})
	if err != nil || pRep.State != execution.StateFilled || pRep.FilledQty.Ticks() != perpQty.Ticks() || pRep.AvgFillPrice.Ticks() != perpPx.Ticks() {
		t.Fatalf("perp reduce-only dispatch failed: rep=%+v err=%v", pRep, err)
	}
	m.mu.Lock()
	perpForm := m.lastForm
	m.mu.Unlock()
	if perpForm.Get("reduceOnly") != "true" || perpForm.Get("timeInForce") != "FOK" {
		t.Fatalf("unexpected perp params: %v", perpForm)
	}
}

func TestOrderValidationAndOrderTypes(t *testing.T) {
	_, srv := newMockBinanceExchange(t)
	spot := newTestClient(t, srv, VenueSpot, execution.ModePaper)
	perp := newTestClient(t, srv, VenuePerp, execution.ModePaper)
	qty, _ := fixed.QtyFromInt(1)
	px, _ := fixed.PriceFromInt(100)
	stopPx, _ := fixed.PriceFromInt(95)

	if err := spot.ValidateOrder(execution.OrderRequest{
		ClientOrderID: "too-long-client-order-id-exceeds-36-chars", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty,
	}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("expected ErrInvalidOrder for >36 char ClientOrderID, got %v", err)
	}
	if err := spot.ValidateOrder(execution.OrderRequest{
		ClientOrderID: "bad char!", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty,
	}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("expected ErrInvalidOrder for bad charset, got %v", err)
	}
	if err := spot.ValidateOrder(execution.OrderRequest{
		ClientOrderID: "spot-reduce-bad", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty, ReduceOnly: true,
	}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("spot must reject ReduceOnly buys, got %v", err)
	}
	if err := spot.ValidateOrder(execution.OrderRequest{
		ClientOrderID: "spot-moc-bad", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFMOC, Qty: qty,
	}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("spot must reject TIFMOC, got %v", err)
	}

	stopParams, err := buildOrderParams(VenueSpot, execution.OrderRequest{
		ClientOrderID: "spot-sl-1", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: ledger.SideSell, Type: execution.OrderStopLimit, TIF: execution.TIFDay, Qty: qty, LimitPrice: px, StopPrice: stopPx,
	})
	if err != nil || stopParams.Get("type") != "STOP_LOSS_LIMIT" || stopParams.Get("timeInForce") != "GTC" {
		t.Fatalf("unexpected spot stop-limit params: %v err=%v", stopParams, err)
	}
	if err := perp.ValidateOrder(execution.OrderRequest{
		ClientOrderID: "perp-stop-1", Symbol: "BTCUSDT", Market: instrument.MarketCryptoPerp, Side: ledger.SideSell, Type: execution.OrderStop, TIF: execution.TIFGTC, Qty: qty, StopPrice: stopPx,
	}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("perp must reject stop orders, got %v", err)
	}
}

func TestTimeout1007AndNotFoundAuthorityBound2013Recovery(t *testing.T) {
	m, srv := newMockBinanceExchange(t)
	c := newTestClient(t, srv, VenueSpot, execution.ModePaper)
	g, _ := newTestGuard(t, c, nil, execution.ModePaper)
	nowUs := timeline.UtcMicros(1_700_000_000_000_000)
	g.SetClock(func() timeline.UtcMicros { return nowUs })
	g.SetNotFoundAuthorityBound(30 * time.Second)

	m.mu.Lock()
	m.postStatus = http.StatusGatewayTimeout
	m.postBody = `{"code":-1007,"msg":"Timeout waiting for response from backend server. Send status unknown; execution status unknown."}`
	m.queryStatus = http.StatusBadRequest
	m.queryBody = `{"code":-2013,"msg":"Order does not exist."}`
	m.mu.Unlock()

	qty, _ := fixed.QtyFromInt(1)
	px, _ := fixed.PriceFromInt(60_000)
	rep, err := g.Dispatch(context.Background(), nil, execution.OrderRequest{
		ClientOrderID: "timeout-1007-1",
		Symbol:        "BTCUSDT",
		Market:        instrument.MarketCryptoSpot,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFGTC,
		Qty:           qty,
		LimitPrice:    px,
		ExpectedPrice: px,
	})
	if !errors.Is(err, ErrOrderTimeout) || rep.State != execution.StateUnknown || !g.IsHalted() {
		t.Fatalf("-1007 must leave order Unknown and halt executor: state=%s halted=%v err=%v", rep.State, g.IsHalted(), err)
	}

	nowUs += 10_000_000
	r1, err := g.ResolveUnknown(context.Background(), "timeout-1007-1", timeline.Date{}, true)
	if err != nil || r1.State != execution.StateUnknown {
		t.Fatalf("within NotFoundAuthorityBound, -2013 must remain Unknown: state=%s err=%v", r1.State, err)
	}

	nowUs += 25_000_000
	r2, err := g.ResolveUnknown(context.Background(), "timeout-1007-1", timeline.Date{}, true)
	if err != nil || r2.State != execution.StatePendingNew {
		t.Fatalf("past NotFoundAuthorityBound, -2013 must transition to PendingNew for retry: state=%s err=%v", r2.State, err)
	}

	m.mu.Lock()
	m.postStatus = http.StatusGatewayTimeout
	m.queryStatus = http.StatusOK
	m.queryBody = `{"symbol":"BTCUSDT","orderId":888,"clientOrderId":"timeout-1007-2","origClientOrderId":"timeout-1007-2","updateTime":1700000005000,"origQty":"1","executedQty":"1","cummulativeQuoteQty":"60000","status":"FILLED","type":"LIMIT","side":"BUY"}`
	m.mu.Unlock()
	g2, _ := newTestGuard(t, c, nil, execution.ModePaper)
	rep2, err := g2.Dispatch(context.Background(), nil, execution.OrderRequest{
		ClientOrderID: "timeout-1007-2",
		Symbol:        "BTCUSDT",
		Market:        instrument.MarketCryptoSpot,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFGTC,
		Qty:           qty,
		LimitPrice:    px,
		ExpectedPrice: px,
	})
	if err == nil || rep2.State != execution.StateUnknown {
		t.Fatalf("expected Unknown on second -1007: %+v err=%v", rep2, err)
	}
	r3, err := g2.ResolveUnknown(context.Background(), "timeout-1007-2", timeline.Date{}, true)
	if err != nil || r3.State != execution.StateFilled || r3.BrokerOrderID != "888" {
		t.Fatalf("expected filled recovery via QueryUnattributedOrder, got %+v err=%v", r3, err)
	}
}

func TestHTTP418BanHaltLatchingAnd429Retry(t *testing.T) {
	m, srv := newMockBinanceExchange(t)
	c := newTestClient(t, srv, VenueSpot, execution.ModePaper)
	now := time.Unix(1700000000, 0)
	c.SetNowFn(func() time.Time { return now })

	m.mu.Lock()
	m.rateLimitN = 1
	m.mu.Unlock()
	state, err := c.FetchAccountState(context.Background())
	if err != nil || state.Cash.Ticks() != 10_000*fixed.Scale {
		t.Fatalf("429 on read-only account fetch must retry and succeed: state=%+v err=%v", state, err)
	}

	g, _ := newTestGuard(t, c, nil, execution.ModePaper)
	m.mu.Lock()
	m.postStatus = http.StatusTeapot
	m.postBody = `{"code":-1003,"msg":"Way too many requests; IP banned until 1700000120000"}`
	m.mu.Unlock()

	qty, _ := fixed.QtyFromInt(1)
	px, _ := fixed.PriceFromInt(60_000)
	_, err = g.Dispatch(context.Background(), nil, execution.OrderRequest{
		ClientOrderID: "ban-418-1", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty, ExpectedPrice: px,
	})
	if !errors.Is(err, ErrIPBanned) || !c.IsBanned() || !g.IsHalted() {
		t.Fatalf("HTTP 418 must latch ban & halt: banned=%v halted=%v err=%v", c.IsBanned(), g.IsHalted(), err)
	}
	m.mu.Lock()
	callsBefore := len(m.requests)
	m.mu.Unlock()

	if _, err := c.FetchAccountState(context.Background()); !errors.Is(err, ErrIPBanned) {
		t.Fatalf("banned client must refuse account fetch before HTTP: %v", err)
	}
	if _, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "ban-418-2", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty, ExpectedPrice: px,
	}); !errors.Is(err, ErrIPBanned) || !errors.Is(err, execution.ErrOrderNotSent) {
		t.Fatalf("banned client must refuse submit before HTTP as ErrOrderNotSent+ErrIPBanned: %v", err)
	}
	m.mu.Lock()
	callsAfter := len(m.requests)
	m.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatalf("banned client must not send HTTP requests: before=%d after=%d", callsBefore, callsAfter)
	}
	now = now.Add(121 * time.Second)
	if c.IsBanned() {
		t.Fatalf("ban should clear after Retry-After elapses")
	}
	_ = json.Valid([]byte(m.spotAccount))
}

func TestHTTP418BanScrubsRawAndEscapedSignature(t *testing.T) {
	_, pemKey, _ := generateTestEd25519Keys(t)
	var seenSig string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawQ := r.URL.RawQuery
		_, escapedSig, _ := strings.Cut(rawQ, "signature=")
		if amp := strings.IndexByte(escapedSig, '&'); amp >= 0 {
			escapedSig = escapedSig[:amp]
		}
		rawSig := r.URL.Query().Get("signature")
		seenSig = rawSig
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTeapot)
		msg := fmt.Sprintf(`{"code":-1003,"msg":"ban raw %s escaped %s"}`, rawSig, escapedSig)
		_, _ = w.Write([]byte(msg))
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:              execution.ModePaper,
		Venue:             VenueSpot,
		BaseURL:           srv.URL,
		APIKey:            "ed-key-418",
		Ed25519PrivateKey: pemKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	qty, _ := fixed.QtyFromInt(1)
	_, err = c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "ban-scrub-1",
		Symbol:        "BTCUSDT",
		Market:        instrument.MarketCryptoSpot,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		Qty:           qty,
	})
	if !errors.Is(err, ErrIPBanned) {
		t.Fatalf("want ErrIPBanned, got %v", err)
	}
	if seenSig == "" {
		t.Fatal("server did not observe signature query param")
	}
	errMsg := err.Error()
	if !strings.Contains(errMsg, "ban raw [REDACTED] escaped [REDACTED]") {
		t.Fatalf("expected raw and escaped signatures to be [REDACTED], got %s", errMsg)
	}
	if strings.Contains(errMsg, seenSig) || strings.Contains(errMsg, url.QueryEscape(seenSig)) {
		t.Fatalf("signature leaked in ErrIPBanned: %s", errMsg)
	}
}

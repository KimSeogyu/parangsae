package alpaca

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type mockAlpacaServer struct {
	srv           *httptest.Server
	mu            sync.Mutex
	ordersByCID   map[string]map[string]any
	ordersByID    map[string]map[string]any
	submittedReqs []alpacaOrderPayload
	accountCash   string
	positions     []map[string]any
	submitMode    string
	queryMode     string
	cancelMode    string
	oversize      bool
	nextID        int
}

func newMockAlpacaServer(t *testing.T, tlsServer bool) *mockAlpacaServer {
	t.Helper()
	m := &mockAlpacaServer{
		ordersByCID: make(map[string]map[string]any),
		ordersByID:  make(map[string]map[string]any),
		accountCash: "25000.50",
		positions:   []map[string]any{},
	}
	handler := http.HandlerFunc(m.handle)
	if tlsServer {
		m.srv = httptest.NewTLSServer(handler)
	} else {
		m.srv = httptest.NewServer(handler)
	}
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockAlpacaServer) rootCAs() *x509.CertPool {
	if m.srv.Certificate() == nil {
		return nil
	}
	pool := x509.NewCertPool()
	pool.AddCert(m.srv.Certificate())
	return pool
}

func (m *mockAlpacaServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("APCA-API-KEY-ID") == "" || r.Header.Get("APCA-API-SECRET-KEY") == "" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":40110000,"message":"missing credentials"}`))
		return
	}
	m.mu.Lock()
	oversize := m.oversize
	m.mu.Unlock()
	if oversize {
		w.WriteHeader(http.StatusOK)
		chunk := strings.Repeat("a", 1024*1024)
		for i := 0; i < 17; i++ {
			_, _ = w.Write([]byte(chunk))
		}
		return
	}
	switch {
	case r.URL.Path == "/v2/account" && r.Method == http.MethodGet:
		m.handleAccount(w)
	case r.URL.Path == "/v2/positions" && r.Method == http.MethodGet:
		m.handlePositions(w)
	case r.URL.Path == "/v2/orders" && r.Method == http.MethodPost:
		m.handleSubmit(w, r)
	case r.URL.Path == "/v2/orders" && r.Method == http.MethodGet:
		m.handleListOrders(w, r)
	case r.URL.Path == "/v2/orders:by_client_order_id" && r.Method == http.MethodGet:
		m.handleByCID(w, r)
	case strings.HasPrefix(r.URL.Path, "/v2/orders/") && r.Method == http.MethodGet:
		m.handleByID(w, strings.TrimPrefix(r.URL.Path, "/v2/orders/"))
	case strings.HasPrefix(r.URL.Path, "/v2/orders/") && r.Method == http.MethodDelete:
		m.handleCancel(w, strings.TrimPrefix(r.URL.Path, "/v2/orders/"))
	case strings.HasPrefix(r.URL.Path, "/v2/stocks/"):
		m.handleMarketData(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (m *mockAlpacaServer) handleAccount(w http.ResponseWriter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"currency": "USD",
		"cash":     m.accountCash,
	})
}

func (m *mockAlpacaServer) handlePositions(w http.ResponseWriter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = json.NewEncoder(w).Encode(m.positions)
}

func (m *mockAlpacaServer) handleSubmit(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req alpacaOrderPayload
	if err := json.Unmarshal(raw, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	mode := m.submitMode
	m.submittedReqs = append(m.submittedReqs, req)
	m.mu.Unlock()

	switch mode {
	case "timeout":
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		return
	case "timeout_with_fill":
		m.mu.Lock()
		m.nextID++
		id := "alp-fill-" + req.ClientOrderID
		rec := map[string]any{
			"id":               id,
			"client_order_id":  req.ClientOrderID,
			"symbol":           req.Symbol,
			"side":             req.Side,
			"type":             req.Type,
			"time_in_force":    req.TimeInForce,
			"status":           "filled",
			"qty":              req.Qty,
			"filled_qty":       req.Qty,
			"filled_avg_price": "150.25",
			"submitted_at":     time.Now().UTC().Format(time.RFC3339Nano),
		}
		m.ordersByCID[req.ClientOrderID] = rec
		m.ordersByID[id] = rec
		m.mu.Unlock()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		return
	case "reject":
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"code":40310000,"message":"insufficient buying power"}`))
		return
	case "duplicate":
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"code":40010001,"message":"client_order_id must be unique"}`))
		return
	case "echo_secret":
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":40310000,"message":"denied for test-alpaca-key and test-alpaca-secret"}`))
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, dup := m.ordersByCID[req.ClientOrderID]; dup {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"code":40010001,"message":"client_order_id must be unique"}`))
		return
	}
	m.nextID++
	id := "alp-ord-" + req.ClientOrderID
	rec := map[string]any{
		"id":               id,
		"client_order_id":  req.ClientOrderID,
		"symbol":           req.Symbol,
		"side":             req.Side,
		"type":             req.Type,
		"time_in_force":    req.TimeInForce,
		"status":           "new",
		"qty":              req.Qty,
		"filled_qty":       "0",
		"filled_avg_price": nil,
		"submitted_at":     time.Now().UTC().Format(time.RFC3339Nano),
	}
	m.ordersByCID[req.ClientOrderID] = rec
	m.ordersByID[id] = rec
	_ = json.NewEncoder(w).Encode(rec)
}

func (m *mockAlpacaServer) handleListOrders(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := r.URL.Query().Get("status")
	sym := r.URL.Query().Get("symbols")
	out := make([]map[string]any, 0, len(m.ordersByID))
	for _, rec := range m.ordersByID {
		if sym != "" && rec["symbol"] != sym {
			continue
		}
		if status == "open" && (rec["status"] == "canceled" || rec["status"] == "filled" || rec["status"] == "rejected") {
			continue
		}
		out = append(out, rec)
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (m *mockAlpacaServer) handleByCID(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	qMode := m.queryMode
	cid := r.URL.Query().Get("client_order_id")
	rec, ok := m.ordersByCID[cid]
	m.mu.Unlock()
	if qMode == "503" {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"upstream unavailable"}`))
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":40410000,"message":"order not found"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(rec)
}

func (m *mockAlpacaServer) handleByID(w http.ResponseWriter, id string) {
	m.mu.Lock()
	qMode := m.queryMode
	rec, ok := m.ordersByID[id]
	m.mu.Unlock()
	if qMode == "503" {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"upstream unavailable"}`))
		return
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":40410000,"message":"order not found"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(rec)
}

func (m *mockAlpacaServer) handleCancel(w http.ResponseWriter, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancelMode == "deny" {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"code":42210000,"message":"order is not cancelable"}`))
		return
	}
	rec, ok := m.ordersByID[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":40410000,"message":"order not found"}`))
		return
	}
	rec["status"] = "canceled"
	w.WriteHeader(http.StatusNoContent)
}

func (m *mockAlpacaServer) handleMarketData(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/quotes/latest"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"quote": map[string]any{
				"bp": 189.45, "bs": 200, "ap": 189.55, "as": 300,
				"t": "2026-12-23T14:30:00Z",
			},
		})
	case strings.HasSuffix(r.URL.Path, "/trades/latest"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"trade": map[string]any{
				"p": 189.50, "s": 100, "t": "2026-12-23T14:30:00Z",
			},
		})
	case strings.HasSuffix(r.URL.Path, "/bars"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"bars": []map[string]any{
				{"t": "2026-12-22T05:00:00Z", "o": 188.0, "h": 190.5, "l": 187.5, "c": 189.5, "v": 1234567},
			},
		})
	default:
		http.NotFound(w, r)
	}
}

func TestLoadConfigAndBaseURLPolicy(t *testing.T) {
	env := map[string]string{
		"ALPACA_API_KEY":    "test-alpaca-key",
		"ALPACA_API_SECRET": "test-alpaca-secret",
	}
	store := secrets.LoadFrom(nil, func(k string) string { return env[k] })

	paperCfg, err := LoadConfigFromStore(store, execution.ModePaper)
	if err != nil {
		t.Fatal(err)
	}
	if paperCfg.BaseURL != BaseURLPaper || paperCfg.DataURL != BaseURLData {
		t.Fatalf("unexpected paper defaults: %+v", paperCfg)
	}
	if strings.Contains(paperCfg.String(), "test-alpaca-key") || strings.Contains(paperCfg.String(), "test-alpaca-secret") {
		t.Fatalf("Config.String leaked secrets: %s", paperCfg.String())
	}

	liveCfg, err := LoadConfigFromStore(store, execution.ModeLive)
	if err != nil {
		t.Fatal(err)
	}
	if liveCfg.BaseURL != BaseURLLive {
		t.Fatalf("unexpected live URL: %s", liveCfg.BaseURL)
	}

	liveCfg.BaseURL = "http://remote.example.com"
	if _, err := NewClient(liveCfg); !errors.Is(err, ErrInsecureBaseURL) {
		t.Fatalf("ModeLive remote http must fail ErrInsecureBaseURL, got %v", err)
	}

	if _, err := NewClient(Config{Mode: execution.ModeBacktest, BaseURL: BaseURLPaper, APIKey: "k", APISecret: "s"}); err == nil {
		t.Fatal("ModeBacktest must be rejected by NewClient")
	}

	env["ALPACA_BASE_URL"] = "https://custom.alpaca.test"
	env["ALPACA_DATA_URL"] = "https://data.alpaca.test"
	customCfg, err := LoadConfigFromStore(store, execution.ModePaper)
	if err != nil {
		t.Fatal(err)
	}
	if customCfg.BaseURL != "https://custom.alpaca.test" || customCfg.DataURL != "https://data.alpaca.test" {
		t.Fatalf("custom URLs ignored: %+v", customCfg)
	}

	missingStore := secrets.LoadFrom(nil, func(string) string { return "" })
	if _, err := LoadConfigFromStore(missingStore, execution.ModePaper); !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("expected ErrMissingCreds, got %v", err)
	}

	statuses := CredentialStatus(store)
	if len(statuses) != 2 || !statuses[0].Present || !statuses[1].Present {
		t.Fatalf("unexpected CredentialStatus: %+v", statuses)
	}
	qCfg, err := LoadQuoteConfigFromStore(store)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(qCfg.GoString(), "test-alpaca-key") || strings.Contains(qCfg.String(), "test-alpaca-secret") {
		t.Fatalf("QuoteConfig.String leaked secrets: %s", qCfg.String())
	}
}

func TestOrderTypesTIFsAndFractionalDecimalSerialization(t *testing.T) {
	srv := newMockAlpacaServer(t, true)
	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   srv.srv.URL,
		DataURL:   srv.srv.URL,
		APIKey:    "test-alpaca-key",
		APISecret: "test-alpaca-secret",
		RootCAs:   srv.rootCAs(),
	})
	if err != nil {
		t.Fatal(err)
	}

	fracQty, err := fixed.ParseDecimal("0.375")
	if err != nil {
		t.Fatal(err)
	}
	qty, _ := fixed.NewQty(fracQty)
	limTicks, _ := fixed.ParseDecimal("185.25")
	limPx, _ := fixed.NewPrice(limTicks)
	stpTicks, _ := fixed.ParseDecimal("184.50")
	stpPx, _ := fixed.NewPrice(stpTicks)

	cases := []struct {
		cid      string
		ordType  execution.OrderType
		tif      execution.TimeInForce
		limitPx  fixed.Price
		stopPx   fixed.Price
		wantType string
		wantTIF  string
	}{
		{"c-mkt-day", execution.OrderMarket, execution.TIFDay, fixed.Price{}, fixed.Price{}, "market", "day"},
		{"c-lmt-gtc", execution.OrderLimit, execution.TIFGTC, limPx, fixed.Price{}, "limit", "gtc"},
		{"c-stp-ioc", execution.OrderStop, execution.TIFIOC, fixed.Price{}, stpPx, "stop", "ioc"},
		{"c-stplmt-moo", execution.OrderStopLimit, execution.TIFMOO, limPx, stpPx, "stop_limit", "opg"},
		{"c-mkt-moc", execution.OrderMarket, execution.TIFMOC, fixed.Price{}, fixed.Price{}, "market", "cls"},
	}

	for _, tc := range cases {
		rep, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
			ClientOrderID: tc.cid,
			Symbol:        "AAPL",
			Market:        instrument.MarketUS,
			Side:          ledger.SideBuy,
			Type:          tc.ordType,
			TIF:           tc.tif,
			Qty:           qty,
			LimitPrice:    tc.limitPx,
			StopPrice:     tc.stopPx,
		})
		if err != nil {
			t.Fatalf("%s submit failed: %v", tc.cid, err)
		}
		if rep.State != execution.StateAcked || rep.ClientOrderID != tc.cid {
			t.Fatalf("%s unexpected report: %+v", tc.cid, rep)
		}
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.submittedReqs) != len(cases) {
		t.Fatalf("got %d submissions, want %d", len(srv.submittedReqs), len(cases))
	}
	for i, tc := range cases {
		got := srv.submittedReqs[i]
		if got.Qty != "0.375" || got.Type != tc.wantType || got.TimeInForce != tc.wantTIF || got.ClientOrderID != tc.cid {
			t.Fatalf("req %d = %+v, want qty=0.375 type=%s tif=%s cid=%s", i, got, tc.wantType, tc.wantTIF, tc.cid)
		}
	}
}

func newUSDExecutor(t *testing.T, srv *mockAlpacaServer, mode execution.Mode) (*execution.GuardedExecutor, *ledger.Ledger) {
	t.Helper()
	c, err := NewClient(Config{
		Mode:      mode,
		BaseURL:   srv.srv.URL,
		DataURL:   srv.srv.URL,
		APIKey:    "test-alpaca-key",
		APISecret: "test-alpaca-secret",
		RootCAs:   srv.rootCAs(),
	})
	if err != nil {
		t.Fatal(err)
	}
	wal, err := execution.OpenVenueWAL(filepath.Join(t.TempDir(), "alpaca.wal.jsonl"), "alpaca")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wal.Close() })

	usdCap, _ := fixed.NewNotional(100_000 * fixed.Scale)
	dailyCap, _ := fixed.NewNotional(500_000 * fixed.Scale)
	flags := execution.LiveSafetyFlags{
		Mode:            mode,
		ConfirmLive:     mode == execution.ModeLive,
		MaxDailyLossKRW: dailyCap,
		BaseCurrency:    ledger.CurrencyUSD,
		MaxOrderNotionalByCurrency: map[ledger.Currency]fixed.Notional{
			ledger.CurrencyUSD: usdCap,
		},
		StrategyName:    "us_equities_alpha",
		AllowUnverified: mode == execution.ModeLive,
	}
	g, err := execution.NewGuardedExecutor(c, flags, wal)
	if err != nil {
		t.Fatal(err)
	}
	g.SetNotFoundAuthorityBound(0)

	cashTicks, _ := fixed.ParseDecimal("25000.50")
	local, err := ledger.NewWithCurrency(fixed.NewCash(cashTicks), ledger.CurrencyUSD, ledger.AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	return g, local
}

func TestGuardedExecutorReconcileDispatchCancelDuplicateAndTimeoutRecovery(t *testing.T) {
	srv := newMockAlpacaServer(t, true)
	srv.positions = []map[string]any{
		{"symbol": "AAPL", "qty": "2.5", "side": "long"},
		{"symbol": "TSLA", "qty": "1.25", "side": "short"},
	}

	g, local := newUSDExecutor(t, srv, execution.ModeLive)
	aaplQty, _ := fixed.NewQty(2*fixed.Scale + fixed.Scale/2)
	px100, _ := fixed.PriceFromInt(100)
	if err := local.ApplyFill(ledger.FillEvent{
		Date:   timeline.MakeDate(2026, time.December, 22),
		Symbol: "AAPL",
		Side:   ledger.SideBuy,
		Qty:    aaplQty,
		Price:  px100,
	}); err != nil {
		t.Fatal(err)
	}
	tslaQty, _ := fixed.NewQty(fixed.Scale + fixed.Scale/4)
	local.ShortPositions = map[string]*ledger.ShortPosition{
		"TSLA": {Symbol: "TSLA", Qty: tslaQty},
	}
	local.Cash = fixed.NewCash(25000*fixed.Scale + fixed.Scale/2)

	if err := g.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatalf("startup reconciliation failed: %v", err)
	}

	fracQty, _ := fixed.NewQty(fixed.Scale / 2)
	rep, err := g.Dispatch(context.Background(), local, execution.OrderRequest{
		ClientOrderID: "alp-cid-1",
		IntentID:      "intent-1",
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "MSFT",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           fracQty,
		LimitPrice:    px100,
	})
	if err != nil || rep.State != execution.StateAcked {
		t.Fatalf("dispatch failed: rep=%+v err=%v", rep, err)
	}

	if _, dupErr := g.Dispatch(context.Background(), local, execution.OrderRequest{
		ClientOrderID: "alp-cid-1",
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "MSFT",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           fracQty,
		LimitPrice:    px100,
	}); !errors.Is(dupErr, execution.ErrDuplicateOrder) {
		t.Fatalf("expected ErrDuplicateOrder, got %v", dupErr)
	}

	cancelRep, err := g.CancelOrder(context.Background(), "alp-cid-1")
	if err != nil || cancelRep.State != execution.StateCanceled {
		t.Fatalf("cancel failed: rep=%+v err=%v", cancelRep, err)
	}

	srv.mu.Lock()
	srv.submitMode = "reject"
	srv.mu.Unlock()
	rejRep, rejErr := g.Dispatch(context.Background(), local, execution.OrderRequest{
		ClientOrderID: "alp-cid-rej",
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "MSFT",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           fracQty,
		ExpectedPrice: px100,
	})
	if !errors.Is(rejErr, execution.ErrOrderRejected) || rejRep.State != execution.StateRejected {
		t.Fatalf("expected ErrOrderRejected, got rep=%+v err=%v", rejRep, rejErr)
	}

	srv.mu.Lock()
	srv.submitMode = "timeout"
	srv.mu.Unlock()
	tCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	toRep, toErr := g.Dispatch(tCtx, local, execution.OrderRequest{
		ClientOrderID: "alp-cid-timeout",
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "NVDA",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           fracQty,
		LimitPrice:    px100,
	})
	if toErr == nil || toRep.State != execution.StateUnknown {
		t.Fatalf("expected timeout -> StateUnknown, got rep=%+v err=%v", toRep, toErr)
	}

	resRep, err := g.ResolveUnknown(context.Background(), "alp-cid-timeout", timeline.Date{}, true)
	if err != nil || resRep.State != execution.StatePendingNew {
		t.Fatalf("expected QueryNotFound recovery to StatePendingNew for retry, got rep=%+v err=%v", resRep, err)
	}
	unsentCancel, err := g.CancelOrder(context.Background(), "alp-cid-timeout")
	if err != nil || unsentCancel.State != execution.StateCanceled {
		t.Fatalf("expected unsent retry cancel to StateCanceled, got rep=%+v err=%v", unsentCancel, err)
	}

	srv.mu.Lock()
	srv.submitMode = "timeout_with_fill"
	srv.mu.Unlock()
	if err := g.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatalf("Reconcile before reset failed: %v", err)
	}
	if err := g.OperatorReset(timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))); err != nil {
		t.Fatalf("OperatorReset failed: %v", err)
	}
	tCtx2, cancel2 := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel2()
	_, _ = g.Dispatch(tCtx2, local, execution.OrderRequest{
		ClientOrderID: "alp-cid-timeout-fill",
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "NVDA",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           fracQty,
		LimitPrice:    px100,
	})
	fillRep, err := g.ResolveUnknown(context.Background(), "alp-cid-timeout-fill", timeline.Date{}, true)
	if err != nil || fillRep.State != execution.StateFilled || fillRep.FilledQty.Ticks() != fracQty.Ticks() {
		t.Fatalf("expected QueryFilled recovery, got rep=%+v err=%v", fillRep, err)
	}
}

func TestQuoteClientTransportRefusesTradingEndpointsAndScrubsSecrets(t *testing.T) {
	srv := newMockAlpacaServer(t, true)
	qc, err := NewQuoteClient(QuoteConfig{
		DataURL:   srv.srv.URL,
		APIKey:    "test-alpaca-key",
		APISecret: "test-alpaca-secret",
		RootCAs:   srv.rootCAs(),
	})
	if err != nil {
		t.Fatal(err)
	}
	q, err := qc.FetchLatestQuote(context.Background(), "AAPL")
	if err != nil || q.BidPrice.Ticks() == 0 || q.AskPrice.Ticks() <= q.BidPrice.Ticks() {
		t.Fatalf("FetchLatestQuote failed: q=%+v err=%v", q, err)
	}
	tr, err := qc.FetchLatestTrade(context.Background(), "AAPL")
	if err != nil || tr.Price.Ticks() == 0 || tr.Size.Ticks() == 0 {
		t.Fatalf("FetchLatestTrade failed: tr=%+v err=%v", tr, err)
	}
	bars, err := qc.FetchDailyBars(context.Background(), "AAPL", timeline.MakeDate(2026, time.December, 20), timeline.MakeDate(2026, time.December, 23))
	if err != nil || len(bars) != 1 || !bars[0].VerifiedRaw {
		t.Fatalf("FetchDailyBars failed: bars=%+v err=%v", bars, err)
	}

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v2/orders"},
		{http.MethodPost, "/v2/orders"},
		{http.MethodGet, "/v2/positions"},
		{http.MethodGet, "/v2/account"},
		{http.MethodPost, "/v2/stocks/AAPL/quotes/latest"},
	} {
		req, _ := http.NewRequest(tc.method, srv.srv.URL+tc.path, nil)
		if _, err := qc.inner.http.Do(req); !errors.Is(err, ErrQuoteOnly) {
			t.Fatalf("%s %s must fail ErrQuoteOnly, got %v", tc.method, tc.path, err)
		}
	}

	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   srv.srv.URL,
		APIKey:    "test-alpaca-key",
		APISecret: "test-alpaca-secret",
		RootCAs:   srv.rootCAs(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	srv.submitMode = "echo_secret"
	srv.mu.Unlock()
	px100, _ := fixed.PriceFromInt(100)
	q1, _ := fixed.QtyFromInt(1)
	_, err = c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "scrub-test",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		Qty:           q1,
		ExpectedPrice: px100,
	})
	if err == nil {
		t.Fatal("expected rejection error")
	}
	if strings.Contains(err.Error(), "test-alpaca-key") || strings.Contains(err.Error(), "test-alpaca-secret") {
		t.Fatalf("error leaked secrets: %v", err)
	}

	srv.mu.Lock()
	srv.oversize = true
	srv.mu.Unlock()
	if _, err := c.FetchAccountState(context.Background()); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge, got %v", err)
	}
}

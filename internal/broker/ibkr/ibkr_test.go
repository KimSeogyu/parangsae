package ibkr

import (
	"context"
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

type mockIBKRServer struct {
	srv         *httptest.Server
	mu          sync.Mutex
	ordersByCID map[string]map[string]any
	ordersByID  map[string]map[string]any
	replies     map[string][]ibkrOrderReplyItem
	submitted   []ibkrOrdersSubmitPayload
	replyCalls  int
	submitMode  string
	confirmIDs  []string
	confirmMsg  []string
	cancelDeny  bool
	oversize    bool
	accountCash string
	positions   []map[string]any
}

func newMockIBKRServer(t *testing.T) *mockIBKRServer {
	t.Helper()
	m := &mockIBKRServer{
		ordersByCID: make(map[string]map[string]any),
		ordersByID:  make(map[string]map[string]any),
		replies:     make(map[string][]ibkrOrderReplyItem),
		accountCash: "50000.25",
		positions:   []map[string]any{},
	}
	m.srv = httptest.NewTLSServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockIBKRServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Cookie") == "" && r.Header.Get("Authorization") == "" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"not authenticated"}`))
		return
	}
	m.mu.Lock()
	oversize := m.oversize
	m.mu.Unlock()
	if oversize {
		w.WriteHeader(http.StatusOK)
		chunk := strings.Repeat("b", 1024*1024)
		for i := 0; i < 17; i++ {
			_, _ = w.Write([]byte(chunk))
		}
		return
	}

	switch {
	case r.URL.Path == accountsPath && r.Method == http.MethodGet:
		_, _ = w.Write([]byte(paperLoginReply))
	case r.URL.Path == "/v1/api/trsrv/stocks" && r.Method == http.MethodGet:
		m.handleTrsrvStocks(w, r)
	case r.URL.Path == "/v1/api/iserver/marketdata/snapshot" && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"conid": 265598, "31": "195.25", "84": "195.20", "86": "195.30"},
		})
	case strings.HasSuffix(r.URL.Path, "/summary") && r.Method == http.MethodGet:
		m.mu.Lock()
		cash := m.accountCash
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"totalcashvalue": map[string]any{"currency": "USD", "amount": cash},
		})
	case strings.Contains(r.URL.Path, "/positions/") && r.Method == http.MethodGet:
		m.handlePositions(w, r)
	case r.URL.Path == "/v1/api/iserver/account/orders" && r.Method == http.MethodGet:
		m.handleListOrders(w)
	case strings.HasPrefix(r.URL.Path, "/v1/api/iserver/account/order/status/") && r.Method == http.MethodGet:
		id := strings.TrimPrefix(r.URL.Path, "/v1/api/iserver/account/order/status/")
		m.handleOrderStatus(w, id)
	case strings.HasSuffix(r.URL.Path, "/orders") && r.Method == http.MethodPost:
		m.handleSubmitOrders(w, r)
	case strings.HasPrefix(r.URL.Path, "/v1/api/iserver/reply/") && r.Method == http.MethodPost:
		id := strings.TrimPrefix(r.URL.Path, "/v1/api/iserver/reply/")
		m.handleReply(w, id)
	case strings.Contains(r.URL.Path, "/order/") && r.Method == http.MethodDelete:
		parts := strings.Split(r.URL.Path, "/order/")
		m.handleCancel(w, parts[len(parts)-1])
	default:
		http.NotFound(w, r)
	}
}

func (m *mockIBKRServer) handleTrsrvStocks(w http.ResponseWriter, r *http.Request) {
	sym := strings.ToUpper(r.URL.Query().Get("symbols"))
	conid := int64(265598)
	if sym == "MSFT" {
		conid = 272093
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		sym: []map[string]any{
			{"contracts": []map[string]any{{"conid": conid, "exchange": "NASDAQ", "isUS": true}}},
		},
	})
}

func (m *mockIBKRServer) handlePositions(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/0") {
		_ = json.NewEncoder(w).Encode(m.positions)
		return
	}
	_ = json.NewEncoder(w).Encode([]any{})
}

func (m *mockIBKRServer) handleListOrders(w http.ResponseWriter) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]map[string]any, 0, len(m.ordersByID))
	for _, o := range m.ordersByID {
		out = append(out, o)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"orders": out})
}

func (m *mockIBKRServer) handleOrderStatus(w http.ResponseWriter, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.ordersByID[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"order not found"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"order_id":      rec["orderId"],
		"symbol":        rec["ticker"],
		"side":          rec["side"],
		"total_size":    rec["totalSize"],
		"cum_fill":      rec["filledQuantity"],
		"average_price": rec["avgPrice"],
		"order_status":  rec["status"],
	})
}

func (m *mockIBKRServer) handleSubmitOrders(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var payload ibkrOrdersSubmitPayload
	if err := json.Unmarshal(raw, &payload); err != nil || len(payload.Orders) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	tkt := payload.Orders[0]
	m.mu.Lock()
	m.submitted = append(m.submitted, payload)
	mode := m.submitMode
	confirmIDs := append([]string(nil), m.confirmIDs...)
	confirmMsg := append([]string(nil), m.confirmMsg...)
	m.mu.Unlock()

	switch mode {
	case "timeout":
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		return
	case "timeout_with_fill":
		m.recordOrder(tkt, "Filled", string(tkt.Quantity), "190.50")
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		return
	case "reject":
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"order rejected: price out of bounds"}`))
		return
	case "echo_secret":
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"denied for ibkr-secret-cookie ibkr-secret-token U1234567"}`))
		return
	case "confirm_approved":
		replyID := "reply-1"
		m.mu.Lock()
		m.replies[replyID] = []ibkrOrderReplyItem{{OrderID: "ibkr-" + tkt.COID, OrderStatus: "Submitted"}}
		m.mu.Unlock()
		m.recordOrder(tkt, "Submitted", "0", "0")
		_ = json.NewEncoder(w).Encode([]ibkrOrderReplyItem{{
			ID:         replyID,
			Message:    []string{"Order size precaution check."},
			MessageIDs: []string{"o163"},
		}})
		return
	case "confirm_custom":
		replyID := "reply-custom"
		m.mu.Lock()
		m.replies[replyID] = []ibkrOrderReplyItem{{OrderID: "ibkr-" + tkt.COID, OrderStatus: "Submitted"}}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode([]ibkrOrderReplyItem{{
			ID:         replyID,
			Message:    confirmMsg,
			MessageIDs: confirmIDs,
		}})
		return
	case "confirm_loop":
		m.mu.Lock()
		m.replies["loop-1"] = []ibkrOrderReplyItem{{ID: "loop-2", Message: []string{"Precaution"}, MessageIDs: []string{"o163"}}}
		m.replies["loop-2"] = []ibkrOrderReplyItem{{ID: "loop-3", Message: []string{"Precaution"}, MessageIDs: []string{"o163"}}}
		m.replies["loop-3"] = []ibkrOrderReplyItem{{ID: "loop-4", Message: []string{"Precaution"}, MessageIDs: []string{"o163"}}}
		m.replies["loop-4"] = []ibkrOrderReplyItem{{ID: "loop-5", Message: []string{"Precaution"}, MessageIDs: []string{"o163"}}}
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode([]ibkrOrderReplyItem{{
			ID:         "loop-1",
			Message:    []string{"Precaution"},
			MessageIDs: []string{"o163"},
		}})
		return
	}

	m.recordOrder(tkt, "Submitted", "0", "0")
	_ = json.NewEncoder(w).Encode([]ibkrOrderReplyItem{{
		OrderID:     "ibkr-" + tkt.COID,
		OrderStatus: "Submitted",
	}})
}

func (m *mockIBKRServer) recordOrder(tkt ibkrOrderTicket, status, filled, avgPx string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := "ibkr-" + tkt.COID
	rec := map[string]any{
		"orderId":             id,
		"order_ref":           tkt.COID,
		"ticker":              "AAPL",
		"side":                tkt.Side,
		"status":              status,
		"totalSize":           string(tkt.Quantity),
		"filledQuantity":      filled,
		"avgPrice":            avgPx,
		"lastExecutionTime_r": 1702317649000,
	}
	m.ordersByCID[tkt.COID] = rec
	m.ordersByID[id] = rec
}

func (m *mockIBKRServer) handleReply(w http.ResponseWriter, id string) {
	m.mu.Lock()
	m.replyCalls++
	next, ok := m.replies[id]
	m.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_ = json.NewEncoder(w).Encode(next)
}

func (m *mockIBKRServer) handleCancel(w http.ResponseWriter, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancelDeny {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"error":"order already filled"}`))
		return
	}
	rec, ok := m.ordersByID[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"order not found"}`))
		return
	}
	rec["status"] = "Cancelled"
	_ = json.NewEncoder(w).Encode(map[string]any{"msg": "Request was submitted", "order_id": id})
}

func TestIBKRStoreAndTLSPolicy(t *testing.T) {
	env := map[string]string{
		"IBKR_BASE_URL":       "https://127.0.0.1:5000",
		"IBKR_ACCOUNT_ID":     "U1234567",
		"IBKR_SESSION_COOKIE": "ibkr-secret-cookie",
		"IBKR_TOKEN":          "ibkr-secret-token",
	}
	store := secrets.LoadFrom(nil, func(k string) string { return env[k] })

	cfg, err := LoadConfigFromStore(store, execution.ModePaper)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccountID != "U1234567" || cfg.SessionCookie != "ibkr-secret-cookie" || cfg.Token != "ibkr-secret-token" {
		t.Fatalf("unexpected IBKR config fields")
	}
	if strings.Contains(cfg.String(), "U1234567") || strings.Contains(cfg.String(), "ibkr-secret-cookie") || strings.Contains(cfg.String(), "ibkr-secret-token") {
		t.Fatalf("Config.String leaked secrets: %s", cfg.String())
	}

	if _, err := NewClient(Config{
		Mode:               execution.ModeLive,
		BaseURL:            "https://gateway.remote.example.com:5000",
		AccountID:          "U1234567",
		Token:              "tok",
		InsecureSkipVerify: true,
	}); !errors.Is(err, ErrInsecureBaseURL) {
		t.Fatalf("remote ModeLive with InsecureSkipVerify must fail ErrInsecureBaseURL, got %v", err)
	}

	missingStore := secrets.LoadFrom(nil, func(string) string { return "" })
	if _, err := LoadConfigFromStore(missingStore, execution.ModePaper); !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("expected ErrMissingCreds, got %v", err)
	}

	statuses := CredentialStatus(store)
	if len(statuses) != 2 || !statuses[0].Present || !statuses[1].Present {
		t.Fatalf("unexpected IBKR CredentialStatus: %+v", statuses)
	}
	qCfg, err := LoadQuoteConfigFromStore(store)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(qCfg.GoString(), "ibkr-secret-cookie") || strings.Contains(qCfg.String(), "ibkr-secret-token") {
		t.Fatalf("QuoteConfig.String leaked secrets: %s", qCfg.String())
	}
}

func TestIBKRConfirmHandlingAndRefusals(t *testing.T) {
	srv := newMockIBKRServer(t)
	c, err := NewClient(Config{
		Mode:               execution.ModePaper,
		BaseURL:            srv.srv.URL,
		AccountID:          "U1234567",
		SessionCookie:      "ibkr-secret-cookie",
		Token:              "ibkr-secret-token",
		InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	px, _ := fixed.PriceFromInt(195)
	qty, _ := fixed.NewQty(fixed.Scale + fixed.Scale/2)

	srv.mu.Lock()
	srv.submitMode = "confirm_approved"
	srv.mu.Unlock()
	rep, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "coid-ok",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty,
		LimitPrice:    px,
	})
	if err != nil || rep.State != execution.StateAcked || rep.BrokerOrderID != "ibkr-coid-ok" {
		t.Fatalf("approved confirmation failed: rep=%+v err=%v", rep, err)
	}

	srv.mu.Lock()
	srv.submitMode = "confirm_custom"
	srv.confirmIDs = []string{"o999"}
	srv.confirmMsg = []string{"Unknown warning code"}
	srv.mu.Unlock()
	if _, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "coid-unknown-id",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty,
		LimitPrice:    px,
	}); !errors.Is(err, execution.ErrOrderRejected) || !errors.Is(err, ErrConfirmRefused) {
		t.Fatalf("unknown confirm messageId must be refused, got %v", err)
	}

	srv.mu.Lock()
	srv.submitMode = "confirm_custom"
	srv.confirmIDs = []string{"o163"}
	srv.confirmMsg = []string{"Insufficient margin available; cash deficit detected"}
	srv.mu.Unlock()
	if _, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "coid-margin",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty,
		LimitPrice:    px,
	}); !errors.Is(err, execution.ErrOrderRejected) || !errors.Is(err, ErrConfirmRefused) {
		t.Fatalf("margin-deficit confirmation must be refused, got %v", err)
	}

	srv.mu.Lock()
	srv.submitMode = "confirm_loop"
	srv.replyCalls = 0
	srv.mu.Unlock()
	if _, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "coid-loop",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty,
		LimitPrice:    px,
	}); !errors.Is(err, execution.ErrOrderRejected) || !errors.Is(err, ErrConfirmRefused) {
		t.Fatalf("unbounded confirm loop must be refused, got %v", err)
	}
	srv.mu.Lock()
	calls := srv.replyCalls
	srv.mu.Unlock()
	if calls != DefaultMaxConfirmIter {
		t.Fatalf("expected %d reply iterations, got %d", DefaultMaxConfirmIter, calls)
	}
}

func TestIBKRGuardedExecutorLifecycleAndQuoteClient(t *testing.T) {
	srv := newMockIBKRServer(t)
	srv.positions = []map[string]any{
		{"ticker": "AAPL", "position": 3.5},
	}
	srv.recordOrder(ibkrOrderTicket{COID: "earlier-order", Side: "SELL", Quantity: json.RawMessage("1")}, "Cancelled", "0", "0")

	c, err := NewClient(Config{
		Mode:               execution.ModeLive,
		BaseURL:            srv.srv.URL,
		AccountID:          "U1234567",
		SessionCookie:      "ibkr-secret-cookie",
		Token:              "ibkr-secret-token",
		InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	wal, err := execution.OpenVenueWAL(filepath.Join(t.TempDir(), "ibkr.wal.jsonl"), "ibkr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wal.Close() })

	usdCap, _ := fixed.NewNotional(100_000 * fixed.Scale)
	dailyCap, _ := fixed.NewNotional(500_000 * fixed.Scale)
	g, err := execution.NewGuardedExecutor(c, execution.LiveSafetyFlags{
		Mode:            execution.ModeLive,
		ConfirmLive:     true,
		MaxDailyLossKRW: dailyCap,
		BaseCurrency:    ledger.CurrencyUSD,
		MaxOrderNotionalByCurrency: map[ledger.Currency]fixed.Notional{
			ledger.CurrencyUSD: usdCap,
		},
		StrategyName:    "ibkr_us_strat",
		AllowUnverified: true,
	}, wal)
	if err != nil {
		t.Fatal(err)
	}
	g.SetNotFoundAuthorityBound(0)

	cashTicks, _ := fixed.ParseDecimal("50000.25")
	local, err := ledger.NewWithCurrency(fixed.NewCash(cashTicks), ledger.CurrencyUSD, ledger.AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	aaplQty, _ := fixed.NewQty(3*fixed.Scale + fixed.Scale/2)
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
	local.Cash = fixed.NewCash(cashTicks)

	if err := g.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatalf("IBKR Reconcile failed: %v", err)
	}

	qHalf, _ := fixed.NewQty(fixed.Scale / 2)
	rep, err := g.Dispatch(context.Background(), local, execution.OrderRequest{
		ClientOrderID: "ibkr-cid-1",
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "MSFT",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qHalf,
		LimitPrice:    px100,
	})
	if err != nil || rep.State != execution.StateAcked {
		t.Fatalf("dispatch failed: rep=%+v err=%v", rep, err)
	}

	cRep, err := g.CancelOrder(context.Background(), "ibkr-cid-1")
	if err != nil || cRep.State != execution.StateCanceled {
		t.Fatalf("cancel failed: rep=%+v err=%v", cRep, err)
	}

	if _, err := c.resolveConID(context.Background(), "AAPL"); err != nil {
		t.Fatalf("pre-resolve AAPL conID failed: %v", err)
	}
	srv.mu.Lock()
	srv.submitMode = "timeout"
	srv.mu.Unlock()
	tCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	uRep, uErr := g.Dispatch(tCtx, local, execution.OrderRequest{
		ClientOrderID: "ibkr-cid-timeout",
		ApprovalEpoch: g.CurrentHaltEpoch(),
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qHalf,
		LimitPrice:    px100,
	})
	if uErr == nil || uRep.State != execution.StateUnknown {
		t.Fatalf("expected timeout -> StateUnknown, got rep=%+v err=%v", uRep, uErr)
	}
	resRep, err := g.ResolveUnknown(context.Background(), "ibkr-cid-timeout", timeline.Date{}, true)
	if err != nil || resRep.State != execution.StatePendingNew {
		t.Fatalf("expected QueryNotFound recovery to StatePendingNew for retry, got rep=%+v err=%v", resRep, err)
	}
	unsentCancel, err := g.CancelOrder(context.Background(), "ibkr-cid-timeout")
	if err != nil || unsentCancel.State != execution.StateCanceled {
		t.Fatalf("expected unsent retry cancel to StateCanceled, got rep=%+v err=%v", unsentCancel, err)
	}

	qc, err := NewQuoteClient(QuoteConfig{
		BaseURL:            srv.srv.URL,
		SessionCookie:      "ibkr-secret-cookie",
		Token:              "ibkr-secret-token",
		InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	conID, err := qc.FetchContractID(context.Background(), "AAPL")
	if err != nil || conID != 265598 {
		t.Fatalf("FetchContractID failed: conID=%d err=%v", conID, err)
	}
	snap, err := qc.FetchMarketDataSnapshot(context.Background(), conID)
	if err != nil || snap.LastPrice.Ticks() == 0 {
		t.Fatalf("FetchMarketDataSnapshot failed: snap=%+v err=%v", snap, err)
	}
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/v1/api/iserver/account/U1234567/orders"},
		{http.MethodGet, "/v1/api/iserver/account/orders"},
		{http.MethodPost, "/v1/api/iserver/reply/r1"},
		{http.MethodGet, "/v1/api/portfolio/U1234567/summary"},
		{http.MethodPost, "/v1/api/iserver/marketdata/snapshot"},
	} {
		req, _ := http.NewRequest(tc.method, srv.srv.URL+tc.path, nil)
		if _, err := qc.inner.http.Do(req); !errors.Is(err, ErrQuoteOnly) {
			t.Fatalf("%s %s must fail ErrQuoteOnly, got %v", tc.method, tc.path, err)
		}
	}

	srv.mu.Lock()
	srv.submitMode = "echo_secret"
	srv.mu.Unlock()
	_, secErr := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "scrub-ibkr",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		Qty:           qHalf,
		ExpectedPrice: px100,
	})
	if secErr == nil {
		t.Fatal("expected rejection error")
	}
	if strings.Contains(secErr.Error(), "ibkr-secret-cookie") || strings.Contains(secErr.Error(), "ibkr-secret-token") || strings.Contains(secErr.Error(), "U1234567") {
		t.Fatalf("error leaked IBKR secrets: %v", secErr)
	}

	srv.mu.Lock()
	srv.oversize = true
	srv.mu.Unlock()
	if _, err := c.FetchAccountState(context.Background()); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge, got %v", err)
	}
}

package kis

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

type quoteVenue struct {
	mu       sync.Mutex
	requests []string
	headers  []http.Header
	bodies   []string
	price    string
}

func (v *quoteVenue) serve(w http.ResponseWriter, r *http.Request) {
	buf := make([]byte, 4096)
	n, _ := r.Body.Read(buf)
	v.mu.Lock()
	v.requests = append(v.requests, r.Method+" "+r.URL.RequestURI())
	v.headers = append(v.headers, r.Header.Clone())
	v.bodies = append(v.bodies, string(buf[:n]))
	price := v.price
	v.mu.Unlock()
	switch r.URL.Path {
	case "/oauth2/tokenP":
		_, _ = w.Write([]byte(`{"access_token":"quote-token","expires_in":3600}`))
	case "/uapi/domestic-stock/v1/quotations/inquire-price":
		_, _ = w.Write([]byte(price))
	case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
		_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"30000","stck_hgpr":"30500","stck_lwpr":"29900","stck_clpr":"30200","acml_vol":"120000"}]}`))
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

const quoteVenuePrice = `{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"KOSPI200","iscd_stat_cls_code":"55","stck_prpr":"30200","stck_mxpr":"39000","stck_llam":"21000","acml_vol":"120000"}}`

func newQuoteVenue(t *testing.T) (*quoteVenue, string) {
	t.Helper()
	v := &quoteVenue{price: quoteVenuePrice}
	srv := httptest.NewServer(http.HandlerFunc(v.serve))
	t.Cleanup(srv.Close)
	return v, srv.URL
}

func quoteTestConfig(baseURL string) Config {
	return Config{Mode: execution.ModeLive, BaseURL: baseURL, AppKey: "quote-key", AppSecret: "quote-secret", AccountNo: "87654321", ProdCode: "01"}
}

func newTestQuoteClient(t *testing.T, baseURL string) *QuoteClient {
	t.Helper()
	q, err := NewQuoteClient(quoteTestConfig(baseURL))
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestQuoteClientExposesOnlyMarketDataMethods(t *testing.T) {
	q := newTestQuoteClient(t, "http://127.0.0.1:1")
	if _, ok := any(q).(execution.ExecutionPort); ok {
		t.Fatal("QuoteClient must not be an execution.ExecutionPort")
	}
	if _, ok := any(q).(execution.UnattributedOrderPort); ok {
		t.Fatal("QuoteClient must not be an execution.UnattributedOrderPort")
	}
	if _, ok := any(q).(execution.OrderValidator); ok {
		t.Fatal("QuoteClient must not be an execution.OrderValidator")
	}
	typ := reflect.TypeOf(q)
	var methods []string
	for i := range typ.NumMethod() {
		methods = append(methods, typ.Method(i).Name)
	}
	want := []string{"FetchCurrentPrice", "FetchDailyDualOHLCV", "FetchSessionQuote", "FetchSymbolMeta"}
	if !slices.Equal(methods, want) {
		t.Fatalf("QuoteClient methods = %v, want exactly %v", methods, want)
	}
	for i := range typ.Elem().NumField() {
		if field := typ.Elem().Field(i); field.IsExported() || field.Anonymous {
			t.Fatalf("QuoteClient must not expose its inner client through field %s", field.Name)
		}
	}
}

func TestQuoteClientDropsTheAccountNumber(t *testing.T) {
	v, base := newQuoteVenue(t)
	q := newTestQuoteClient(t, base)
	if q.inner.cfg.AccountNo != "" || q.inner.cfg.ProdCode != "" {
		t.Fatal("QuoteClient kept account fields")
	}
	ctx := context.Background()
	if _, err := q.FetchSymbolMeta(ctx, "005930"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.FetchCurrentPrice(ctx, "005930"); err != nil {
		t.Fatal(err)
	}
	day := timeline.MakeDate(2024, 7, 10)
	bars, err := q.FetchDailyDualOHLCV(ctx, DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: day, ToDate: day})
	if err != nil || len(bars) != 1 {
		t.Fatalf("daily bars = %v, %v", bars, err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.requests) < 5 {
		t.Fatalf("expected a token and four quotation requests, got %v", v.requests)
	}
	for i, line := range v.requests {
		if all := fmt.Sprint(line, v.headers[i], v.bodies[i]); strings.Contains(all, "87654321") {
			t.Fatalf("request %s carried the account number", line)
		}
		if line != "POST /oauth2/tokenP" && !strings.HasPrefix(line, "GET /uapi/domestic-stock/v1/quotations/") {
			t.Fatalf("unexpected request %s", line)
		}
	}
}

func TestQuoteClientTransportRefusesEverythingButTokenAndQuotations(t *testing.T) {
	v, base := newQuoteVenue(t)
	q := newTestQuoteClient(t, base)
	refused := []struct{ method, target string }{
		{http.MethodPost, base + "/uapi/domestic-stock/v1/trading/order-cash"},
		{http.MethodPost, base + "/uapi/domestic-stock/v1/trading/order-rvsecncl"},
		{http.MethodGet, base + "/uapi/domestic-stock/v1/trading/inquire-balance"},
		{http.MethodGet, base + "/uapi/domestic-stock/v1/trading/inquire-daily-ccld"},
		{http.MethodPost, base + "/uapi/domestic-stock/v1/quotations/inquire-price"},
		{http.MethodPut, base + "/uapi/domestic-stock/v1/quotations/inquire-price"},
		{http.MethodGet, base + "/oauth2/tokenP"},
		{http.MethodPost, base + "/oauth2/tokenP/../../uapi/domestic-stock/v1/trading/order-cash"},
		{http.MethodPost, base + "/oauth2/revokeP"},
		{http.MethodGet, base + "/uapi/domestic-stock/v1/quotations"},
		{http.MethodGet, base + "/uapi/domestic-stock/v1/quotations/"},
		{http.MethodGet, base + "/uapi/domestic-stock/v1/quotations/../trading/inquire-balance"},
		{http.MethodGet, base + "/uapi/domestic-stock/v1/quotations/%2e%2e/trading/inquire-balance"},
		{http.MethodGet, base + "/uapi/domestic-stock/v1/quotations%2F..%2Ftrading/inquire-balance"},
		{http.MethodGet, base + "/uapi/domestic-stock/v1/quotations//../trading/inquire-balance"},
		{http.MethodGet, base + "/x/uapi/domestic-stock/v1/quotations/inquire-price"},
		{http.MethodGet, "http://example.invalid/uapi/domestic-stock/v1/quotations/inquire-price"},
		{http.MethodGet, strings.Replace(base, "http://", "https://", 1) + "/uapi/domestic-stock/v1/quotations/inquire-price"},
	}
	for _, tc := range refused {
		req, err := http.NewRequestWithContext(context.Background(), tc.method, tc.target, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := q.inner.http.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, ErrQuoteOnly) {
			t.Fatalf("%s %s must be refused with ErrQuoteOnly, got %v", tc.method, tc.target, err)
		}
	}
	spoofed, err := http.NewRequestWithContext(context.Background(), http.MethodGet, base+"/uapi/domestic-stock/v1/quotations/inquire-price", nil)
	if err != nil {
		t.Fatal(err)
	}
	spoofed.Host = "orders.example.invalid"
	if resp, err := q.inner.http.Do(spoofed); !errors.Is(err, ErrQuoteOnly) {
		if err == nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("a request with another Host header must be refused, got %v", err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.requests) != 0 {
		t.Fatalf("refused requests reached the server: %v", v.requests)
	}
}

func TestQuoteClientTransportStopsOrderMethodsOfTheInnerClient(t *testing.T) {
	v, base := newQuoteVenue(t)
	q := newTestQuoteClient(t, base)
	one, err := fixed.QtyFromInt(1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.inner.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "must-not-leave", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: 1, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: one,
	}); !errors.Is(err, ErrQuoteOnly) {
		t.Fatalf("inner SubmitOrder must be stopped by the transport, got %v", err)
	}
	if _, err := q.inner.FetchAccountState(context.Background()); !errors.Is(err, ErrQuoteOnly) {
		t.Fatalf("inner FetchAccountState must be stopped by the transport, got %v", err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, line := range v.requests {
		if line != "POST /oauth2/tokenP" {
			t.Fatalf("unexpected request %s", line)
		}
	}
}

func TestQuoteClientKeepsABasePathPrefix(t *testing.T) {
	tr := quoteOnlyTransport{scheme: "https", host: "quotes.example", pathPrefix: "/gw"}
	for target, want := range map[string]bool{
		"https://quotes.example/gw/uapi/domestic-stock/v1/quotations/inquire-price": true,
		"https://quotes.example/uapi/domestic-stock/v1/quotations/inquire-price":    false,
		"https://quotes.example/gw/uapi/domestic-stock/v1/trading/order-cash":       false,
	} {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		if got := tr.allows(&http.Request{Method: http.MethodGet, URL: u}); got != want {
			t.Fatalf("allows(%s) = %v, want %v", target, got, want)
		}
	}
}

func TestQuoteClientNeedsLiveCredentialsButNoAccount(t *testing.T) {
	cfg := quoteTestConfig("")
	cfg.AccountNo = ""
	cfg.TokenCachePath = t.TempDir() + "/token.json"
	q, err := NewQuoteClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if q.inner.cfg.BaseURL != BaseURLLive {
		t.Fatalf("quotes must default to the real KIS server, got %s", q.inner.cfg.BaseURL)
	}
	paper := quoteTestConfig("")
	paper.Mode = execution.ModePaper
	if _, err := NewQuoteClient(paper); !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("paper credentials must be refused, got %v", err)
	}
	keyless := quoteTestConfig("")
	keyless.AppKey = ""
	if _, err := NewQuoteClient(keyless); !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("missing app key must be refused, got %v", err)
	}
	plain := quoteTestConfig("http://openapi.example.invalid")
	if _, err := NewQuoteClient(plain); !errors.Is(err, ErrInsecureBaseURL) {
		t.Fatalf("plain http to a remote host must be refused, got %v", err)
	}
}

func TestQuoteClientBuiltFromTheLiveCredentialSet(t *testing.T) {
	env := map[string]string{
		"KIS_LIVE_APP_KEY": "live-key", "KIS_LIVE_APP_SECRET": "live-secret", "KIS_LIVE_ACCOUNT_NO": "87654321-01",
		"KIS_PAPER_APP_KEY": "paper-key", "KIS_PAPER_APP_SECRET": "paper-secret", "KIS_PAPER_ACCOUNT_NO": "50123456-01",
	}
	cfg, err := LoadConfigFromStore(secrets.LoadFrom(nil, func(k string) string { return env[k] }), execution.ModeLive)
	if err != nil {
		t.Fatal(err)
	}
	cfg.TokenCachePath = t.TempDir() + "/token.json"
	q, err := NewQuoteClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if q.inner.cfg.AppKey != "live-key" {
		t.Fatal("quotes must use the live app key")
	}
	if d := q.inner.diagnostic(""); strings.Contains(d, "ACCOUNT_NO") || !strings.Contains(d, "KIS_LIVE_APP_KEY") {
		t.Fatalf("diagnostics must name the live key and no account variable: %s", d)
	}
}

func TestQuoteClientSessionQuoteRequiresPriceLimitsAndVolume(t *testing.T) {
	v, base := newQuoteVenue(t)
	q := newTestQuoteClient(t, base)
	got, err := q.FetchSessionQuote(context.Background(), "005930")
	if err != nil {
		t.Fatal(err)
	}
	if got.Symbol != "005930" || got.Price.Ticks() != 30_200*fixed.Scale || got.UpperLimit.Ticks() != 39_000*fixed.Scale || got.LowerLimit.Ticks() != 21_000*fixed.Scale || got.Volume.WholeInt() != 120_000 {
		t.Fatalf("session quote = %+v", got)
	}
	for label, body := range map[string]string{
		"no upper limit":       `{"rt_cd":"0","output":{"stck_prpr":"30200","stck_llam":"21000","acml_vol":"1"}}`,
		"zero upper limit":     `{"rt_cd":"0","output":{"stck_prpr":"30200","stck_mxpr":"0","stck_llam":"21000","acml_vol":"1"}}`,
		"zero lower limit":     `{"rt_cd":"0","output":{"stck_prpr":"30200","stck_mxpr":"39000","stck_llam":"0","acml_vol":"1"}}`,
		"no volume":            `{"rt_cd":"0","output":{"stck_prpr":"30200","stck_mxpr":"39000","stck_llam":"21000"}}`,
		"zero price":           `{"rt_cd":"0","output":{"stck_prpr":"0","stck_mxpr":"39000","stck_llam":"21000","acml_vol":"1"}}`,
		"price above the band": `{"rt_cd":"0","output":{"stck_prpr":"40000","stck_mxpr":"39000","stck_llam":"21000","acml_vol":"1"}}`,
		"api rejection":        `{"rt_cd":"1","msg1":"nope"}`,
	} {
		v.mu.Lock()
		v.price = body
		v.mu.Unlock()
		if _, err := q.FetchSessionQuote(context.Background(), "005930"); err == nil {
			t.Fatalf("%s: a session quote without usable limits must be an error", label)
		}
	}
}

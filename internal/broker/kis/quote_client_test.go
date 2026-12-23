package kis

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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

func quoteTestConfig(baseURL string) QuoteConfig {
	return QuoteConfig{BaseURL: baseURL, AppKey: "quote-key", AppSecret: "quote-secret"}
}

func quoteTestStore(env map[string]string) *secrets.Store {
	return secrets.LoadFrom(nil, func(k string) string { return env[k] })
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

func TestQuoteClientNeverHoldsTheAccountNumber(t *testing.T) {
	v, base := newQuoteVenue(t)
	cfg, err := LoadQuoteConfigFromStore(quoteTestStore(map[string]string{
		"KIS_LIVE_APP_KEY": "live-key", "KIS_LIVE_APP_SECRET": "live-secret", "KIS_LIVE_ACCOUNT_NO": "87654321-01", "KIS_LIVE_BASE_URL": base,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if held := fmt.Sprintf("%+v %#v", cfg, struct{ QuoteConfig }{cfg}); strings.Contains(held, "87654321") || strings.Contains(held, "live-secret") {
		t.Fatalf("the quote configuration shows a secret: %s", held)
	}
	q, err := NewQuoteClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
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

func TestQuoteClientRefusesABaseURLWithAPath(t *testing.T) {
	v, base := newQuoteVenue(t)
	for _, suffix := range []string{"/gw", "/uapi/domestic-stock/v1/trading/order-cash", "/uapi/domestic-stock/v1/trading/order-cash%23", "/%2e%2e", "/."} {
		if _, err := NewQuoteClient(quoteTestConfig(base + suffix)); !errors.Is(err, ErrQuoteServer) {
			t.Fatalf("base URL with path %q: want ErrQuoteServer, got %v", suffix, err)
		}
	}
	for _, suffix := range []string{"/", "//", "?", "#"} {
		q := newTestQuoteClient(t, base+suffix)
		if _, err := q.FetchCurrentPrice(context.Background(), "005930"); err != nil {
			t.Fatalf("base URL ending in %q names the same server: %v", suffix, err)
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, line := range v.requests {
		if line != "POST /oauth2/tokenP" && !strings.HasPrefix(line, "GET /uapi/domestic-stock/v1/quotations/") {
			t.Fatalf("unexpected request %s", line)
		}
	}
}

func TestQuoteClientRefusesTheKISPaperServer(t *testing.T) {
	t.Setenv("PARANGSAE_CACHE_DIR", t.TempDir())
	for name, env := range map[string]map[string]string{
		"live set":    {"KIS_LIVE_APP_KEY": "k", "KIS_LIVE_APP_SECRET": "s", "KIS_LIVE_BASE_URL": BaseURLPaper},
		"generic set": {"KIS_APP_KEY": "k", "KIS_APP_SECRET": "s", "KIS_BASE_URL": BaseURLPaper},
		"other form":  {"KIS_LIVE_APP_KEY": "k", "KIS_LIVE_APP_SECRET": "s", "KIS_LIVE_BASE_URL": "https://OpenAPIVTS.koreainvestment.com./"},
	} {
		cfg, err := LoadQuoteConfigFromStore(quoteTestStore(env))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewQuoteClient(cfg); !errors.Is(err, ErrQuoteServer) || !strings.Contains(err.Error(), "paper server") {
			t.Fatalf("%s: want ErrQuoteServer naming the paper server, got %v", name, err)
		}
	}
}

func TestQuoteClientUsesTheRealServerUnlessToldOtherwise(t *testing.T) {
	cfg := quoteTestConfig("")
	cfg.TokenCachePath = t.TempDir() + "/token.json"
	q, err := NewQuoteClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if q.inner.cfg.BaseURL != BaseURLLive || q.inner.minInterval == 0 {
		t.Fatalf("quotes must default to the paced real KIS server, got %s every %s", q.inner.cfg.BaseURL, q.inner.minInterval)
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

func TestQuoteConfigNeedsOneCompleteKeyPairAndNothingElse(t *testing.T) {
	paper := map[string]string{"KIS_PAPER_APP_KEY": "paper-key", "KIS_PAPER_APP_SECRET": "paper-secret", "KIS_PAPER_ACCOUNT_NO": "50123456-01"}
	for name, tc := range map[string]struct {
		env     map[string]string
		wantKey string
	}{
		"live pair without an account":    {map[string]string{"KIS_LIVE_APP_KEY": "live-key", "KIS_LIVE_APP_SECRET": "live-secret"}, "live-key"},
		"live pair, malformed account":    {map[string]string{"KIS_LIVE_APP_KEY": "live-key", "KIS_LIVE_APP_SECRET": "live-secret", "KIS_LIVE_ACCOUNT_NO": "bogus"}, "live-key"},
		"generic pair":                    {map[string]string{"KIS_APP_KEY": "generic-key", "KIS_APP_SECRET": "generic-secret"}, "generic-key"},
		"live pair before generic pair":   {map[string]string{"KIS_LIVE_APP_KEY": "live-key", "KIS_LIVE_APP_SECRET": "live-secret", "KIS_APP_KEY": "generic-key", "KIS_APP_SECRET": "generic-secret"}, "live-key"},
		"paper pair only":                 {nil, ""},
		"pair split between the two sets": {map[string]string{"KIS_LIVE_APP_KEY": "live-key", "KIS_APP_SECRET": "generic-secret"}, ""},
	} {
		env := map[string]string{}
		for _, src := range []map[string]string{paper, tc.env} {
			for k, v := range src {
				env[k] = v
			}
		}
		cfg, err := LoadQuoteConfigFromStore(quoteTestStore(env))
		if tc.wantKey == "" {
			if !errors.Is(err, ErrMissingCreds) {
				t.Fatalf("%s: want ErrMissingCreds, got %v", name, err)
			}
			continue
		}
		if err != nil || cfg.AppKey != tc.wantKey {
			t.Fatalf("%s: key %q, %v; want %q", name, cfg.AppKey, err, tc.wantKey)
		}
	}
}

func TestQuoteConfigNamesTheServerItUsesWhenNoneIsConfigured(t *testing.T) {
	cfg, err := LoadQuoteConfigFromStore(quoteTestStore(map[string]string{"KIS_LIVE_APP_KEY": "live-key", "KIS_LIVE_APP_SECRET": "live-secret"}))
	if err != nil {
		t.Fatal(err)
	}
	if held := cfg.String(); !strings.Contains(held, "BaseURL:"+BaseURLLive+" ") || !strings.Contains(held, "KIS_LIVE_APP_KEY") || strings.Contains(held, "live-key") {
		t.Fatalf("the log form must name the real server and the variables only: %s", held)
	}
}

func TestQuoteConfigRefusesSkippedSecretFilesLikeTheOrderClient(t *testing.T) {
	path := t.TempDir() + "/wide.env"
	if err := os.WriteFile(path, []byte("KIS_LIVE_APP_KEY=k\nKIS_LIVE_APP_SECRET=s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadQuoteConfigFromStore(secrets.LoadFrom([]string{path}, nil)); !errors.Is(err, secrets.ErrInsecurePermissions) {
		t.Fatalf("want ErrInsecurePermissions, got %v", err)
	}
}

func TestQuoteClientDiagnosticsNameTheLiveKeyAndNoAccountVariable(t *testing.T) {
	cfg, err := LoadQuoteConfigFromStore(quoteTestStore(map[string]string{
		"KIS_LIVE_APP_KEY": "live-key", "KIS_LIVE_APP_SECRET": "live-secret", "KIS_LIVE_ACCOUNT_NO": "87654321-01",
	}))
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

func TestSessionQuoteTellsAHaltFromAnUnknownStatus(t *testing.T) {
	v, base := newQuoteVenue(t)
	q := newTestQuoteClient(t, base)
	for status, want := range map[string]struct{ halted, known bool }{"55": {false, true}, "58": {true, true}, "": {false, false}} {
		v.mu.Lock()
		v.price = strings.Replace(quoteVenuePrice, "\"iscd_stat_cls_code\":\"55\"", "\"iscd_stat_cls_code\":\""+status+"\"", 1)
		v.mu.Unlock()
		quote, err := q.FetchSessionQuote(context.Background(), "005930")
		if err != nil {
			t.Fatal(err)
		}
		if halted, err := quote.IsHalted(); halted != want.halted || (err == nil) != want.known {
			t.Fatalf("status %q: halted=%v err=%v, want %+v", status, halted, err, want)
		}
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

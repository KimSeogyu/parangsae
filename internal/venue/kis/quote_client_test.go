package kis

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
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

func testKRXRegistry(t *testing.T, rawURL string) *spec.Registry {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	venues := []spec.VenueSpec{
		{
			VenueID:                     spec.VenueIDKRX,
			ProtocolClass:               spec.OrderBookProtocol,
			SettlementCycle:             spec.SettlementT2,
			DefaultFeeAsset:             spec.AssetKRW,
			AccountBaseCurrency:         spec.AssetKRW,
			MarginCollateralHaircutBps:  map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.BpsZero},
			MarketOrderReserveBufferBps: fixed.MustBps(3000),
			MaxFXStalenessSessions:      2,
			MaxFeedSilence:              "30s",
			MaxMarkJumpBps:              fixed.MustBps(1500),
			ExecutionCalendar:           "KRX",
			RolloverRule:                spec.RolloverRule{Timezone: "Asia/Seoul", Hour: 0, Minute: 0},
			AllowedTIFs:                 []spec.TimeInForce{spec.TIFDay, spec.TIFIOC, spec.TIFFOK},
			RiskFreeRateBpsByCurrency:   map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.MustBps(300)},
			AllowedEndpointsByEnv: map[spec.Env][]spec.EndpointSpec{
				spec.EnvLive: {{Scheme: u.Scheme, Host: u.Host, Path: "/"}},
			},
			ReadOrAuthPostEndpointsByEnv: map[spec.Env][]spec.EndpointSpec{
				spec.EnvLive: {{Scheme: u.Scheme, Host: u.Host, Path: tokenIssuePath}},
			},
		},
	}
	reg, err := spec.NewRegistry(venues, nil, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return reg
}

func loadMarketsRegistry(t *testing.T) *spec.Registry {
	t.Helper()
	reg, err := spec.LoadRegistry(filepath.Join("..", "..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	return reg
}

func quoteTestConfig(reg *spec.Registry, baseURL string) QuoteConfig {
	return QuoteConfig{Registry: reg, BaseURL: baseURL, AppKey: "quote-key", AppSecret: "quote-secret"}
}

func quoteTestStore(env map[string]string) *secrets.Store {
	return secrets.LoadFrom(nil, func(k string) string { return env[k] })
}

func newTestQuoteClient(t *testing.T, baseURL string) *QuoteClient {
	t.Helper()
	q, err := NewQuoteClient(quoteTestConfig(testKRXRegistry(t, baseURL), baseURL))
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func TestQuoteClientExposesOnlyMarketDataMethods(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "quote_client.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var exportedFields []string
	var methods []string
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				ts, ok := sp.(*ast.TypeSpec)
				if !ok || ts.Name.Name != "QuoteClient" {
					continue
				}
				st := ts.Type.(*ast.StructType)
				for _, fld := range st.Fields.List {
					if len(fld.Names) == 0 {
						exportedFields = append(exportedFields, "<embedded>")
						continue
					}
					for _, name := range fld.Names {
						if name.IsExported() {
							exportedFields = append(exportedFields, name.Name)
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil || len(d.Recv.List) == 0 || !d.Name.IsExported() {
				continue
			}
			recvType := d.Recv.List[0].Type
			if star, ok := recvType.(*ast.StarExpr); ok {
				recvType = star.X
			}
			if id, ok := recvType.(*ast.Ident); ok && id.Name == "QuoteClient" {
				methods = append(methods, d.Name.Name)
			}
		}
	}
	if len(exportedFields) != 0 {
		t.Fatalf("QuoteClient must not expose fields, got %v", exportedFields)
	}
	sort.Strings(methods)
	want := []string{"FetchDailyDualOHLCV", "FetchSymbolMeta"}
	if !slices.Equal(methods, want) {
		t.Fatalf("QuoteClient methods = %v, want %v", methods, want)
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
	cfg.Registry = testKRXRegistry(t, base)
	if held := fmt.Sprintf("%+v %#v", cfg, struct{ QuoteConfig }{cfg}); strings.Contains(held, "87654321") || strings.Contains(held, "live-secret") {
		t.Fatalf("the quote configuration shows a secret: %s", held)
	}
	q, err := NewQuoteClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	meta, err := q.FetchSymbolMeta(ctx, "005930")
	if err != nil {
		t.Fatal(err)
	}
	if meta.Board != spec.BoardKOSPI || meta.IsDelisted || meta.StatusCode != "55" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	day := timeline.MakeDate(2024, 7, 10)
	bars, err := q.FetchDailyDualOHLCV(ctx, DualOHLCVRequest{Symbol: "005930", Board: spec.BoardKOSPI, FromDate: day, ToDate: day})
	if err != nil || len(bars) != 1 {
		t.Fatalf("daily bars = %v, %v", bars, err)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.requests) < 4 {
		t.Fatalf("expected token + quote requests, got %v", v.requests)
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

func TestQuoteClientRefusesABaseURLWithAPath(t *testing.T) {
	v, base := newQuoteVenue(t)
	reg := testKRXRegistry(t, base)
	for _, suffix := range []string{"/gw", "/uapi/domestic-stock/v1/trading/order-cash", "/uapi/domestic-stock/v1/trading/order-cash%23", "/%2e%2e", "/.", "?a=1", "#frag"} {
		if _, err := NewQuoteClient(quoteTestConfig(reg, base+suffix)); !errors.Is(err, ErrQuoteServer) {
			t.Fatalf("base URL with suffix %q: want ErrQuoteServer, got %v", suffix, err)
		}
	}
	for _, suffix := range []string{"/", "//", "?", "#"} {
		q, err := NewQuoteClient(quoteTestConfig(reg, base+suffix))
		if err != nil {
			t.Fatalf("base URL ending in %q: %v", suffix, err)
		}
		if _, err := q.FetchSymbolMeta(context.Background(), "005930"); err != nil {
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
	reg := loadMarketsRegistry(t)
	for name, env := range map[string]map[string]string{
		"live set":    {"KIS_LIVE_APP_KEY": "k", "KIS_LIVE_APP_SECRET": "s", "KIS_LIVE_BASE_URL": BaseURLPaper},
		"generic set": {"KIS_APP_KEY": "k", "KIS_APP_SECRET": "s", "KIS_BASE_URL": BaseURLPaper},
		"other form":  {"KIS_LIVE_APP_KEY": "k", "KIS_LIVE_APP_SECRET": "s", "KIS_LIVE_BASE_URL": "https://OpenAPIVTS.koreainvestment.com./"},
	} {
		cfg, err := LoadQuoteConfigFromStore(quoteTestStore(env))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Registry = reg
		if _, err := NewQuoteClient(cfg); !errors.Is(err, ErrQuoteServer) || !strings.Contains(err.Error(), "paper server") {
			t.Fatalf("%s: want ErrQuoteServer naming the paper server, got %v", name, err)
		}
	}
}

func TestQuoteClientUsesTheRealServerUnlessToldOtherwise(t *testing.T) {
	reg := loadMarketsRegistry(t)
	cfg := quoteTestConfig(reg, "")
	cfg.TokenCachePath = t.TempDir() + "/token.json"
	q, err := NewQuoteClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if q.inner.cfg.baseURL != BaseURLLive || q.inner.minInterval == 0 {
		t.Fatalf("quotes must default to the paced real KIS server, got %s every %s", q.inner.cfg.baseURL, q.inner.minInterval)
	}
	keyless := quoteTestConfig(reg, "")
	keyless.AppKey = ""
	if _, err := NewQuoteClient(keyless); !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("missing app key must be refused, got %v", err)
	}
	plain := quoteTestConfig(reg, "http://openapi.example.invalid")
	if _, err := NewQuoteClient(plain); !errors.Is(err, ErrInsecureBaseURL) || !errors.Is(err, venuehttp.ErrInsecureScheme) {
		t.Fatalf("plain http to a remote host must be refused, got %v", err)
	}
	nilReg := quoteTestConfig(nil, "")
	if _, err := NewQuoteClient(nilReg); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("nil registry must be refused, got %v", err)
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
	cfg.Registry = loadMarketsRegistry(t)
	cfg.TokenCachePath = t.TempDir() + "/token.json"
	q, err := NewQuoteClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if q.inner.cfg.appKey != "live-key" {
		t.Fatal("quotes must use the live app key")
	}
	if d := q.inner.diagnostic("FHKST01010100"); strings.Contains(d, "ACCOUNT_NO") || !strings.Contains(d, "KIS_LIVE_APP_KEY") || !strings.Contains(d, "tr_id=FHKST01010100") {
		t.Fatalf("diagnostics must name the live key and no account variable: %s", d)
	}
}

func TestCredentialStatusReportsThreeRequiredAndOneOptionalField(t *testing.T) {
	store := quoteTestStore(map[string]string{
		"KIS_LIVE_APP_KEY":    "secret-live-key",
		"KIS_LIVE_APP_SECRET": "secret-live-secret",
		"KIS_LIVE_PROD_CODE":  "01",
	})
	live := CredentialStatus(store, spec.EnvLive)
	if len(live) != 4 {
		t.Fatalf("CredentialStatus(live) len = %d, want 4: %+v", len(live), live)
	}
	if live[0].Label != "app_key" || !live[0].Present || live[1].Label != "app_secret" || !live[1].Present || live[2].Label != "account_no" || live[2].Present {
		t.Fatalf("unexpected required live statuses: %+v", live)
	}
	if live[3].Label != "prod_code" || !live[3].Present || live[3].MatchedName != "KIS_LIVE_PROD_CODE" {
		t.Fatalf("unexpected optional prod_code status: %+v", live[3])
	}
	paper := CredentialStatus(nil, spec.EnvPaper)
	if len(paper) != 4 || paper[3].Label != "prod_code" || paper[3].Present {
		t.Fatalf("unexpected nil store paper status: %+v", paper)
	}
}

func TestFetchSymbolMetaAndBoardClassification(t *testing.T) {
	v, base := newQuoteVenue(t)
	q := newTestQuoteClient(t, base)
	ctx := context.Background()

	cases := []struct {
		name     string
		body     string
		want     SymbolMeta
		wantErr  bool
		wantCode string
	}{
		{
			name: "kospi",
			body: `{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"유가증권","iscd_stat_cls_code":"55"}}`,
			want: SymbolMeta{Symbol: "005930", Board: spec.BoardKOSPI, StatusCode: "55"},
		},
		{
			name: "kosdaq",
			body: `{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"KOSDAQ","iscd_stat_cls_code":"55"}}`,
			want: SymbolMeta{Symbol: "005930", Board: spec.BoardKOSDAQ, StatusCode: "55"},
		},
		{
			name: "delisted blank market",
			body: `{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"","iscd_stat_cls_code":"58"}}`,
			want: SymbolMeta{Symbol: "005930", Board: "", StatusCode: "58", IsDelisted: true},
		},
		{
			name:    "unsupported etf",
			body:    `{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"ETF","iscd_stat_cls_code":"55"}}`,
			wantErr: true,
		},
		{
			name:    "unknown market",
			body:    `{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"OTHER","iscd_stat_cls_code":"55"}}`,
			wantErr: true,
		},
		{
			name:    "api rejected",
			body:    `{"rt_cd":"1","msg1":"denied quote-key"}`,
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v.mu.Lock()
			v.price = tc.body
			v.mu.Unlock()
			got, err := q.FetchSymbolMeta(ctx, "005930")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error")
				}
				if strings.Contains(err.Error(), "quote-key") {
					t.Fatalf("error leaked secret: %v", err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got=%+v err=%v, want=%+v", got, err, tc.want)
			}
		})
	}
	if _, err := q.FetchSymbolMeta(ctx, "bad"); err == nil {
		t.Fatalf("invalid symbol must be rejected")
	}
}

func TestFetchDailyDualOHLCVPaginationRateLimitAndTokenRefresh(t *testing.T) {
	var tokenCalls atomic.Int32
	var rateLimitedOnce atomic.Bool
	var tokenExpiredOnce atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			n := tokenCalls.Add(1)
			_, _ = fmt.Fprintf(w, `{"access_token":"tok-%d","expires_in":3600}`, n)
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			adj := r.URL.Query().Get("FID_ORG_ADJ_PRC")
			to := r.URL.Query().Get("FID_INPUT_DATE_2")
			if adj == "1" && !rateLimitedOnce.Swap(true) {
				_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00201","msg1":"rate limit"}`))
				return
			}
			if adj == "1" && !tokenExpiredOnce.Swap(true) {
				_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00123","msg1":"expired"}`))
				return
			}
			start := timeline.MakeDate(2024, 1, 2)
			if to == "20240710" {
				var rows []string
				d := timeline.MakeDate(2024, 7, 10)
				for range 100 {
					rows = append(rows, fmt.Sprintf(`{"stck_bsop_date":"%s","stck_oprc":"50000","stck_hgpr":"51000","stck_lwpr":"49000","stck_clpr":"50500","acml_vol":"1000"}`, d.Compact()))
					d = d.AddDays(-1)
				}
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[` + strings.Join(rows, ",") + `]}`))
				return
			}
			var rows []string
			for i := 0; !start.After(timeline.MakeDate(2024, 4, 2)); i++ {
				if i == 0 {
					rows = append(rows, fmt.Sprintf(`{"stck_bsop_date":"%s","stck_oprc":"40000","stck_hgpr":"40000","stck_lwpr":"40000","stck_clpr":"40000","acml_vol":"0"}`, start.Compact()))
				} else {
					rows = append(rows, fmt.Sprintf(`{"stck_bsop_date":"%s","stck_oprc":"50000","stck_hgpr":"51000","stck_lwpr":"49000","stck_clpr":"50500","acml_vol":"1000"}`, start.Compact()))
				}
				start = start.AddDays(1)
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[` + strings.Join(rows, ",") + `]}`))
		}
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "kis_token_live_test.json")
	cfg := quoteTestConfig(testKRXRegistry(t, srv.URL), srv.URL)
	cfg.TokenCachePath = cachePath
	q1, err := NewQuoteClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	q1.inner.rateRetryWait = time.Millisecond
	req := DualOHLCVRequest{
		Symbol:   "005930",
		Board:    spec.BoardKOSPI,
		FromDate: timeline.MakeDate(2024, 1, 3),
		ToDate:   timeline.MakeDate(2024, 7, 10),
	}
	bars, err := q1.FetchDailyDualOHLCV(context.Background(), req)
	if err != nil {
		t.Fatalf("FetchDailyDualOHLCV: %v", err)
	}
	if len(bars) == 0 {
		t.Fatalf("expected bars")
	}
	wantPrev, _ := fixed.Int128FromInt(40000)
	if bars[0].Bar.PrevClose != wantPrev {
		t.Fatalf("first bar PrevClose = %s, want %s", bars[0].Bar.PrevClose, wantPrev)
	}
	if bars[0].Bar.Flags&timeline.FactFlagBarVerifiedRaw == 0 {
		t.Fatalf("expected FactFlagBarVerifiedRaw on traded bar")
	}

	q2, err := NewQuoteClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q2.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{
		Symbol:   "005930",
		Board:    spec.BoardKOSPI,
		FromDate: timeline.MakeDate(2024, 7, 10),
		ToDate:   timeline.MakeDate(2024, 7, 10),
	}); err != nil {
		t.Fatalf("second client with cached token failed: %v", err)
	}
	if tokenCalls.Load() != 2 {
		t.Fatalf("expected 2 token mints (initial + 1 refresh), got %d", tokenCalls.Load())
	}
	if _, err := q1.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Board: spec.BoardPERP}); err == nil {
		t.Fatalf("unsupported board must fail")
	}
}

func TestAdjFactorClassification(t *testing.T) {
	p50000, _ := fixed.Int128FromInt(50000)
	p49000, _ := fixed.Int128FromInt(49000)
	p25000, _ := fixed.Int128FromInt(25000)
	p52000, _ := fixed.Int128FromInt(52000)

	prev := DualDailyBar{Bar: timeline.BarPayload{Close: p50000}, AdjClose: p50000}
	flat := DualDailyBar{Bar: timeline.BarPayload{Close: p50000}, AdjClose: p50000}
	up := DualDailyBar{Bar: timeline.BarPayload{Close: p50000}, AdjClose: p52000}
	down := DualDailyBar{Bar: timeline.BarPayload{Close: p50000}, AdjClose: p25000}
	zero := DualDailyBar{Bar: timeline.BarPayload{Close: p49000}}

	if !prev.HasAdjFactor() || zero.HasAdjFactor() {
		t.Fatalf("HasAdjFactor mismatch")
	}
	if got := ClassifyAdjFactorStep(prev, flat); got != AdjFactorFlat {
		t.Fatalf("flat got %v", got)
	}
	if got := ClassifyAdjFactorStep(prev, up); got != AdjFactorUp {
		t.Fatalf("up got %v", got)
	}
	if got := ClassifyAdjFactorStep(prev, down); got != AdjFactorDown {
		t.Fatalf("down got %v", got)
	}
}

func TestFetchTokenRateLimitAndTransientErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error_code":"EGW00133","error_description":"token limit"}`))
		default:
			http.Redirect(w, r, "/other", http.StatusFound)
		}
	}))
	defer srv.Close()

	q := newTestQuoteClient(t, srv.URL)
	_, err := q.FetchSymbolMeta(context.Background(), "005930")
	if err == nil || !errors.Is(err, ErrAPIRejected) {
		t.Fatalf("expected ErrAPIRejected, got %v", err)
	}
	var te *transientError
	if !errors.As(err, &te) || te.Unwrap() == nil || te.Error() == "" {
		t.Fatalf("EGW00133 token limit must wrap transientError, got %T (%v)", err, err)
	}
	if !isTransientStatus(http.StatusInternalServerError, nil) {
		t.Fatalf("500 must be transient")
	}
}

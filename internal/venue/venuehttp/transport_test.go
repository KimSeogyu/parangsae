package venuehttp_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

func loadTestMarketsRegistry(t *testing.T) *spec.Registry {
	t.Helper()
	reg, err := spec.LoadRegistry(filepath.Join("..", "..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	return reg
}

func makeLoopbackRegistry(t *testing.T, allowed, readRPC []spec.EndpointSpec) *spec.Registry {
	t.Helper()
	venues := []spec.VenueSpec{
		{
			VenueID:                      spec.VenueIDHyperliquid,
			ProtocolClass:                spec.OnChainCLOBProtocol,
			SettlementCycle:              spec.SettlementSingleSlotFinal,
			DefaultFeeAsset:              spec.AssetUSDC,
			AccountBaseCurrency:          spec.AssetUSDC,
			MarginCollateralHaircutBps:   map[spec.AssetID]fixed.Bps{spec.AssetUSDC: fixed.BpsZero},
			MarketOrderReserveBufferBps:  fixed.MustBps(500),
			MaxFXStalenessDuration:       "5m",
			MaxFeedSilence:               "15s",
			MaxMarkJumpBps:               fixed.MustBps(500),
			ExecutionCalendar:            "24x7",
			RolloverRule:                 spec.RolloverRule{Timezone: "UTC", Hour: 0, Minute: 0},
			AllowedTIFs:                  []spec.TimeInForce{spec.TIFGTC, spec.TIFIOC},
			RiskFreeRateBpsByCurrency:    map[spec.AssetID]fixed.Bps{spec.AssetUSDC: fixed.BpsZero},
			AllowedEndpointsByEnv:        map[spec.Env][]spec.EndpointSpec{spec.EnvPaper: allowed},
			ReadOrAuthPostEndpointsByEnv: map[spec.Env][]spec.EndpointSpec{spec.EnvPaper: readRPC},
		},
	}
	reg, err := spec.NewRegistry(venues, nil, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return reg
}

func TestIsLoopbackHostAndURLForLog(t *testing.T) {
	for _, host := range []string{"localhost", "LOCALHOST", " 127.0.0.1 ", "127.0.0.5", "::1", "[::1]"} {
		if !venuehttp.IsLoopbackHost(host) {
			t.Fatalf("expected loopback for %q", host)
		}
	}
	for _, host := range []string{"", "10.0.0.1", "api.binance.com", "localhost.localdomain"} {
		if venuehttp.IsLoopbackHost(host) {
			t.Fatalf("expected non-loopback for %q", host)
		}
	}
	if got := venuehttp.URLForLog("  https://user:secret@api.binance.com/api/v3/ping?apiKey=abc#frag  "); got != "https://api.binance.com/api/v3/ping" {
		t.Fatalf("URLForLog = %q", got)
	}
	if got := venuehttp.URLForLog("https://api.binance.com/ping?"); got != "https://api.binance.com/ping" {
		t.Fatalf("URLForLog force query = %q", got)
	}
	if got := venuehttp.URLForLog("://bad"); got != "[INVALID_URL]" {
		t.Fatalf("URLForLog invalid = %q", got)
	}
}

func TestParseAndRequireAllowedEndpoint(t *testing.T) {
	reg := loadTestMarketsRegistry(t)

	for _, tc := range []struct {
		name  string
		venue spec.VenueID
		env   spec.Env
		raw   string
	}{
		{"binance root empty path", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com"},
		{"binance rest prefix", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com/api/v3/ticker/price"},
		{"binance ws subpath", spec.VenueIDBinance, spec.EnvLive, "wss://stream.binance.com:9443/ws/btcusdt@trade"},
		{"binance ws-api exact", spec.VenueIDBinance, spec.EnvLive, "wss://ws-api.binance.com:443/ws-api/v3"},
		{"krx explicit port", spec.VenueIDKRX, spec.EnvPaper, "https://openapivts.koreainvestment.com:29443/uapi/domestic-stock/v1/quotations/inquire-price"},
		{"hyperliquid case host", spec.VenueIDHyperliquid, spec.EnvPaper, "HTTPS://API.HYPERLIQUID-TESTNET.XYZ/info"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, err := venuehttp.ParseAllowedEndpoint(reg, tc.venue, tc.env, tc.raw)
			if err != nil {
				t.Fatalf("ParseAllowedEndpoint(%q): %v", tc.raw, err)
			}
			if err := venuehttp.RequireAllowedEndpoint(reg, tc.venue, tc.env, u); err != nil {
				t.Fatalf("RequireAllowedEndpoint(%q): %v", tc.raw, err)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		venue spec.VenueID
		env   spec.Env
		raw   string
		want  error
	}{
		{"non-ascii host", spec.VenueIDBinance, spec.EnvLive, "https://api.b\u00fcnance.com/", venuehttp.ErrEndpointHostNotAllowed},
		{"empty label double dot", spec.VenueIDBinance, spec.EnvLive, "https://api..binance.com/", venuehttp.ErrEndpointHostNotAllowed},
		{"empty label trailing dot", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com./", venuehttp.ErrEndpointHostNotAllowed},
		{"trailing colon host", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com:/", venuehttp.ErrEndpointNotAllowed},
		{"userinfo", spec.VenueIDBinance, spec.EnvLive, "https://u:p@api.binance.com/", venuehttp.ErrEndpointNotAllowed},
		{"query", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com/?a=1", venuehttp.ErrEndpointNotAllowed},
		{"force query", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com/?", venuehttp.ErrEndpointNotAllowed},
		{"fragment", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com/#x", venuehttp.ErrEndpointNotAllowed},
		{"escaped path", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com/api/%2fv3", venuehttp.ErrEndpointNotAllowed},
		{"dotdot path", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com/api/../v3", venuehttp.ErrEndpointNotAllowed},
		{"double slash path", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com/api//v3", venuehttp.ErrEndpointNotAllowed},
		{"backslash path", spec.VenueIDBinance, spec.EnvLive, "https://api.binance.com/api\\v3", venuehttp.ErrEndpointNotAllowed},
		{"insecure http remote", spec.VenueIDBinance, spec.EnvLive, "http://api.binance.com/", venuehttp.ErrInsecureScheme},
		{"insecure ws remote", spec.VenueIDBinance, spec.EnvLive, "ws://stream.binance.com:9443/ws", venuehttp.ErrInsecureScheme},
		{"unsupported ftp scheme", spec.VenueIDBinance, spec.EnvLive, "ftp://api.binance.com/", venuehttp.ErrInsecureScheme},
		{"wrong host", spec.VenueIDBinance, spec.EnvLive, "https://evil.example.com/", venuehttp.ErrEndpointHostNotAllowed},
		{"wrong explicit port", spec.VenueIDKRX, spec.EnvPaper, "https://openapivts.koreainvestment.com:9443/", venuehttp.ErrEndpointHostNotAllowed},
		{"ws prefix boundary", spec.VenueIDBinance, spec.EnvLive, "wss://stream.binance.com:9443/ws2", venuehttp.ErrEndpointNotAllowed},
		{"wrong scheme for host", spec.VenueIDHyperliquid, spec.EnvLive, "wss://api.hyperliquid.xyz/", venuehttp.ErrEndpointNotAllowed},
		{"backtest env empty", spec.VenueIDBinance, spec.EnvBacktest, "https://api.binance.com/", venuehttp.ErrEndpointNotAllowed},
		{"unknown venue", spec.VenueID("UNKNOWN"), spec.EnvLive, "https://api.binance.com/", venuehttp.ErrEndpointNotAllowed},
		{"invalid url", spec.VenueIDBinance, spec.EnvLive, "http://[::1", venuehttp.ErrEndpointNotAllowed},
		{"unregistered loopback http", spec.VenueIDBinance, spec.EnvLive, "http://127.0.0.1:8080/", venuehttp.ErrEndpointHostNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := venuehttp.ParseAllowedEndpoint(reg, tc.venue, tc.env, tc.raw); !errors.Is(err, tc.want) {
				t.Fatalf("ParseAllowedEndpoint(%q) err = %v, want %v", tc.raw, err, tc.want)
			}
		})
	}

	if err := venuehttp.RequireAllowedEndpoint(nil, spec.VenueIDBinance, spec.EnvLive, &url.URL{Scheme: "https", Host: "api.binance.com"}); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("nil reg: got %v", err)
	}
	if err := venuehttp.RequireAllowedEndpoint(reg, spec.VenueIDBinance, spec.Env("bad"), &url.URL{Scheme: "https", Host: "api.binance.com"}); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("invalid env: got %v", err)
	}
	if err := venuehttp.RequireAllowedEndpoint(reg, spec.VenueIDBinance, spec.EnvLive, nil); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("nil url: got %v", err)
	}
	if err := venuehttp.RequireAllowedEndpoint(reg, spec.VenueIDBinance, spec.EnvLive, &url.URL{Scheme: "https", Host: "api.binance.com", Path: "/a/b", RawPath: "/a/%62"}); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("rawpath url: got %v", err)
	}
}

func TestLoopbackRegisteredEndpoints(t *testing.T) {
	loopReg := makeLoopbackRegistry(t, []spec.EndpointSpec{
		{Scheme: "http", Host: "127.0.0.1:8080", Path: "/api/"},
		{Scheme: "ws", Host: "localhost:9090", Path: "/ws"},
	}, nil)

	if _, err := venuehttp.ParseAllowedEndpoint(loopReg, spec.VenueIDHyperliquid, spec.EnvPaper, "http://127.0.0.1:8080/api/v1"); err != nil {
		t.Fatalf("registered loopback http failed: %v", err)
	}
	if _, err := venuehttp.ParseAllowedEndpoint(loopReg, spec.VenueIDHyperliquid, spec.EnvPaper, "ws://localhost:9090/ws/stream"); err != nil {
		t.Fatalf("registered loopback ws failed: %v", err)
	}
	if _, err := venuehttp.ParseAllowedEndpoint(loopReg, spec.VenueIDHyperliquid, spec.EnvPaper, "https://127.0.0.1:8080/api/v1"); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("unregistered https on http loopback: got %v", err)
	}
	if _, err := venuehttp.ParseAllowedEndpoint(loopReg, spec.VenueIDHyperliquid, spec.EnvPaper, "http://127.0.0.1:8080/other"); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("wrong path on loopback: got %v", err)
	}
}

func TestPostReadRPC(t *testing.T) {
	var gotMethod, gotPath, gotCT, gotCustom, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotCT = r.Header.Get("Content-Type")
		gotCustom = r.Header.Get("X-Test-Header")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	srvURL, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	reg := makeLoopbackRegistry(t, nil, []spec.EndpointSpec{
		{Scheme: "http", Host: srvURL.Host, Path: "/info"},
		{Scheme: "https", Host: "api.hyperliquid.xyz", Path: "/info"},
		{Scheme: "http", Host: "remote.example.com", Path: "/info"},
		{Scheme: "wss", Host: srvURL.Host, Path: "/ws"},
	})
	ctx := context.Background()
	validEP := spec.EndpointSpec{Scheme: "http", Host: srvURL.Host, Path: "/info"}

	if _, err := venuehttp.PostReadRPC(context.TODO(), nil, venuehttp.ReadRPCRequest{Registry: reg, Venue: spec.VenueIDHyperliquid, Env: spec.EnvPaper, Endpoint: validEP}); err == nil {
		t.Fatalf("expected error for nil client")
	}
	if _, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{Registry: nil, Venue: spec.VenueIDHyperliquid, Env: spec.EnvPaper, Endpoint: validEP}); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("expected ErrEndpointNotAllowed for nil registry, got %v", err)
	}
	if _, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{Registry: reg, Venue: spec.VenueIDKRX, Env: spec.EnvPaper, Endpoint: validEP}); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("expected ErrEndpointNotAllowed for unknown venue, got %v", err)
	}
	if _, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{Registry: reg, Venue: spec.VenueIDHyperliquid, Env: spec.EnvPaper, Endpoint: spec.EndpointSpec{Scheme: "http", Host: srvURL.Host, Path: "/info/sub"}}); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("expected ErrEndpointNotAllowed for non-exact path, got %v", err)
	}
	if _, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{Registry: reg, Venue: spec.VenueIDHyperliquid, Env: spec.EnvLive, Endpoint: spec.EndpointSpec{Scheme: "https", Host: "api.hyperliquid.xyz", Path: "/info"}}); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("expected ErrEndpointNotAllowed for unconfigured env, got %v", err)
	}
	if _, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{Registry: reg, Venue: spec.VenueIDHyperliquid, Env: spec.EnvPaper, Endpoint: spec.EndpointSpec{Scheme: "http", Host: "remote.example.com", Path: "/info"}}); !errors.Is(err, venuehttp.ErrInsecureScheme) {
		t.Fatalf("expected ErrInsecureScheme for non-loopback http, got %v", err)
	}
	if _, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{Registry: reg, Venue: spec.VenueIDHyperliquid, Env: spec.EnvPaper, Endpoint: spec.EndpointSpec{Scheme: "wss", Host: srvURL.Host, Path: "/ws"}}); !errors.Is(err, venuehttp.ErrInsecureScheme) {
		t.Fatalf("expected ErrInsecureScheme for wss read RPC, got %v", err)
	}
	if _, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{Registry: reg, Venue: spec.VenueIDHyperliquid, Env: spec.EnvPaper, Endpoint: spec.EndpointSpec{Scheme: "http", Host: "u@" + srvURL.Host, Path: "/info"}}); !errors.Is(err, venuehttp.ErrEndpointHostNotAllowed) {
		t.Fatalf("expected ErrEndpointHostNotAllowed for userinfo in host, got %v", err)
	}
	if _, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{Registry: reg, Venue: spec.VenueIDHyperliquid, Env: spec.EnvPaper, Endpoint: spec.EndpointSpec{Scheme: "http", Host: srvURL.Host, Path: "info"}}); !errors.Is(err, venuehttp.ErrEndpointNotAllowed) {
		t.Fatalf("expected ErrEndpointNotAllowed for relative path, got %v", err)
	}

	headers := http.Header{"X-Test-Header": []string{"val1"}}
	resp, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{
		Registry: reg,
		Venue:    spec.VenueIDHyperliquid,
		Env:      spec.EnvPaper,
		Endpoint: validEP,
		Headers:  headers,
		Body:     []byte(`{"type":"meta"}`),
	})
	if err != nil {
		t.Fatalf("PostReadRPC: %v", err)
	}
	_ = resp.Body.Close()
	if gotMethod != http.MethodPost || gotPath != "/info" || gotCT != "application/json; charset=utf-8" || gotCustom != "val1" || gotBody != `{"type":"meta"}` {
		t.Fatalf("unexpected RPC request: method=%s path=%s ct=%s custom=%s body=%s", gotMethod, gotPath, gotCT, gotCustom, gotBody)
	}

	customCTHeaders := http.Header{"Content-Type": []string{"application/json"}}
	resp2, err := venuehttp.PostReadRPC(ctx, srv.Client(), venuehttp.ReadRPCRequest{
		Registry: reg,
		Venue:    spec.VenueIDHyperliquid,
		Env:      spec.EnvPaper,
		Endpoint: validEP,
		Headers:  customCTHeaders,
		Body:     []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("PostReadRPC custom CT: %v", err)
	}
	_ = resp2.Body.Close()
	if gotCT != "application/json" {
		t.Fatalf("expected caller Content-Type override, got %q", gotCT)
	}
}

func TestReadBoundedAndRefuseRedirects(t *testing.T) {
	tooLarge, broken := errors.New("too large"), errors.New("broken")
	if b, err := venuehttp.ReadBounded(nil, 5, tooLarge); b != nil || err == nil {
		t.Fatalf("nil reader: got %q, %v", b, err)
	}
	if b, err := venuehttp.ReadBounded(strings.NewReader("1"), -1, tooLarge); b != nil || !errors.Is(err, tooLarge) {
		t.Fatalf("negative limit: got %q, %v", b, err)
	}
	if b, err := venuehttp.ReadBounded(strings.NewReader("12345"), 5, tooLarge); err != nil || string(b) != "12345" {
		t.Fatalf("a body at the limit: got %q, %v", b, err)
	}
	if b, err := venuehttp.ReadBounded(strings.NewReader("123456"), 5, tooLarge); b != nil || !errors.Is(err, tooLarge) {
		t.Fatalf("a body over the limit: got %q, %v", b, err)
	}
	if b, err := venuehttp.ReadBounded(io.MultiReader(strings.NewReader("12"), iotest.ErrReader(broken)), 5, tooLarge); b != nil || !errors.Is(err, broken) || errors.Is(err, tooLarge) {
		t.Fatalf("a broken body: got %q, %v", b, err)
	}

	rejected := errors.New("redirect rejected")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer srv.Close()
	client := srv.Client()
	client.CheckRedirect = venuehttp.RefuseRedirects(rejected)
	resp, err := client.Get(srv.URL + "/start")
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, rejected) {
		t.Fatalf("expected redirect error wrapping %v, got %v", rejected, err)
	}
}

type closeRecorder struct {
	io.Reader
	closed bool
}

func (c *closeRecorder) Close() error {
	c.closed = true
	return nil
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestQuoteOnlyTransport(t *testing.T) {
	refused := errors.New("refused")
	reached := errors.New("reached the network")
	transport := venuehttp.QuoteOnlyTransport{
		Next:    roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, reached }),
		Server:  &url.URL{Scheme: "https", Host: "venue.test"},
		Allows:  func(method, path string) bool { return method == http.MethodGet && strings.HasPrefix(path, "/quotes/") },
		Refused: refused,
	}

	if resp, err := transport.RoundTrip(nil); resp != nil || !errors.Is(err, refused) {
		t.Fatalf("nil req: got %v", err)
	}

	body := &closeRecorder{Reader: strings.NewReader("order")}
	req, err := http.NewRequest(http.MethodPost, "https://venue.test/order", body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, refused) || !body.closed {
		t.Fatalf("err=%v closed=%v", err, body.closed)
	}

	for _, tc := range []struct {
		name, rawURL, hostHeader string
		want                     error
	}{
		{"allowed path", "https://venue.test/quotes/AAPL", "venue.test", reached},
		{"allowed path without a Host header", "https://venue.test/quotes/AAPL", "", reached},
		{"another server without a Host header", "https://other.test/quotes/AAPL", "", refused},
		{"another server behind the venue Host header", "https://other.test/quotes/AAPL", "venue.test", refused},
		{"another Host header", "https://venue.test/quotes/AAPL", "other.test", refused},
		{"userinfo in URL", "https://user@venue.test/quotes/AAPL", "venue.test", refused},
		{"escaped slash in an allowed path", "https://venue.test/quotes/a%2Fb", "venue.test", refused},
		{"dotdot in path", "https://venue.test/quotes/../quotes/AAPL", "venue.test", refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, tc.rawURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = tc.hostHeader
			resp, err := transport.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

package binance

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

func testStore(env map[string]string) *secrets.Store {
	return secrets.LoadFrom(nil, func(k string) string { return env[k] })
}

func generateTestEd25519Keys(t *testing.T) (ed25519.PublicKey, string, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	b64Seed := base64.StdEncoding.EncodeToString(priv.Seed())
	return pub, string(pemBytes), b64Seed
}

func TestLoadConfigFromStoreHMACAndOverrides(t *testing.T) {
	store := testStore(map[string]string{
		"BINANCE_API_KEY":       "key-hmac-123",
		"BINANCE_API_SECRET":    "sec-hmac-456",
		"BINANCE_BASE_URL":      "https://spot.mock.local",
		"BINANCE_FAPI_BASE_URL": "https://perp.mock.local",
		"BINANCE_WS_URL":        "wss://ws.mock.local/ws",
	})
	spotCfg, err := LoadConfigFromStore(store, execution.ModeLive, VenueSpot)
	if err != nil {
		t.Fatal(err)
	}
	if spotCfg.BaseURL != "https://spot.mock.local" || spotCfg.WSURL != "wss://ws.mock.local/ws" {
		t.Fatalf("unexpected spot urls: %+v", spotCfg)
	}
	perpCfg, err := LoadConfigFromStore(store, execution.ModePaper, VenuePerp)
	if err != nil {
		t.Fatal(err)
	}
	if perpCfg.BaseURL != "https://perp.mock.local" {
		t.Fatalf("unexpected perp url: %s", perpCfg.BaseURL)
	}
	statuses := CredentialStatus(store)
	if len(statuses) != 2 || !statuses[0].Present || !statuses[1].Present {
		t.Fatalf("unexpected credential status: %+v", statuses)
	}
}

func TestLoadConfigFromStoreMissingAndInsecurePermissions(t *testing.T) {
	if _, err := LoadConfigFromStore(testStore(nil), execution.ModePaper, VenueSpot); !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("want ErrMissingCreds, got %v", err)
	}
	path := t.TempDir() + "/secrets.env"
	if err := os.WriteFile(path, []byte("BINANCE_API_KEY=k\nBINANCE_API_SECRET=s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	badStore := secrets.LoadFrom([]string{path}, nil)
	if _, err := LoadConfigFromStore(badStore, execution.ModePaper, VenueSpot); !errors.Is(err, secrets.ErrInsecurePermissions) {
		t.Fatalf("want ErrInsecurePermissions, got %v", err)
	}
	if _, err := LoadQuoteConfigFromStore(badStore, VenueSpot); !errors.Is(err, secrets.ErrInsecurePermissions) {
		t.Fatalf("quote config must reject insecure file permissions, got %v", err)
	}
}

func TestEd25519SigningAndVerification(t *testing.T) {
	pub, pemKey, seedB64 := generateTestEd25519Keys(t)
	for _, keyMat := range []string{pemKey, seedB64} {
		var verified atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v3/account" {
				q := r.URL.Query()
				sigB64 := q.Get("signature")
				sig, err := base64.StdEncoding.DecodeString(sigB64)
				if err != nil {
					t.Errorf("decode sig: %v", err)
				}
				q.Del("signature")
				payload := q.Encode()
				verified.Store(ed25519.Verify(pub, []byte(payload), sig))
				_, _ = w.Write([]byte(`{"balances":[{"asset":"USDT","free":"100","locked":"0"}]}`))
				return
			}
			_, _ = w.Write([]byte(`[]`))
		}))
		store := testStore(map[string]string{
			"BINANCE_API_KEY":             "ed-api-key",
			"BINANCE_ED25519_PRIVATE_KEY": keyMat,
			"BINANCE_BASE_URL":            srv.URL,
		})
		cfg, err := LoadConfigFromStore(store, execution.ModePaper, VenueSpot)
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		c, err := NewClient(cfg)
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		if _, err := c.FetchAccountState(context.Background()); err != nil {
			srv.Close()
			t.Fatal(err)
		}
		srv.Close()
		if !verified.Load() {
			t.Fatalf("ed25519 signature did not verify")
		}
	}
}

func TestSecretScrubbingAndConfigRedaction(t *testing.T) {
	cfg := Config{
		Mode:       execution.ModeLive,
		Venue:      VenueSpot,
		BaseURL:    "https://api.binance.com",
		APIKey:     "my-super-api-key-999",
		APISecret:  "my-super-api-secret-888",
		provenance: credentialProvenance{source: "env", apiKeyName: "BINANCE_API_KEY", authScheme: "hmac_sha256", authSecretKey: "BINANCE_API_SECRET"},
	}
	rendered := fmt.Sprintf("%s %v %#v", cfg.String(), cfg, cfg)
	for _, secret := range []string{cfg.APIKey, cfg.APISecret} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("Config leaked secret %q in %s", secret, rendered)
		}
	}
	qCfg := QuoteConfig{Venue: VenuePerp, BaseURL: "https://fapi.binance.com", APIKey: "my-super-api-key-999"}
	qRendered := fmt.Sprintf("%s %v %#v", qCfg.String(), qCfg, qCfg)
	if strings.Contains(qRendered, qCfg.APIKey) {
		t.Fatalf("QuoteConfig leaked APIKey in %s", qRendered)
	}

	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	res := httpResult{
		statusCode: http.StatusBadRequest,
		sig:        "sig-deadbeef",
		body:       []byte(`{"code":-2015,"msg":"bad my-super-api-key-999 secret=my-super-api-secret-888 signature=sig-deadbeef"}`),
	}
	apiErr := c.apiError("test_op", res).Error()
	for _, leaked := range []string{"my-super-api-key-999", "my-super-api-secret-888", "sig-deadbeef"} {
		if strings.Contains(apiErr, leaked) {
			t.Fatalf("apiError leaked %q: %s", leaked, apiErr)
		}
	}
	rawURLErr := &url.Error{
		Op:  "Get",
		URL: "https://api.binance.com/api/v3/order?symbol=BTCUSDT&signature=sig-deadbeef&apiKey=my-super-api-key-999",
		Err: errors.New("dial error with my-super-api-secret-888"),
	}
	scrubbed := c.scrubErr(rawURLErr, "sig-deadbeef").Error()
	for _, leaked := range []string{"my-super-api-key-999", "my-super-api-secret-888", "sig-deadbeef"} {
		if strings.Contains(scrubbed, leaked) {
			t.Fatalf("scrubErr leaked %q: %s", leaked, scrubbed)
		}
	}
}

func TestSyncTimeAndTimestampSkewRetry(t *testing.T) {
	var accountCalls atomic.Int32
	fixedNow := time.UnixMilli(1700000000000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/time":
			_, _ = w.Write([]byte(`{"serverTime":1700000010000}`))
		case "/api/v3/account":
			n := accountCalls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":-1021,"msg":"Timestamp for this request was 1000ms ahead of the server's time."}`))
				return
			}
			_, _ = w.Write([]byte(`{"balances":[{"asset":"USDT","free":"250","locked":"0"}]}`))
		case "/api/v3/openOrders":
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		Venue:     VenueSpot,
		BaseURL:   srv.URL,
		APIKey:    "k",
		APISecret: "s",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.SetNowFn(func() time.Time { return fixedNow })
	state, err := c.FetchAccountState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if state.Cash.Ticks() != 250*100_000_000 {
		t.Fatalf("unexpected cash ticks: %d", state.Cash.Ticks())
	}
	if c.timeOffsetMs.Load() != 10000 {
		t.Fatalf("expected offset 10000ms, got %d", c.timeOffsetMs.Load())
	}
}

func TestLiveModeRejectsNonLoopbackHTTP(t *testing.T) {
	_, err := NewClient(Config{
		Mode:      execution.ModeLive,
		Venue:     VenueSpot,
		BaseURL:   "http://api.example.invalid",
		APIKey:    "k",
		APISecret: "s",
	})
	if !errors.Is(err, ErrInsecureBaseURL) {
		t.Fatalf("want ErrInsecureBaseURL, got %v", err)
	}
}

package kis

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

func TestKISDualRawAdjOHLCVDirectLiveTrIDAndGuardedPaperDispatch(t *testing.T) {
	var mu sync.Mutex
	var seenOrderTrIDs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-1","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			if r.Header.Get("custtype") != "P" {
				t.Errorf("expected custtype=P header, got %q", r.Header.Get("custtype"))
			}
			if r.URL.Query().Get("FID_ORG_ADJ_PRC") == "1" {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"30000","stck_hgpr":"30500","stck_lwpr":"29900","stck_clpr":"30200","acml_vol":"120000"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"28000","stck_hgpr":"28500","stck_lwpr":"27900","stck_clpr":"28200","acml_vol":"120000"}]}`))
			}
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[],"output2":[{"dnca_tot_amt":"10000000"}]}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			mu.Lock()
			seenOrderTrIDs = append(seenOrderTrIDs, r.Header.Get("tr_id"))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"ODNO":"00012345"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	if err := (execution.LiveSafetyFlags{Mode: execution.ModeLive}).Validate(); !errors.Is(err, execution.ErrLiveDisabled) {
		t.Fatalf("expected ModeLive Validate to return ErrLiveDisabled, got %v", err)
	}

	liveClient, err := NewClient(Config{
		Mode:      execution.ModeLive,
		BaseURL:   srv.URL,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	bars, err := liveClient.FetchDailyDualOHLCV(
		context.Background(),
		"000880",
		instrument.MarketKRXKOSPI,
		timeline.MakeDate(2024, time.July, 1),
		timeline.MakeDate(2024, time.July, 15),
	)
	if err != nil || len(bars) != 1 {
		t.Fatalf("dual OHLCV failed: len=%d err=%v", len(bars), err)
	}
	if !bars[0].VerifiedRaw || bars[0].RawClose.Ticks() != 30_200*fixed.Scale || bars[0].AdjClose.Ticks() != 28_200*fixed.Scale {
		t.Fatalf("dual raw/adj mismatch: %+v", bars[0])
	}

	p, _ := fixed.PriceFromInt(30_200)
	q, _ := fixed.QtyFromInt(10)
	directRep, err := liveClient.SubmitOrder(execution.OrderRequest{
		ClientOrderID: "kis-live-direct-1",
		Symbol:        "000880",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           q,
		ExpectedPrice: p,
	})
	if err != nil || directRep.BrokerOrderID != "00012345" {
		t.Fatalf("direct live SubmitOrder failed: %+v err=%v", directRep, err)
	}

	maxOrd, _ := fixed.NotionalFromInt(5_000_000)
	maxLoss, _ := fixed.NotionalFromInt(500_000)
	wal, _ := execution.OpenWAL(filepath.Join(t.TempDir(), "kis.wal.jsonl"))
	if _, err := execution.NewGuardedExecutor(liveClient, execution.LiveSafetyFlags{
		Mode:                execution.ModeLive,
		ConfirmLive:         true,
		MaxOrderKRW:         maxOrd,
		MaxDailyLossKRW:     maxLoss,
		ProvenReceiptSHA256: "verified-receipt",
	}, wal); !errors.Is(err, execution.ErrLiveDisabled) {
		t.Fatalf("expected NewGuardedExecutor ModeLive to fail with ErrLiveDisabled, got %v", err)
	}

	paperClient, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   srv.URL,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	local := ledger.New(initCash, ledger.AccountingFIFO)
	guard, err := execution.NewGuardedExecutor(paperClient, execution.LiveSafetyFlags{
		Mode:        execution.ModePaper,
		MaxOrderKRW: maxOrd,
	}, wal)
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Reconcile(local, 0); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	rep, err := guard.Dispatch(execution.OrderRequest{
		ClientOrderID: "kis-paper-1",
		Symbol:        "000880",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           q,
		ExpectedPrice: p,
	})
	if err != nil || rep.BrokerOrderID != "00012345" {
		t.Fatalf("paper dispatch failed: %+v err=%v", rep, err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenOrderTrIDs) != 2 || seenOrderTrIDs[0] != "TTTC0802U" || seenOrderTrIDs[1] != "VTTC0802U" {
		t.Fatalf("expected [TTTC0802U VTTC0802U] tr_id headers, got %v", seenOrderTrIDs)
	}
}

func TestLoadConfigFromStoreAndNoLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	legacyPath := filepath.Join(dir, ".config", "parangsae", "kis.json")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(`{"AppKey":"legacy-k","AppSecret":"legacy-s","AccountNo":"99999999"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	envPath := filepath.Join(dir, "secrets.env")
	content := strings.Join([]string{
		"export KIS_PAPER_APP_KEY=\"paper-key-secret\"",
		"KIS_PAPER_APP_SECRET=paper-sec-secret",
		"KIS_PAPER_ACCOUNT_NO=12345678-02",
	}, "\n")
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	store := secrets.LoadFrom([]string{envPath}, nil)
	cfg, err := LoadConfigFromStore(store, execution.ModePaper)
	if err != nil {
		t.Fatalf("LoadConfigFromStore paper failed: %v", err)
	}
	if cfg.AppKey != "paper-key-secret" || cfg.AppSecret != "paper-sec-secret" || cfg.AccountNo != "12345678" || cfg.ProdCode != "02" || cfg.BaseURL != BaseURLPaper {
		t.Fatalf("unexpected paper cfg: %+v", cfg)
	}

	emptyStore := secrets.LoadFrom([]string{filepath.Join(dir, "missing.env")}, func(string) string { return "" })
	_, err = LoadConfigFromStore(emptyStore, execution.ModeLive)
	if !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("expected ErrMissingCreds with legacy kis.json ignored, got %v", err)
	}
	if !strings.Contains(err.Error(), "KIS_LIVE_APP_KEY") || strings.Contains(err.Error(), "paper-key-secret") {
		t.Fatalf("unexpected missing error diagnostic: %v", err)
	}

	widePath := filepath.Join(dir, "wide.env")
	if err := os.WriteFile(widePath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(widePath, 0o644); err != nil {
		t.Fatal(err)
	}
	wideStore := secrets.LoadFrom([]string{widePath}, nil)
	if _, err := LoadConfigFromStore(wideStore, execution.ModePaper); !errors.Is(err, ErrMissingCreds) || !strings.Contains(err.Error(), secrets.ErrInsecurePermissions.Error()) {
		t.Fatalf("expected wide 0644 env to fail LoadConfigFromStore with ErrMissingCreds + insecure permissions, got %v", err)
	}

	cacheOverride := filepath.Join(dir, "token-cache")
	t.Setenv("PARANGSAE_CACHE_DIR", cacheOverride)
	canonClient, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   BaseURLPaper,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(canonClient.cfg.TokenCachePath) != filepath.Clean(cacheOverride) {
		t.Fatalf("expected TokenCachePath under %s, got %s", cacheOverride, canonClient.cfg.TokenCachePath)
	}

	status := CredentialStatus(store, execution.ModePaper)
	if len(status) != 3 || !status[0].Present || !status[1].Present || !status[2].Present {
		t.Fatalf("unexpected credential status: %+v", status)
	}
}

func TestTokenDiskCacheReusedAcrossClients(t *testing.T) {
	tokenHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			tokenHits++
			_, _ = w.Write([]byte(`{"access_token":"tok-cached","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			if r.Header.Get("authorization") != "Bearer tok-cached" || r.Header.Get("custtype") != "P" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[],"output2":[{"dnca_tot_amt":"1000000"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "kis_token.json")
	cfg := Config{
		Mode:           execution.ModePaper,
		BaseURL:        srv.URL,
		AppKey:         "k",
		AppSecret:      "s",
		AccountNo:      "12345678",
		TokenCachePath: cachePath,
	}
	c1, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c1.FetchAccountState(); err != nil {
		t.Fatalf("first client failed: %v", err)
	}
	c2, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.FetchAccountState(); err != nil {
		t.Fatalf("second client failed: %v", err)
	}
	if tokenHits != 1 {
		t.Fatalf("expected 1 token mint across 2 clients, got %d", tokenHits)
	}
}

func TestParseAPIErrorExtractsSafeCodeAndMessage(t *testing.T) {
	err := parseAPIError("token", http.StatusForbidden, []byte(`{"error_code":"EGW00133","error_description":"1분당 1회","access_token":"LEAK"}`))
	msg := err.Error()
	if !strings.Contains(msg, "status=403") || !strings.Contains(msg, "code=EGW00133") || !strings.Contains(msg, "1분당 1회") {
		t.Fatalf("unexpected error format: %s", msg)
	}
	if strings.Contains(msg, "LEAK") {
		t.Fatalf("token leaked in error: %s", msg)
	}
	err2 := parseAPIError("chart", http.StatusInternalServerError, []byte(`{"rt_cd":"1","msg_cd":"OPSQ2001","msg1":"ERROR"}`))
	if !strings.Contains(err2.Error(), "code=OPSQ2001") || !strings.Contains(err2.Error(), "msg=ERROR") {
		t.Fatalf("unexpected chart error format: %v", err2)
	}
}

func TestReadOnlyRetriesOnEGW00201RateLimit(t *testing.T) {
	chartHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-rl","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			chartHits++
			if chartHits == 2 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00201","msg1":"초당 거래건수를 초과하였습니다."}`))
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20241230","stck_oprc":"53300","stck_hgpr":"54000","stck_lwpr":"53000","stck_clpr":"53200","acml_vol":"12624702"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   srv.URL,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	bars, err := c.FetchDailyDualOHLCV(
		context.Background(),
		"005930",
		instrument.MarketKRXKOSPI,
		timeline.MakeDate(2024, time.December, 20),
		timeline.MakeDate(2024, time.December, 30),
	)
	if err != nil || len(bars) != 1 || !bars[0].VerifiedRaw {
		t.Fatalf("expected retry success with 1 VerifiedRaw bar, got len=%d bars=%+v err=%v", len(bars), bars, err)
	}
	if chartHits != 3 {
		t.Fatalf("expected 3 chart calls (raw + rate-limited adj + retried adj), got %d", chartHits)
	}
}

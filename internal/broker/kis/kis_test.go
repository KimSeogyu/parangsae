package kis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	if err := (execution.LiveSafetyFlags{Mode: execution.ModeLive}).Validate(); !errors.Is(err, execution.ErrUnsafeLiveFlags) {
		t.Fatalf("expected bare ModeLive Validate to return ErrUnsafeLiveFlags, got %v", err)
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
	directRep, err := liveClient.SubmitOrder(context.Background(), execution.OrderRequest{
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
	defer func() { _ = wal.Close() }()
	if _, err := execution.NewGuardedExecutor(liveClient, execution.LiveSafetyFlags{
		Mode:            execution.ModeLive,
		ConfirmLive:     true,
		MaxOrderKRW:     maxOrd,
		MaxDailyLossKRW: maxLoss,
		StrategyName:    "kr_tender_exchange_v1",
	}, wal); !errors.Is(err, execution.ErrUnsafeLiveFlags) {
		t.Fatalf("expected NewGuardedExecutor ModeLive without verified receipt to fail with ErrUnsafeLiveFlags, got %v", err)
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
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	rep, err := guard.Dispatch(context.Background(), local, execution.OrderRequest{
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
	if _, err := c1.FetchAccountState(context.Background()); err != nil {
		t.Fatalf("first client failed: %v", err)
	}
	c2, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.FetchAccountState(context.Background()); err != nil {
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

func TestFetchDailyDualOHLCV260Bar3PageBackwardPaginationAndPrevCloseSeed(t *testing.T) {
	var allDates []timeline.Date
	cur := timeline.MakeDate(2023, time.June, 1)
	for len(allDates) < 265 {
		if instrument.IsKRXTradingDay(cur) {
			allDates = append(allDates, cur)
		}
		cur = cur.AddDays(1)
	}
	fromDate := allDates[5]
	toDate := allDates[264]

	type rowJSON struct {
		StckBsopDate string `json:"stck_bsop_date"`
		StckOprc     string `json:"stck_oprc"`
		StckHgpr     string `json:"stck_hgpr"`
		StckLwpr     string `json:"stck_lwpr"`
		StckClpr     string `json:"stck_clpr"`
		AcmlVol      string `json:"acml_vol"`
	}

	rawHits := 0
	adjHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-page","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			d1, err1 := timeline.ParseDate(r.URL.Query().Get("FID_INPUT_DATE_1"))
			d2, err2 := timeline.ParseDate(r.URL.Query().Get("FID_INPUT_DATE_2"))
			if err1 != nil || err2 != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			adjFlag := r.URL.Query().Get("FID_ORG_ADJ_PRC")
			if adjFlag == "1" {
				rawHits++
			} else {
				adjHits++
			}
			var outRows []rowJSON
			for i := len(allDates) - 1; i >= 0 && len(outRows) < 100; i-- {
				dt := allDates[i]
				if dt.Before(d1) || dt.After(d2) {
					continue
				}
				base := int64(100_000 + i*100)
				if adjFlag == "0" {
					base -= 2_000
				}
				outRows = append(outRows, rowJSON{
					StckBsopDate: dt.Compact(),
					StckOprc:     fmt.Sprintf("%d", base),
					StckHgpr:     fmt.Sprintf("%d", base+500),
					StckLwpr:     fmt.Sprintf("%d", base-300),
					StckClpr:     fmt.Sprintf("%d", base+200),
					AcmlVol:      "50000",
				})
			}
			outRows = append(outRows, rowJSON{})
			payload, _ := json.Marshal(map[string]any{
				"rt_cd":   "0",
				"output2": outRows,
			})
			_, _ = w.Write(payload)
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
	bars, err := c.FetchDailyDualOHLCV(context.Background(), "247540", instrument.MarketKRXKOSDAQ, fromDate, toDate)
	if err != nil {
		t.Fatalf("FetchDailyDualOHLCV 260-bar pagination failed: %v", err)
	}
	if rawHits != 3 || adjHits != 3 {
		t.Fatalf("expected 3 raw + 3 adj pages (100+100+65), got raw=%d adj=%d", rawHits, adjHits)
	}
	if len(bars) != 260 {
		t.Fatalf("expected 260 bars in [fromDate, toDate], got %d", len(bars))
	}
	if bars[0].Date != fromDate || bars[len(bars)-1].Date != toDate {
		t.Fatalf("unexpected bar boundary dates: %s..%s want %s..%s", bars[0].Date.ISO(), bars[len(bars)-1].Date.ISO(), fromDate.ISO(), toDate.ISO())
	}
	wantSeedPrev := int64(100_000+4*100+200) * fixed.Scale
	if bars[0].PrevClose.Ticks() != wantSeedPrev {
		t.Fatalf("Day-1 PrevClose not seeded from fromDate-1 trading day: got %d want %d", bars[0].PrevClose.Ticks(), wantSeedPrev)
	}
	for i, b := range bars {
		if b.Market != instrument.MarketKRXKOSDAQ {
			t.Fatalf("bar %d market=%v want MarketKRXKOSDAQ", i, b.Market)
		}
		if !b.VerifiedRaw {
			t.Fatalf("bar %d expected VerifiedRaw=true", i)
		}
		if i > 0 {
			if !b.Date.After(bars[i-1].Date) {
				t.Fatalf("bars not strictly ascending at %d: %s <= %s", i, b.Date.ISO(), bars[i-1].Date.ISO())
			}
			if b.PrevClose != bars[i-1].RawClose {
				t.Fatalf("bar %d PrevClose=%d want %d", i, b.PrevClose.Ticks(), bars[i-1].RawClose.Ticks())
			}
		}
	}
}

func TestFetchDailyDualOHLCVValidationMalformedRowAndStalledCursor(t *testing.T) {
	mode := "malformed_high"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-err","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			switch mode {
			case "malformed_high":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"30000","stck_hgpr":"-5","stck_lwpr":"29900","stck_clpr":"30200","acml_vol":"120000"}]}`))
			case "invalid_ohlc":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"30000","stck_hgpr":"29500","stck_lwpr":"29900","stck_clpr":"30200","acml_vol":"120000"}]}`))
			case "conflicting_dup":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"30000","stck_hgpr":"30500","stck_lwpr":"29900","stck_clpr":"30200","acml_vol":"120000"},{"stck_bsop_date":"20240710","stck_oprc":"30000","stck_hgpr":"30500","stck_lwpr":"29900","stck_clpr":"30100","acml_vol":"120000"}]}`))
			case "stalled":
				type rowJSON struct {
					StckBsopDate string `json:"stck_bsop_date"`
					StckOprc     string `json:"stck_oprc"`
					StckHgpr     string `json:"stck_hgpr"`
					StckLwpr     string `json:"stck_lwpr"`
					StckClpr     string `json:"stck_clpr"`
					AcmlVol      string `json:"acml_vol"`
				}
				rows := make([]rowJSON, 100)
				for i := range rows {
					rows[i] = rowJSON{
						StckBsopDate: "20240715",
						StckOprc:     "10000",
						StckHgpr:     "10100",
						StckLwpr:     "9900",
						StckClpr:     "10000",
						AcmlVol:      "1000",
					}
				}
				b, _ := json.Marshal(map[string]any{"rt_cd": "0", "output2": rows})
				_, _ = w.Write(b)
			}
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
	d1 := timeline.MakeDate(2024, time.July, 1)
	d2 := timeline.MakeDate(2024, time.July, 15)

	if _, err := c.FetchDailyDualOHLCV(context.Background(), "00593a", instrument.MarketKRXKOSPI, d1, d2); err == nil {
		t.Fatal("expected lowercase symbol to fail validation")
	}
	if _, err := c.FetchDailyDualOHLCV(context.Background(), "005930", instrument.MarketUS, d1, d2); err == nil {
		t.Fatal("expected non-KRX market to fail validation")
	}
	if _, err := c.FetchDailyDualOHLCV(context.Background(), "005930", instrument.MarketKRXKOSPI, d2, d1); err == nil {
		t.Fatal("expected inverted date range to fail validation")
	}

	if _, err := c.FetchDailyDualOHLCV(context.Background(), "005930", instrument.MarketKRXKOSPI, d1, d2); err == nil {
		t.Fatal("expected negative high price row to fail strictly")
	}
	mode = "invalid_ohlc"
	if _, err := c.FetchDailyDualOHLCV(context.Background(), "005930", instrument.MarketKRXKOSPI, d1, d2); err == nil || !strings.Contains(err.Error(), "invalid OHLC bounds") {
		t.Fatalf("expected invalid OHLC bounds error, got %v", err)
	}
	mode = "conflicting_dup"
	if _, err := c.FetchDailyDualOHLCV(context.Background(), "005930", instrument.MarketKRXKOSPI, d1, d2); err == nil || !strings.Contains(err.Error(), "conflicting duplicate") {
		t.Fatalf("expected conflicting duplicate error, got %v", err)
	}
	mode = "stalled"
	if _, err := c.FetchDailyDualOHLCV(context.Background(), "005930", instrument.MarketKRXKOSPI, d1, d2); err == nil || !strings.Contains(err.Error(), "pagination stalled") {
		t.Fatalf("expected stalled pagination error, got %v", err)
	}
}

func TestFetchSymbolMetaAndReadBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-meta","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			if r.Header.Get("tr_id") != "FHKST01010100" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch r.URL.Query().Get("FID_INPUT_ISCD") {
			case "005930":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"KOSPI200","iscd_stat_cls_code":"55"}}`))
			case "247540":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"코스닥","iscd_stat_cls_code":"00"}}`))
			case "012340":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"유가증권","iscd_stat_cls_code":"58"}}`))
			case "999990":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"코넥스","iscd_stat_cls_code":"00"}}`))
			default:
				_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"ETN","iscd_stat_cls_code":"00"}}`))
			}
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

	m1, err := c.FetchSymbolMeta(context.Background(), "005930")
	if err != nil || m1.Market != instrument.MarketKRXKOSPI || m1.IsDelisted || m1.StatusCode != "55" {
		t.Fatalf("unexpected 005930 meta: %+v err=%v", m1, err)
	}
	m2, err := c.FetchSymbolMeta(context.Background(), "247540")
	if err != nil || m2.Market != instrument.MarketKRXKOSDAQ || m2.IsDelisted {
		t.Fatalf("unexpected 247540 meta: %+v err=%v", m2, err)
	}
	m3, err := c.FetchSymbolMeta(context.Background(), "012340")
	if err != nil || m3.Market != instrument.MarketKRXKOSPI || !m3.IsDelisted || m3.StatusCode != "58" {
		t.Fatalf("unexpected delisted 012340 meta: %+v err=%v", m3, err)
	}
	if _, err := c.FetchSymbolMeta(context.Background(), "999990"); err == nil {
		t.Fatal("expected KONEX symbol meta to error")
	}
	if _, err := c.FetchSymbolMeta(context.Background(), "500001"); err == nil {
		t.Fatal("expected ETN symbol meta to error")
	}

	if _, err := readBounded(bytes.NewReader(make([]byte, 65)), 64); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge from readBounded, got %v", err)
	}
}

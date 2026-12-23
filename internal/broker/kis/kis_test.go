package kis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			if r.URL.Query().Get("CCLD_DVSN") == "00" {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"ord_gno_brno":"91252","odno":"00012345","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"5","tot_ccld_qty":"0","rmn_qty":"0","cncl_yn":"Y","avg_prvs":"0"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[]}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			mu.Lock()
			seenOrderTrIDs = append(seenOrderTrIDs, r.Header.Get("tr_id"))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00012345"}}`))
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
	bars, err := liveClient.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "000880", Market: instrument.MarketKRXKOSPI, FromDate: timeline.MakeDate(2024, time.July, 1), ToDate: timeline.MakeDate(2024, time.July, 15)})
	if err != nil || len(bars) != 1 {
		t.Fatalf("dual OHLCV failed: len=%d err=%v", len(bars), err)
	}
	if !bars[0].Bar.VerifiedRaw || bars[0].Bar.RawClose.Ticks() != 30_200*fixed.Scale || bars[0].AdjClose.Ticks() != 28_200*fixed.Scale {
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
	if err != nil || directRep.BrokerOrderID != "00012345" || directRep.BrokerOrgNo != "91252" || directRep.State != execution.StateAcked {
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
	if err != nil || rep.BrokerOrderID != "00012345" || rep.BrokerOrgNo != "91252" {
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
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			if r.Header.Get("authorization") != "Bearer tok-cached" || r.Header.Get("custtype") != "P" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[]}`))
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
	priceHits := 0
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
		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			priceHits++
			if priceHits == 1 {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00201","msg1":"초당 거래건수를 초과하였습니다."}`))
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"stck_prpr":"53200"}}`))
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
	bars, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: timeline.MakeDate(2024, time.December, 20), ToDate: timeline.MakeDate(2024, time.December, 30)})
	if err != nil || len(bars) != 1 || !bars[0].Bar.VerifiedRaw {
		t.Fatalf("expected retry success with 1 VerifiedRaw bar, got len=%d bars=%+v err=%v", len(bars), bars, err)
	}
	if chartHits != 3 {
		t.Fatalf("expected 3 chart calls (raw + rate-limited adj + retried adj), got %d", chartHits)
	}

	px, err := c.FetchCurrentPrice(context.Background(), "005930")
	if err != nil || px.Ticks() != 53_200*fixed.Scale {
		t.Fatalf("expected HTTP 200 EGW00201 retry to succeed with 53200, got px=%d err=%v", px.Ticks(), err)
	}
	if priceHits != 2 {
		t.Fatalf("expected 2 price calls after HTTP 200 EGW00201 retry, got %d", priceHits)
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
	bars, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "247540", Market: instrument.MarketKRXKOSDAQ, FromDate: fromDate, ToDate: toDate})
	if err != nil {
		t.Fatalf("FetchDailyDualOHLCV 260-bar pagination failed: %v", err)
	}
	if rawHits != 3 || adjHits != 3 {
		t.Fatalf("expected 3 raw + 3 adj pages (100+100+65), got raw=%d adj=%d", rawHits, adjHits)
	}
	if len(bars) != 260 {
		t.Fatalf("expected 260 bars in [fromDate, toDate], got %d", len(bars))
	}
	if bars[0].Bar.Date != fromDate || bars[len(bars)-1].Bar.Date != toDate {
		t.Fatalf("unexpected bar boundary dates: %s..%s want %s..%s", bars[0].Bar.Date.ISO(), bars[len(bars)-1].Bar.Date.ISO(), fromDate.ISO(), toDate.ISO())
	}
	wantSeedPrev := int64(100_000+4*100+200) * fixed.Scale
	if bars[0].Bar.PrevClose.Ticks() != wantSeedPrev {
		t.Fatalf("Day-1 PrevClose not seeded from fromDate-1 trading day: got %d want %d", bars[0].Bar.PrevClose.Ticks(), wantSeedPrev)
	}
	for i, b := range bars {
		if b.Bar.Market != instrument.MarketKRXKOSDAQ {
			t.Fatalf("bar %d market=%v want MarketKRXKOSDAQ", i, b.Bar.Market)
		}
		if !b.Bar.VerifiedRaw {
			t.Fatalf("bar %d expected VerifiedRaw=true", i)
		}
		if i > 0 {
			if !b.Bar.Date.After(bars[i-1].Bar.Date) {
				t.Fatalf("bars not strictly ascending at %d: %s <= %s", i, b.Bar.Date.ISO(), bars[i-1].Bar.Date.ISO())
			}
			if b.Bar.PrevClose != bars[i-1].Bar.RawClose {
				t.Fatalf("bar %d PrevClose=%d want %d", i, b.Bar.PrevClose.Ticks(), bars[i-1].Bar.RawClose.Ticks())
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

	if _, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "00593a", Market: instrument.MarketKRXKOSPI, FromDate: d1, ToDate: d2}); err == nil {
		t.Fatal("expected lowercase symbol to fail validation")
	}
	if _, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketUS, FromDate: d1, ToDate: d2}); err == nil {
		t.Fatal("expected non-KRX market to fail validation")
	}
	if _, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: d2, ToDate: d1}); err == nil {
		t.Fatal("expected inverted date range to fail validation")
	}

	if _, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: d1, ToDate: d2}); err == nil {
		t.Fatal("expected negative high price row to fail strictly")
	}
	mode = "invalid_ohlc"
	if _, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: d1, ToDate: d2}); err == nil || !strings.Contains(err.Error(), "invalid OHLC bounds") {
		t.Fatalf("expected invalid OHLC bounds error, got %v", err)
	}
	mode = "conflicting_dup"
	if _, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: d1, ToDate: d2}); err == nil || !strings.Contains(err.Error(), "conflicting duplicate") {
		t.Fatalf("expected conflicting duplicate error, got %v", err)
	}
	mode = "stalled"
	if _, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: d1, ToDate: d2}); err == nil || !strings.Contains(err.Error(), "pagination stalled") {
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

func TestSubmitOrderStrictValidationAndRejectionMapping(t *testing.T) {
	var totalHits atomic.Int32
	var orderHits atomic.Int32
	var lastTrID string
	var lastBody map[string]string
	orderResp := `{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00055555"}}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalHits.Add(1)
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-sub","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			orderHits.Add(1)
			lastTrID = r.Header.Get("tr_id")
			b, _ := io.ReadAll(r.Body)
			lastBody = nil
			_ = json.Unmarshal(b, &lastBody)
			_, _ = w.Write([]byte(orderResp))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "sub_tok.json")
	c, err := NewClient(Config{
		Mode:           execution.ModeLive,
		BaseURL:        srv.URL,
		AppKey:         "k",
		AppSecret:      "s",
		AccountNo:      "12345678",
		ProdCode:       "01",
		TokenCachePath: cachePath,
	})
	if err != nil {
		t.Fatal(err)
	}

	qty10, _ := fixed.QtyFromInt(10)
	fracQty, _ := fixed.NewQty(150_000_000)
	px50050, _ := fixed.PriceFromInt(50_050)
	px50100, _ := fixed.PriceFromInt(50_100)
	dt2024 := timeline.MakeDate(2024, time.July, 10)

	invalidReqs := []struct {
		name string
		req  execution.OrderRequest
	}{
		{
			name: "zero_side",
			req: execution.OrderRequest{
				ClientOrderID: "inv-side-0",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          0,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFDay,
				Qty:           qty10,
			},
		},
		{
			name: "unknown_side_99",
			req: execution.OrderRequest{
				ClientOrderID: "inv-side-99",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.Side(99),
				Type:          execution.OrderMarket,
				TIF:           execution.TIFDay,
				Qty:           qty10,
			},
		},
		{
			name: "zero_qty",
			req: execution.OrderRequest{
				ClientOrderID: "inv-qty-0",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFDay,
			},
		},
		{
			name: "fractional_qty",
			req: execution.OrderRequest{
				ClientOrderID: "inv-qty-frac",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFDay,
				Qty:           fracQty,
			},
		},
		{
			name: "tif_gtc",
			req: execution.OrderRequest{
				ClientOrderID: "inv-tif-gtc",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFGTC,
				Qty:           qty10,
			},
		},
		{
			name: "limit_zero_price",
			req: execution.OrderRequest{
				ClientOrderID: "inv-lim-0",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderLimit,
				TIF:           execution.TIFDay,
				Qty:           qty10,
				Date:          dt2024,
			},
		},
		{
			name: "limit_off_krx_grid",
			req: execution.OrderRequest{
				ClientOrderID: "inv-lim-grid",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderLimit,
				TIF:           execution.TIFDay,
				Qty:           qty10,
				LimitPrice:    px50050,
				Date:          dt2024,
			},
		},
		{
			name: "market_with_limit_price",
			req: execution.OrderRequest{
				ClientOrderID: "inv-mkt-lim",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFDay,
				Qty:           qty10,
				LimitPrice:    px50100,
			},
		},
		{
			name: "us_market",
			req: execution.OrderRequest{
				ClientOrderID: "inv-us",
				Symbol:        "005930",
				Market:        instrument.MarketUS,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFDay,
				Qty:           qty10,
			},
		},
	}

	for _, tc := range invalidReqs {
		if _, err := c.SubmitOrder(context.Background(), tc.req); !errors.Is(err, execution.ErrInvalidOrder) {
			t.Fatalf("%s: expected ErrInvalidOrder, got %v", tc.name, err)
		}
	}
	if totalHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests for invalid orders (even before token mint), got %d", totalHits.Load())
	}

	rep, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "valid-sell-lim",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty10,
		LimitPrice:    px50100,
		Date:          dt2024,
	})
	if err != nil {
		t.Fatalf("valid limit sell failed: %v", err)
	}
	if lastTrID != "TTTC0801U" || lastBody["ORD_DVSN"] != "00" || lastBody["ORD_UNPR"] != "50100" || lastBody["ORD_QTY"] != "10" {
		t.Fatalf("unexpected limit sell wire request: tr_id=%s body=%+v", lastTrID, lastBody)
	}
	if rep.State != execution.StateAcked || rep.BrokerOrgNo != "91252" || rep.BrokerOrderID != "00055555" {
		t.Fatalf("unexpected limit sell report: %+v", rep)
	}

	orderResp = `{"rt_cd":"1","msg_cd":"APBK0918","msg1":"주문가능금액을 초과하였습니다."}`
	rejRep, rejErr := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "biz-reject",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           qty10,
	})
	if !errors.Is(rejErr, execution.ErrOrderRejected) || rejRep.State != execution.StateRejected || !strings.Contains(rejRep.RejectReason, "APBK0918") {
		t.Fatalf("expected ErrOrderRejected with APBK0918 reason, got rep=%+v err=%v", rejRep, rejErr)
	}

	prevOrderHits := orderHits.Load()
	orderResp = `{"rt_cd":"1","msg_cd":"EGW00123","msg1":"기간이 만료된 token 입니다."}`
	_, expErr := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "tok-expired-submit",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           qty10,
	})
	if expErr == nil || errors.Is(expErr, execution.ErrOrderRejected) {
		t.Fatalf("expected expired-token SubmitOrder to return non-ErrOrderRejected auth error, got %v", expErr)
	}
	if orderHits.Load()-prevOrderHits != 1 {
		t.Fatalf("SubmitOrder must never auto-retry order-cash, got %d hits", orderHits.Load()-prevOrderHits)
	}
	diskBytes, err := os.ReadFile(cachePath)
	if err != nil || strings.TrimSpace(string(diskBytes)) != "{}" {
		t.Fatalf("expected token cache evicted to {}, got %q err=%v", string(diskBytes), err)
	}
}

func TestCancelOrderLivePaperAndGuardedDenied(t *testing.T) {
	var totalHits atomic.Int32
	var seenTrID string
	var seenCust string
	var seenBody map[string]string
	cancelResp := `{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00099999"}}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		totalHits.Add(1)
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-cncl","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[],"output2":[{"dnca_tot_amt":"10000000"}]}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			if r.URL.Query().Get("CCLD_DVSN") == "00" {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"ord_gno_brno":"91252","odno":"00012345","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"5","tot_ccld_qty":"0","rmn_qty":"0","cncl_yn":"Y","avg_prvs":"0"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[]}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00012345"}}`))
		case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
			seenTrID = r.Header.Get("tr_id")
			seenCust = r.Header.Get("custtype")
			b, _ := io.ReadAll(r.Body)
			seenBody = nil
			_ = json.Unmarshal(b, &seenBody)
			_, _ = w.Write([]byte(cancelResp))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	liveClient, err := NewClient(Config{
		Mode:      execution.ModeLive,
		BaseURL:   srv.URL,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "87654321",
		ProdCode:  "01",
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := liveClient.CancelOrder(context.Background(), execution.CancelRequest{BrokerOrderID: "00012345"}); !errors.Is(err, execution.ErrEmptyClientOrderID) {
		t.Fatalf("expected ErrEmptyClientOrderID, got %v", err)
	}
	if _, err := liveClient.CancelOrder(context.Background(), execution.CancelRequest{ClientOrderID: "cid-1"}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("expected ErrInvalidOrder for missing BrokerOrderID, got %v", err)
	}
	if totalHits.Load() != 0 {
		t.Fatalf("expected 0 HTTP hits on invalid CancelRequest, got %d", totalHits.Load())
	}

	cRep, err := liveClient.CancelOrder(context.Background(), execution.CancelRequest{
		ClientOrderID: "cid-live-1",
		BrokerOrgNo:   "91252",
		BrokerOrderID: "00012345",
		Symbol:        "005930",
	})
	if err != nil {
		t.Fatalf("live CancelOrder failed: %v", err)
	}
	if seenTrID != "TTTC0803U" || seenCust != "P" {
		t.Fatalf("expected tr_id=TTTC0803U custtype=P, got tr_id=%q custtype=%q", seenTrID, seenCust)
	}
	if seenBody["CANO"] != "87654321" || seenBody["ACNT_PRDT_CD"] != "01" ||
		seenBody["KRX_FWDG_ORD_ORGNO"] != "91252" || seenBody["ORGN_ODNO"] != "00012345" ||
		seenBody["ORD_DVSN"] != "00" || seenBody["RVSE_CNCL_DVSN_CD"] != "02" ||
		seenBody["ORD_QTY"] != "0" || seenBody["ORD_UNPR"] != "0" || seenBody["QTY_ALL_ORD_YN"] != "Y" {
		t.Fatalf("unexpected cancel body: %+v", seenBody)
	}
	if cRep.State != execution.StateCanceled || cRep.BrokerOrderID != "00012345" || cRep.BrokerOrgNo != "91252" {
		t.Fatalf("unexpected live cancel report: %+v", cRep)
	}

	paperClient, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   srv.URL,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "87654321",
		ProdCode:  "01",
	})
	if err != nil {
		t.Fatal(err)
	}
	wal, err := execution.OpenWAL(filepath.Join(t.TempDir(), "cancel.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()
	maxOrd, _ := fixed.NotionalFromInt(10_000_000)
	guard, err := execution.NewGuardedExecutor(paperClient, execution.LiveSafetyFlags{
		Mode:        execution.ModePaper,
		MaxOrderKRW: maxOrd,
	}, wal)
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	local := ledger.New(initCash, ledger.AccountingFIFO)
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatal(err)
	}
	px50k, _ := fixed.PriceFromInt(50_000)
	qty5, _ := fixed.QtyFromInt(5)
	if _, err := guard.Dispatch(context.Background(), local, execution.OrderRequest{
		ClientOrderID: "paper-ord-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty5,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
	}); err != nil {
		t.Fatal(err)
	}

	cancelResp = `{"rt_cd":"1","msg_cd":"APBK0952","msg1":"전량체결되어 취소불가"}`
	deniedRep, deniedErr := guard.CancelOrder(context.Background(), "paper-ord-1")
	if !errors.Is(deniedErr, execution.ErrCancelDenied) || deniedRep.State != execution.StateAcked || seenTrID != "VTTC0803U" {
		t.Fatalf("expected VTTC0803U ErrCancelDenied reverting to StateAcked, got tr_id=%s rep=%+v err=%v", seenTrID, deniedRep, deniedErr)
	}

	cancelResp = `{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00099998"}}`
	okRep, okErr := guard.CancelOrder(context.Background(), "paper-ord-1")
	if okErr != nil || okRep.State != execution.StateCanceled {
		t.Fatalf("expected paper CancelOrder success -> StateCanceled, got rep=%+v err=%v", okRep, okErr)
	}
}

func TestQueryOrderPaginatedStatesAndResolveUnknown(t *testing.T) {
	ccldHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-qry","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			ccldHits++
			if r.Header.Get("tr_id") != "TTTC8001R" {
				t.Errorf("expected TTTC8001R, got %q", r.Header.Get("tr_id"))
			}
			if r.URL.Query().Get("CCLD_DVSN") != "00" || r.URL.Query().Get("INQR_STRT_DT") != "20240710" || r.URL.Query().Get("INQR_END_DT") != "20240710" {
				t.Errorf("unexpected query params: %s", r.URL.RawQuery)
			}
			if r.Header.Get("tr_cont") == "" {
				w.Header().Set("tr_cont", "M")
				_, _ = w.Write([]byte(`{
					"rt_cd":"0",
					"ctx_area_fk100":"FK-P2",
					"ctx_area_nk100":"NK-P2",
					"output1":[
						{"ord_gno_brno":"91252","odno":"00010001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"0","rmn_qty":"10","cncl_yn":"N","avg_prvs":"0"},
						{"ord_gno_brno":"91252","odno":"00010002","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"4","rmn_qty":"6","cncl_yn":"N","avg_prvs":"60100"}
					]
				}`))
				return
			}
			if r.Header.Get("tr_cont") != "N" || r.URL.Query().Get("CTX_AREA_FK100") != "FK-P2" || r.URL.Query().Get("CTX_AREA_NK100") != "NK-P2" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("tr_cont", "D")
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"ctx_area_fk100":"",
				"ctx_area_nk100":"",
				"output1":[
					{"ord_gno_brno":"91252","odno":"00010003","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"10","rmn_qty":"0","cncl_yn":"N","avg_prvs":"60250.5000"},
					{"ord_gno_brno":"91252","odno":"00010004","pdno":"005930","sll_buy_dvsn_cd":"01","ord_qty":"10","tot_ccld_qty":"3","rmn_qty":"0","cncl_yn":"Y","avg_prvs":"61000"},
					{"ord_gno_brno":"91252","odno":"00010005","pdno":"005930","sll_buy_dvsn_cd":"01","ord_qty":"10","tot_ccld_qty":"0","rmn_qty":"0","cncl_yn":"N","avg_prvs":""}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:      execution.ModeLive,
		BaseURL:   srv.URL,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	dt := timeline.MakeDate(2024, time.July, 10)

	repAck, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-1", BrokerOrgNo: "91252", BrokerOrderID: "00010001", Date: dt})
	if err != nil || repAck.State != execution.StateAcked || repAck.FilledQty.Ticks() != 0 {
		t.Fatalf("expected StateAcked, got %+v err=%v", repAck, err)
	}
	if ccldHits != 2 {
		t.Fatalf("expected 2 paginated ccld calls, got %d", ccldHits)
	}

	repPart, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-2", BrokerOrgNo: "91252", BrokerOrderID: "00010002", Date: dt})
	if err != nil || repPart.State != execution.StatePartiallyFilled || repPart.FilledQty.Ticks() != 4*fixed.Scale || repPart.AvgFillPrice.Ticks() != 60_100*fixed.Scale {
		t.Fatalf("expected StatePartiallyFilled 4@60100, got %+v err=%v", repPart, err)
	}

	repFill, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-3", BrokerOrgNo: "91252", BrokerOrderID: "00010003", Date: dt})
	if err != nil || repFill.State != execution.StateFilled || repFill.FilledQty.Ticks() != 10*fixed.Scale || repFill.AvgFillPrice.Ticks() != 60_250_50000000 {
		t.Fatalf("expected StateFilled 10@60250.5, got %+v err=%v", repFill, err)
	}

	repCncl1, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-4", BrokerOrgNo: "91252", BrokerOrderID: "00010004", Date: dt})
	if err != nil || repCncl1.State != execution.StateCanceled || repCncl1.FilledQty.Ticks() != 3*fixed.Scale {
		t.Fatalf("expected StateCanceled with 3 partial fill, got %+v err=%v", repCncl1, err)
	}

	repCncl2, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-5", BrokerOrgNo: "91252", BrokerOrderID: "00010005", Date: dt})
	if err != nil || repCncl2.State != execution.StateCanceled || repCncl2.FilledQty.Ticks() != 0 {
		t.Fatalf("expected StateCanceled when rmn_qty=0 & tot_ccld_qty<ord_qty, got %+v err=%v", repCncl2, err)
	}

	if _, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-missing", BrokerOrgNo: "91252", BrokerOrderID: "99999999", Date: dt}); !errors.Is(err, execution.ErrOrderNotFound) {
		t.Fatalf("expected ErrOrderNotFound for absent ODNO, got %v", err)
	}

	walPath := filepath.Join(t.TempDir(), "resolve_unknown.wal.jsonl")
	wSeed, err := execution.OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	qty10, _ := fixed.QtyFromInt(10)
	px60k, _ := fixed.PriceFromInt(60_000)
	if err := wSeed.Append(execution.WALRecord{
		Kind:               "PRE_SUBMIT",
		ClientOrderID:      "cid-unk-fill",
		Symbol:             "005930",
		Market:             instrument.MarketKRXKOSPI,
		Side:               ledger.SideBuy,
		OrderType:          execution.OrderMarket,
		State:              execution.StatePendingNew,
		Sent:               true,
		OrderQtyTicks:      qty10.Ticks(),
		PriceTicks:         px60k.Ticks(),
		ExpectedPriceTicks: px60k.Ticks(),
		BrokerOrgNo:        "91252",
		BrokerOrderID:      "00010003",
	}); err != nil {
		_ = wSeed.Close()
		t.Fatal(err)
	}
	_ = wSeed.Close()

	wal, err := execution.OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal.Close() }()
	maxOrd, _ := fixed.NotionalFromInt(10_000_000)
	maxLoss, _ := fixed.NotionalFromInt(1_000_000)
	guard, err := execution.NewGuardedExecutor(c, execution.LiveSafetyFlags{
		Mode:            execution.ModeLive,
		ConfirmLive:     true,
		MaxOrderKRW:     maxOrd,
		MaxDailyLossKRW: maxLoss,
		StrategyName:    "kr_tender_exchange_v1",
		AllowUnverified: true,
	}, wal)
	if err != nil {
		t.Fatal(err)
	}
	resRep, err := guard.ResolveUnknown(context.Background(), "cid-unk-fill", dt, false)
	if err != nil || resRep.State != execution.StateFilled || resRep.FilledQty.Ticks() != qty10.Ticks() {
		t.Fatalf("ResolveUnknown via KIS QueryOrder failed: rep=%+v err=%v", resRep, err)
	}
}

func TestFetchAccountStateMultiPageSettledT2CashOpenOrdersAndMalformedInts(t *testing.T) {
	balMode := "multipage_ok"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-bal","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			if r.Header.Get("tr_id") != "VTTC8434R" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch balMode {
			case "multipage_ok":
				if r.Header.Get("tr_cont") == "" {
					w.Header().Set("tr_cont", "F")
					_, _ = w.Write([]byte(`{
						"rt_cd":"0",
						"ctx_area_fk100":"BFK1",
						"ctx_area_nk100":"BNK1",
						"output1":[{"pdno":"005930","hldg_qty":"12"},{"pdno":"035420","hldg_qty":"0"}],
						"output2":[{"dnca_tot_amt":"15000000","prvs_rcdl_excc_amt":"11500000"}]
					}`))
					return
				}
				if r.Header.Get("tr_cont") != "N" || r.URL.Query().Get("CTX_AREA_FK100") != "BFK1" || r.URL.Query().Get("CTX_AREA_NK100") != "BNK1" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("tr_cont", "D")
				_, _ = w.Write([]byte(`{
					"rt_cd":"0",
					"ctx_area_fk100":"",
					"ctx_area_nk100":"",
					"output1":[{"pdno":"247540","hldg_qty":"7"}],
					"output2":[]
				}`))
			case "malformed_dnca":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[],"output2":[{"dnca_tot_amt":"10,000"}]}`))
			case "malformed_t2":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[],"output2":[{"dnca_tot_amt":"10000","prvs_rcdl_excc_amt":"NaN"}]}`))
			case "malformed_hldg":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"pdno":"005930","hldg_qty":"12.5"}],"output2":[{"dnca_tot_amt":"10000"}]}`))
			case "ok_for_bad_ccld":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[],"output2":[{"dnca_tot_amt":"10000"}]}`))
			}
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			if r.Header.Get("tr_id") != "VTTC8001R" || r.URL.Query().Get("CCLD_DVSN") != "02" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if balMode == "ok_for_bad_ccld" {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"ord_gno_brno":"91252","odno":"0001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"0","rmn_qty":"bad"}]}`))
				return
			}
			if r.Header.Get("tr_cont") == "" {
				w.Header().Set("tr_cont", "M")
				_, _ = w.Write([]byte(`{
					"rt_cd":"0",
					"ctx_area_fk100":"CFK1",
					"ctx_area_nk100":"CNK1",
					"output1":[
						{"ord_gno_brno":"91252","odno":"00070001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"3","rmn_qty":"7","cncl_yn":"N"},
						{"ord_gno_brno":"91252","odno":"00070002","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"5","tot_ccld_qty":"5","rmn_qty":"0","cncl_yn":"N"}
					]
				}`))
				return
			}
			w.Header().Set("tr_cont", "D")
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[
					{"ord_gno_brno":"91252","odno":"00070003","pdno":"247540","sll_buy_dvsn_cd":"01","ord_qty":"4","tot_ccld_qty":"0","rmn_qty":"4","cncl_yn":"N"}
				]
			}`))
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

	acct, err := c.FetchAccountState(context.Background())
	if err != nil {
		t.Fatalf("FetchAccountState multi-page failed: %v", err)
	}
	if acct.Cash.Ticks() != 15_000_000*fixed.Scale || acct.SettledT2Cash.Ticks() != 11_500_000*fixed.Scale {
		t.Fatalf("unexpected cash=%d settledT2=%d", acct.Cash.Ticks(), acct.SettledT2Cash.Ticks())
	}
	if len(acct.Positions) != 2 || acct.Positions["005930"].Ticks() != 12*fixed.Scale || acct.Positions["247540"].Ticks() != 7*fixed.Scale {
		t.Fatalf("unexpected positions: %+v", acct.Positions)
	}
	if len(acct.OpenOrders) != 2 {
		t.Fatalf("expected 2 open orders (rmn_qty > 0), got %+v", acct.OpenOrders)
	}
	if acct.OpenOrders[0].BrokerOrderID != "00070001" || acct.OpenOrders[0].Side != ledger.SideBuy ||
		acct.OpenOrders[0].OrderQty.Ticks() != 10*fixed.Scale || acct.OpenOrders[0].FilledQty.Ticks() != 3*fixed.Scale || acct.OpenOrders[0].RemainingQty.Ticks() != 7*fixed.Scale {
		t.Fatalf("unexpected first open order: %+v", acct.OpenOrders[0])
	}
	if acct.OpenOrders[1].BrokerOrderID != "00070003" || acct.OpenOrders[1].Side != ledger.SideSell || acct.OpenOrders[1].RemainingQty.Ticks() != 4*fixed.Scale {
		t.Fatalf("unexpected second open order: %+v", acct.OpenOrders[1])
	}

	for _, badMode := range []string{"malformed_dnca", "malformed_t2", "malformed_hldg", "ok_for_bad_ccld"} {
		balMode = badMode
		if _, err := c.FetchAccountState(context.Background()); err == nil {
			t.Fatalf("mode %s: expected strict integer parse error, got nil", badMode)
		}
	}
}

func TestTokenEvictionAndRemintOn401AndEGW00123(t *testing.T) {
	for _, rejectStyle := range []string{"http_401", "http_200_egw00123", "http_500_egw00121"} {
		t.Run(rejectStyle, func(t *testing.T) {
			tokenMints := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/oauth2/tokenP":
					tokenMints++
					_, _ = fmt.Fprintf(w, `{"access_token":"tok-fresh-%d","expires_in":3600}`, tokenMints)
				case "/uapi/domestic-stock/v1/quotations/inquire-price":
					if r.Header.Get("authorization") == "Bearer tok-stale" {
						switch rejectStyle {
						case "http_401":
							w.WriteHeader(http.StatusUnauthorized)
							_, _ = w.Write([]byte(`{"msg_cd":"EGW00123","msg1":"expired"}`))
						case "http_200_egw00123":
							w.WriteHeader(http.StatusOK)
							_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00123","msg1":"기간이 만료된 token 입니다."}`))
						case "http_500_egw00121":
							w.WriteHeader(http.StatusInternalServerError)
							_, _ = w.Write([]byte(`{"error_code":"EGW00121","error_description":"유효하지 않은 token 입니다."}`))
						}
						return
					}
					if r.Header.Get("authorization") != "Bearer tok-fresh-1" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"stck_prpr":"71500"}}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			cachePath := filepath.Join(t.TempDir(), "kis_tok.json")
			staleRaw, _ := json.Marshal(cachedToken{
				AccessToken:   "tok-stale",
				ExpiresAtUnix: time.Now().Add(2 * time.Hour).Unix(),
			})
			if err := os.WriteFile(cachePath, staleRaw, 0o600); err != nil {
				t.Fatal(err)
			}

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
			px, err := c1.FetchCurrentPrice(context.Background(), "005930")
			if err != nil || px.Ticks() != 71_500*fixed.Scale {
				t.Fatalf("expected stale token eviction + remint to succeed with 71500, got px=%d err=%v", px.Ticks(), err)
			}
			if tokenMints != 1 {
				t.Fatalf("expected exactly 1 token remint, got %d", tokenMints)
			}

			c2, err := NewClient(cfg)
			if err != nil {
				t.Fatal(err)
			}
			px2, err := c2.FetchCurrentPrice(context.Background(), "005930")
			if err != nil || px2.Ticks() != 71_500*fixed.Scale || tokenMints != 1 {
				t.Fatalf("expected second client to load reminted token from disk without extra mint, got px=%d mints=%d err=%v", px2.Ticks(), tokenMints, err)
			}
		})
	}
}

func TestPaceCancelledContextRollsBackSlot(t *testing.T) {
	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   "http://127.0.0.1:1",
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.minInterval = 350 * time.Millisecond

	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if err := c.pace(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected pre-canceled context to fail pace immediately, got %v", err)
	}
	if !c.lastReq.IsZero() {
		t.Fatal("expected pre-canceled context not to reserve lastReq")
	}

	t0 := time.Now()
	if err := c.pace(context.Background()); err != nil {
		t.Fatalf("first pace failed: %v", err)
	}

	for i := 0; i < 4; i++ {
		shortCtx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
		err := c.pace(shortCtx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cancelled waiter %d: expected DeadlineExceeded, got %v", i, err)
		}
	}

	if waitRem := time.Until(t0.Add(360 * time.Millisecond)); waitRem > 0 {
		time.Sleep(waitRem)
	}

	startNext := time.Now()
	if err := c.pace(context.Background()); err != nil {
		t.Fatalf("post-rollback pace failed: %v", err)
	}
	if elapsed := time.Since(startNext); elapsed > 120*time.Millisecond {
		t.Fatalf("expected cancelled callers not to delay subsequent request, waited %v", elapsed)
	}
}

func TestAstra16SharedCcldAggregatorGhostOpenOrdersAndZeroFillCancelRow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-agg","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[],"output2":[{"dnca_tot_amt":"10000000","prvs_rcdl_excc_amt":"0"}]}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[
					{"ord_gno_brno":"91252","odno":"00010009","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"4","rmn_qty":"6","cncl_yn":"N","avg_prvs":"60000"},
					{"ord_gno_brno":"91252","odno":"00010009","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"10","rmn_qty":"0","cncl_yn":"N","avg_prvs":"60200"},
					{"ord_gno_brno":"91252","odno":"00010010","pdno":"000660","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"2","rmn_qty":"8","cncl_yn":"N","avg_prvs":"120000"},
					{"ord_gno_brno":"91252","odno":"00010010","pdno":"000660","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"5","rmn_qty":"5","cncl_yn":"N","avg_prvs":"121000"},
					{"ord_gno_brno":"91252","odno":"00010077","pdno":"035420","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"4","rmn_qty":"6","cncl_yn":"N","avg_prvs":"60100"},
					{"ord_gno_brno":"91252","odno":"00010077","pdno":"035420","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"0","rmn_qty":"6","cncl_yn":"Y","avg_prvs":"0"},
					{"ord_gno_brno":"91252","odno":"00010088","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"0","ccld_qty":"4","ccld_unpr":"50000","rmn_qty":"6","cncl_yn":"N","avg_prvs":"0"},
					{"ord_gno_brno":"91252","odno":"00010088","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"0","ccld_qty":"6","ccld_unpr":"51000","rmn_qty":"0","cncl_yn":"N","avg_prvs":"0"},
					{}
				]
			}`))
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
	dt := timeline.MakeDate(2026, time.May, 6)

	q77, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-77", BrokerOrgNo: "91252", BrokerOrderID: "00010077", Date: dt})
	if err != nil || q77.State != execution.StateCanceled || q77.FilledQty.Ticks() != 4*fixed.Scale || q77.AvgFillPrice.Ticks() != 60_100*fixed.Scale {
		t.Fatalf("expected StateCanceled 4@60100 on 00010077, got %+v err=%v", q77, err)
	}
	q88, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-88", BrokerOrgNo: "91252", BrokerOrderID: "00010088", Date: dt})
	if err != nil || q88.State != execution.StateFilled || q88.FilledQty.Ticks() != 10*fixed.Scale || q88.AvgFillPrice.Ticks() != 50_600*fixed.Scale {
		t.Fatalf("expected StateFilled 10@50600 from per-fill ccld_qty/ccld_unpr on 00010088, got %+v err=%v", q88, err)
	}

	acct, err := c.FetchAccountState(context.Background())
	if err != nil {
		t.Fatalf("FetchAccountState: %v", err)
	}
	if !acct.HasSettledT2Cash || acct.SettledT2Cash.Ticks() != 0 {
		t.Fatalf("expected HasSettledT2Cash=true SettledT2Cash=0, got %+v", acct)
	}
	if len(acct.OpenOrders) != 1 || acct.OpenOrders[0].BrokerOrderID != "00010010" ||
		acct.OpenOrders[0].FilledQty.Ticks() != 5*fixed.Scale || acct.OpenOrders[0].RemainingQty.Ticks() != 5*fixed.Scale {
		t.Fatalf("expected single aggregated open order 00010010 (5/10), got %+v", acct.OpenOrders)
	}
}

func TestAstra02KISCancelOrderRecoversPartialFillsAndEnforcesM8(t *testing.T) {
	ccldFail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-c2","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00050001"}}`))
		case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00050099"}}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			if ccldFail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[
					{"ord_gno_brno":"91252","odno":"00050001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"4","rmn_qty":"6","cncl_yn":"N","avg_prvs":"50000"},
					{"ord_gno_brno":"91252","odno":"00050001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"0","rmn_qty":"0","cncl_yn":"Y","avg_prvs":"0"}
				]
			}`))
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
	guard, err := execution.NewGuardedExecutor(c, execution.LiveSafetyFlags{Mode: execution.ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	px50k, _ := fixed.PriceFromInt(50_000)
	qty10, _ := fixed.QtyFromInt(10)
	dt := timeline.MakeDate(2026, time.May, 6)

	_, err = guard.Dispatch(context.Background(), nil, execution.OrderRequest{
		ClientOrderID: "kis-m8-0",
		IntentID:      "kis-intent-10",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty10,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	if err != nil {
		t.Fatal(err)
	}
	cRep, err := guard.CancelOrder(context.Background(), "kis-m8-0")
	if err != nil || cRep.State != execution.StateCanceled || cRep.FilledQty.Ticks() != 4*fixed.Scale || cRep.AvgFillPrice != px50k {
		t.Fatalf("expected CancelOrder to recover 4@50000 partial fill, got rep=%+v err=%v", cRep, err)
	}
	if _, err := guard.Dispatch(context.Background(), nil, execution.OrderRequest{
		ClientOrderID: "kis-m8-1",
		IntentID:      "kis-intent-10",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty10,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
	}); !errors.Is(err, execution.ErrIntentConflict) {
		t.Fatalf("expected 4+10 > 10 intent overfill rejected with ErrIntentConflict, got %v", err)
	}

	_, err = guard.Dispatch(context.Background(), nil, execution.OrderRequest{
		ClientOrderID: "kis-cncl-fail-1",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty10,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	if err != nil {
		t.Fatal(err)
	}
	ccldFail = true
	failRep, failErr := guard.CancelOrder(context.Background(), "kis-cncl-fail-1")
	if failErr == nil || failRep.State != execution.StateUnknown || !guard.IsHalted() {
		t.Fatalf("expected post-cancel QueryOrder failure to enter StateUnknown + HALT, got rep=%+v err=%v halted=%v", failRep, failErr, guard.IsHalted())
	}
}

func TestAstra12KISQueryUnattributedOrderRecovery(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-u","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[
					{"ord_gno_brno":"91252","odno":"00077777","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"10","rmn_qty":"0","cncl_yn":"N","avg_prvs":"50000"},
					{"ord_gno_brno":"91252","odno":"00088888","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"10","rmn_qty":"0","cncl_yn":"N","avg_prvs":"50200"}
				]
			}`))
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
	qty10, _ := fixed.QtyFromInt(10)
	dt := timeline.MakeDate(2026, time.May, 6)

	if _, err := c.QueryUnattributedOrder(context.Background(), execution.UnattributedOrderQuery{
		ClientOrderID: "u-ambig",
		Symbol:        "005930",
		Side:          ledger.SideBuy,
		OrderQty:      qty10,
		Date:          dt,
	}); !errors.Is(err, execution.ErrAmbiguousOrder) {
		t.Fatalf("expected ErrAmbiguousOrder when 2 unexcluded matches exist, got %v", err)
	}

	rep, err := c.QueryUnattributedOrder(context.Background(), execution.UnattributedOrderQuery{
		ClientOrderID:         "u-unique",
		Symbol:                "005930",
		Side:                  ledger.SideBuy,
		OrderQty:              qty10,
		Date:                  dt,
		ExcludeBrokerOrderIDs: map[string]bool{"00077777": true},
	})
	if err != nil || rep.BrokerOrderID != "00088888" || rep.State != execution.StateFilled || rep.FilledQty != qty10 {
		t.Fatalf("expected unique match 00088888 StateFilled, got rep=%+v err=%v", rep, err)
	}

	if _, err := c.QueryUnattributedOrder(context.Background(), execution.UnattributedOrderQuery{
		ClientOrderID:         "u-none",
		Symbol:                "005930",
		Side:                  ledger.SideBuy,
		OrderQty:              qty10,
		Date:                  dt,
		ExcludeBrokerOrderIDs: map[string]bool{"00077777": true, "00088888": true},
	}); !errors.Is(err, execution.ErrOrderNotFound) {
		t.Fatalf("expected ErrOrderNotFound when all matching ODNOs excluded, got %v", err)
	}

	e2eCanceled := false
	e2eSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-e2e","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			hj, ok := w.(http.Hijacker)
			if ok {
				conn, _, hErr := hj.Hijack()
				if hErr == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusGatewayTimeout)
		case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
			e2eCanceled = true
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00099999"}}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			if e2eCanceled {
				_, _ = w.Write([]byte(`{
					"rt_cd":"0",
					"output1":[
						{"ord_dt":"20260506","ord_tmd":"090001","ord_gno_brno":"91252","odno":"00090001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"4","rmn_qty":"6","cncl_yn":"N","avg_prvs":"50000"},
						{"ord_dt":"20260506","ord_tmd":"090001","ord_gno_brno":"91252","odno":"00090001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"0","rmn_qty":"0","cncl_yn":"Y","avg_prvs":"0"}
					]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[
					{"ord_dt":"20260506","ord_tmd":"090001","ord_gno_brno":"91252","odno":"00090001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"4","rmn_qty":"6","cncl_yn":"N","avg_prvs":"50000"}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer e2eSrv.Close()

	e2eClient, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   e2eSrv.URL,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	px50k, _ := fixed.PriceFromInt(50_000)
	guard, err := execution.NewGuardedExecutor(e2eClient, execution.LiveSafetyFlags{Mode: execution.ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	guard.SetClock(func() timeline.UtcMicros { return dt.KSTMarketOpenMicros() + 1_000_000 })
	subRep, subErr := guard.Dispatch(context.Background(), nil, execution.OrderRequest{
		ClientOrderID: "e2e-timeout-open",
		IntentID:      "e2e-intent",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFDay,
		Qty:           qty10,
		LimitPrice:    px50k,
		ExpectedPrice: px50k,
		Date:          dt,
	})
	if subErr == nil || subRep.State != execution.StateUnknown {
		t.Fatalf("expected wire drop -> StateUnknown, got rep=%+v err=%v", subRep, subErr)
	}
	r1, err := guard.ResolveUnknown(context.Background(), "e2e-timeout-open", dt, false)
	if err != nil || r1.State != execution.StateUnknown || r1.BrokerOrderID != "00090001" {
		t.Fatalf("expected ResolveUnknown on still-open unattributed order to bind 00090001 while staying StateUnknown, got rep=%+v err=%v", r1, err)
	}
	if _, err := guard.CancelOrder(context.Background(), "e2e-timeout-open"); err != nil {
		t.Fatalf("CancelOrder on bound Unknown order failed: %v", err)
	}
	r2, err := guard.ResolveUnknown(context.Background(), "e2e-timeout-open", dt, false)
	if err != nil || r2.State != execution.StateCanceled || r2.FilledQty.Ticks() != 4*fixed.Scale {
		t.Fatalf("expected second ResolveUnknown after cancel to resolve StateCanceled (4/10), got rep=%+v err=%v", r2, err)
	}
}

func TestAstra26FetchSymbolMetaDelistedStatus58BlankMarket(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-58","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"","iscd_stat_cls_code":"58"}}`))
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
	meta, err := c.FetchSymbolMeta(context.Background(), "086520")
	if err != nil || !meta.IsDelisted || meta.StatusCode != "58" || meta.Market != 0 {
		t.Fatalf("expected delisted status=58 blank market to return Market=0 IsDelisted=true, got meta=%+v err=%v", meta, err)
	}
}

func TestAstra28ConcurrentPaceCancelMonotonicSlotAndInvalidateTokenStaleRace(t *testing.T) {
	cPace, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   "http://127.0.0.1:1",
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	cPace.minInterval = 180 * time.Millisecond
	if err := cPace.pace(context.Background()); err != nil {
		t.Fatal(err)
	}

	g2Ctx, g2Cancel := context.WithCancel(context.Background())
	g2Done := make(chan error, 1)
	go func() {
		g2Done <- cPace.pace(g2Ctx)
	}()
	time.Sleep(15 * time.Millisecond)

	var g3Wake time.Time
	g3Done := make(chan error, 1)
	go func() {
		err := cPace.pace(context.Background())
		g3Wake = time.Now()
		g3Done <- err
	}()
	time.Sleep(15 * time.Millisecond)

	g2Cancel()
	if err := <-g2Done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected g2 canceled, got %v", err)
	}

	var g4Wake time.Time
	g4Done := make(chan error, 1)
	go func() {
		err := cPace.pace(context.Background())
		g4Wake = time.Now()
		g4Done <- err
	}()

	if err := <-g3Done; err != nil {
		t.Fatalf("g3 pace failed: %v", err)
	}
	if err := <-g4Done; err != nil {
		t.Fatalf("g4 pace failed: %v", err)
	}
	if gap := g4Wake.Sub(g3Wake); gap < 150*time.Millisecond {
		t.Fatalf("expected g4 to wake >=150ms after g3 (minInterval=180ms), got gap=%v", gap)
	}

	var tokenMints atomic.Int32
	staleEntered := make(chan struct{}, 2)
	releaseSecondStale := make(chan struct{})
	var staleCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			n := tokenMints.Add(1)
			if n > 1 {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error_code":"EGW00133","error_description":"1분당 1회"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"tok-fresh-1","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			if r.Header.Get("authorization") == "Bearer tok-stale" {
				idx := staleCount.Add(1)
				staleEntered <- struct{}{}
				if idx == 2 {
					<-releaseSecondStale
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"msg_cd":"EGW00123","msg1":"expired"}`))
				return
			}
			if r.Header.Get("authorization") == "Bearer tok-fresh-1" {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"stck_prpr":"55000"}}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "race_tok.json")
	staleRaw, _ := json.Marshal(cachedToken{
		AccessToken:   "tok-stale",
		ExpiresAtUnix: time.Now().Add(2 * time.Hour).Unix(),
	})
	if err := os.WriteFile(cachePath, staleRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	cTok, err := NewClient(Config{
		Mode:           execution.ModePaper,
		BaseURL:        srv.URL,
		AppKey:         "k",
		AppSecret:      "s",
		AccountNo:      "12345678",
		TokenCachePath: cachePath,
	})
	if err != nil {
		t.Fatal(err)
	}

	errA := make(chan error, 1)
	errB := make(chan error, 1)
	go func() {
		_, err := cTok.FetchCurrentPrice(context.Background(), "005930")
		errA <- err
	}()
	go func() {
		_, err := cTok.FetchCurrentPrice(context.Background(), "005930")
		errB <- err
	}()

	<-staleEntered
	<-staleEntered
	select {
	case e1 := <-errA:
		if e1 != nil {
			close(releaseSecondStale)
			t.Fatalf("first goroutine failed: %v", e1)
		}
		close(releaseSecondStale)
		if e2 := <-errB; e2 != nil {
			t.Fatalf("second goroutine failed after stale-token race: %v", e2)
		}
	case e2 := <-errB:
		if e2 != nil {
			close(releaseSecondStale)
			t.Fatalf("first-finishing goroutine B failed: %v", e2)
		}
		close(releaseSecondStale)
		if e1 := <-errA; e1 != nil {
			t.Fatalf("remaining goroutine A failed after stale-token race: %v", e1)
		}
	}
	if tokenMints.Load() != 1 {
		t.Fatalf("expected exactly 1 token mint under concurrent 401 race, got %d", tokenMints.Load())
	}
}

func TestAstraR201AggregateDailyCcldCumFillNotional(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-r201","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00090099"}}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[
					{"ord_gno_brno":"91252","odno":"00090001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"3","tot_ccld_qty":"3","tot_ccld_amt":"30010","rmn_qty":"0","cncl_yn":"N","avg_prvs":"10003"},
					{"ord_gno_brno":"91252","odno":"00090002","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"5","tot_ccld_qty":"3","tot_ccld_amt":"0","ccld_qty":"1","ccld_unpr":"10000","rmn_qty":"4","cncl_yn":"N","avg_prvs":"10000"},
					{"ord_gno_brno":"91252","odno":"00090002","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"5","tot_ccld_qty":"3","tot_ccld_amt":"0","ccld_qty":"2","ccld_unpr":"10005","rmn_qty":"2","cncl_yn":"N","avg_prvs":"10003"},
					{"ord_gno_brno":"91252","odno":"00090002","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"5","tot_ccld_qty":"0","tot_ccld_amt":"0","ccld_qty":"0","ccld_unpr":"0","rmn_qty":"0","cncl_yn":"Y","avg_prvs":"0"},
					{"ord_gno_brno":"91252","odno":"00090003","pdno":"000660","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"10","tot_ccld_amt":"0","ccld_qty":"0","ccld_unpr":"0","rmn_qty":"0","cncl_yn":"N","avg_prvs":"16000"}
				]
			}`))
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
	dt := timeline.MakeDate(2026, time.May, 6)

	rep1, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-1", BrokerOrgNo: "91252", BrokerOrderID: "00090001", Date: dt})
	if err != nil || rep1.State != execution.StateFilled || rep1.CumFillNotional.Ticks() != 30_010*fixed.Scale {
		t.Fatalf("expected tot_ccld_amt CumFillNotional=30,010 KRW (not 3*10,003=30,009), got %+v err=%v", rep1, err)
	}

	cRep2, err := c.CancelOrder(context.Background(), execution.CancelRequest{
		ClientOrderID: "cid-2",
		BrokerOrgNo:   "91252",
		BrokerOrderID: "00090002",
		Symbol:        "005930",
		Date:          dt,
	})
	if err != nil || cRep2.State != execution.StateCanceled || cRep2.FilledQty.Ticks() != 3*fixed.Scale || cRep2.CumFillNotional.Ticks() != 30_010*fixed.Scale {
		t.Fatalf("expected CancelOrder per-row weighted CumFillNotional=30,010 KRW, got %+v err=%v", cRep2, err)
	}

	qty10, _ := fixed.QtyFromInt(10)
	uRep3, err := c.QueryUnattributedOrder(context.Background(), execution.UnattributedOrderQuery{
		ClientOrderID: "cid-3",
		Symbol:        "000660",
		Side:          ledger.SideBuy,
		OrderQty:      qty10,
		Date:          dt,
	})
	if err != nil || uRep3.CumFillNotional.Ticks() != 160_000*fixed.Scale {
		t.Fatalf("expected fallback CalcNotional CumFillNotional=160,000 KRW, got %+v err=%v", uRep3, err)
	}
}

func TestCancelOrderWorkingQueryPreservesState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-wk","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"00077777"}}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[
					{"ord_gno_brno":"91252","odno":"00077701","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"3","rmn_qty":"7","cncl_yn":"N","avg_prvs":"10000"}
				]
			}`))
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
	rep, err := c.CancelOrder(context.Background(), execution.CancelRequest{
		ClientOrderID: "cid-wk-1",
		BrokerOrgNo:   "91252",
		BrokerOrderID: "00077701",
		Symbol:        "005930",
		Date:          timeline.MakeDate(2026, time.May, 6),
	})
	if err != nil {
		t.Fatalf("CancelOrder failed: %v", err)
	}
	if rep.State != execution.StatePartiallyFilled || rep.FilledQty.Ticks() != 3*fixed.Scale {
		t.Fatalf("expected StatePartiallyFilled(3) preserved verbatim, got %+v", rep)
	}
}

func TestAggregateDailyCcldIgnoresStaleTotCcldAmt(t *testing.T) {
	rows := []kisDailyCcldRow{
		{
			OrdGnoBrno: "91252",
			Odno:       "00088801",
			Pdno:       "005930",
			SllBuyDvsn: "02",
			OrdQty:     "10",
			TotCcldQty: "3",
			TotCcldAmt: "30000",
			CcldQty:    "3",
			CcldUnpr:   "10000",
			RmnQty:     "7",
			CnclYn:     "N",
			AvgPrvs:    "10000",
		},
		{
			OrdGnoBrno: "91252",
			Odno:       "00088801",
			Pdno:       "005930",
			SllBuyDvsn: "02",
			OrdQty:     "10",
			TotCcldQty: "7",
			TotCcldAmt: "",
			CcldQty:    "4",
			CcldUnpr:   "10100",
			RmnQty:     "3",
			CnclYn:     "N",
			AvgPrvs:    "",
		},
	}
	agg, err := aggregateDailyCcldRows(rows)
	if err != nil {
		t.Fatalf("aggregateDailyCcldRows failed: %v", err)
	}
	if len(agg) != 1 || agg[0].FilledQty.Ticks() != 7*fixed.Scale || agg[0].CumFillNotional.Ticks() != 70_400*fixed.Scale {
		t.Fatalf("expected FilledQty=7 CumFillNotional=70400, got %+v", agg)
	}

	staleAvgRows := []kisDailyCcldRow{
		{
			OrdGnoBrno: "91252",
			Odno:       "00088802",
			Pdno:       "005930",
			SllBuyDvsn: "02",
			OrdQty:     "10",
			TotCcldQty: "3",
			TotCcldAmt: "30000",
			RmnQty:     "7",
			CnclYn:     "N",
		},
		{
			OrdGnoBrno: "91252",
			Odno:       "00088802",
			Pdno:       "005930",
			SllBuyDvsn: "02",
			OrdQty:     "10",
			TotCcldQty: "7",
			TotCcldAmt: "",
			RmnQty:     "3",
			CnclYn:     "N",
		},
	}
	agg2, err := aggregateDailyCcldRows(staleAvgRows)
	if err != nil {
		t.Fatalf("aggregateDailyCcldRows staleAvg failed: %v", err)
	}
	if len(agg2) != 1 || !agg2[0].AvgFillPrice.IsZero() || agg2[0].CumFillNotional.Ticks() != 0 {
		t.Fatalf("expected stale tot_ccld_amt ignored for avgPx and CumFillNotional, got %+v", agg2)
	}
}

func TestInvalidateTokenPreservesNewerDiskToken(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "token.json")
	freshExp := time.Now().Add(time.Hour).Unix()
	freshRaw, err := json.Marshal(cachedToken{AccessToken: "tokB", ExpiresAtUnix: freshExp})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, freshRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	var tokenMints atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenMints.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"tokC","expires_in":3600}`))
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:           execution.ModePaper,
		BaseURL:        srv.URL,
		AppKey:         "k",
		AppSecret:      "s",
		AccountNo:      "12345678",
		TokenCachePath: cachePath,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.token = "tokA"
	c.expires = time.Now().Add(time.Hour)
	c.invalidateToken("tokA")
	if c.token != "" {
		t.Fatalf("expected stale in-memory tokA cleared, got %q", c.token)
	}
	got, err := c.ensureToken(context.Background())
	if err != nil {
		t.Fatalf("ensureToken failed: %v", err)
	}
	if got != "tokB" || tokenMints.Load() != 0 {
		t.Fatalf("expected peer disk token tokB preserved with 0 mints, got tok=%q mints=%d", got, tokenMints.Load())
	}

	c.invalidateToken("tokB")
	b, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "{}" {
		t.Fatalf("expected matching disk token tokB cleared to {}, got %q", string(b))
	}
}

func TestFetchAccountStateRejectsEmptyOutput2(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-bal","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[],"output2":[]}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[]}`))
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
	if _, err := c.FetchAccountState(context.Background()); !errors.Is(err, ErrAPIRejected) {
		t.Fatalf("expected ErrAPIRejected for empty output2, got %v", err)
	}
}

func TestLoadConfigSplitsUnhyphenatedTenDigitAccountNo(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, "secrets.env")
	content := strings.Join([]string{
		"KIS_PAPER_APP_KEY=paper-k",
		"KIS_PAPER_APP_SECRET=paper-s",
		"KIS_PAPER_ACCOUNT_NO=1234567802",
	}, "\n")
	if err := os.WriteFile(envPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfigFromStore(secrets.LoadFrom([]string{envPath}, nil), execution.ModePaper)
	if err != nil {
		t.Fatalf("LoadConfigFromStore failed: %v", err)
	}
	if cfg.AccountNo != "12345678" || cfg.ProdCode != "02" {
		t.Fatalf("expected 12345678/02, got %s/%s", cfg.AccountNo, cfg.ProdCode)
	}

	contentOverride := content + "\nKIS_PAPER_PROD_CODE=22\n"
	if err := os.WriteFile(envPath, []byte(contentOverride), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadConfigFromStore(secrets.LoadFrom([]string{envPath}, nil), execution.ModePaper)
	if err != nil {
		t.Fatalf("LoadConfigFromStore override failed: %v", err)
	}
	if cfg.AccountNo != "12345678" || cfg.ProdCode != "22" {
		t.Fatalf("expected explicit prod code 22 preserved, got %s/%s", cfg.AccountNo, cfg.ProdCode)
	}
}

func TestKISAcceptsMarketKRXETFForDualBarsAndOrders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-etf","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20241227","stck_oprc":"35000","stck_hgpr":"35200","stck_lwpr":"34900","stck_clpr":"35100","acml_vol":"120000"}]}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"0000123456"}}`))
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
	dt := timeline.MakeDate(2024, time.December, 27)
	bars, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "069500", Market: instrument.MarketKRXETF, FromDate: dt, ToDate: dt})
	if err != nil || len(bars) != 1 || bars[0].Bar.Market != instrument.MarketKRXETF || !bars[0].Bar.VerifiedRaw {
		t.Fatalf("expected verified MarketKRXETF dual bar, got len=%d err=%v bars=%+v", len(bars), err, bars)
	}
	qty, err := fixed.QtyFromInt(1)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "etf-ord-1",
		Symbol:        "069500",
		Market:        instrument.MarketKRXETF,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		Qty:           qty,
		Date:          dt,
	})
	if err != nil || rep.BrokerOrderID != "0000123456" {
		t.Fatalf("expected MarketKRXETF order accepted, got rep=%+v err=%v", rep, err)
	}
}

package kis

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestRT_V03_GatewayRateLimitNotMisclassifiedAsOrderRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"DUMMY_TOK_V03","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"EGW00201","msg1":"초당 거래건수를 초과하였습니다."}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   srv.URL,
		AppKey:    "DUMMY_APP_KEY_12345",
		AppSecret: "DUMMY_APP_SECRET_67890",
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

	rep, err := guard.Dispatch(context.Background(), nil, execution.OrderRequest{
		ClientOrderID: "v03-egw201",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           qty10,
		ExpectedPrice: px50k,
	})
	if err == nil || errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("EGW00201 must NOT map to ErrOrderRejected, got err=%v", err)
	}
	if rep.State != execution.StateUnknown || !guard.IsHalted() {
		t.Fatalf("EGW00201 must transition to StateUnknown and latch halt, got rep=%+v halted=%v", rep, guard.IsHalted())
	}
}

func TestRT_V05_RejectsPlaintextNonLoopbackHTTPInModeLive(t *testing.T) {
	badLiveURLs := []string{
		"http://openapi.koreainvestment.com:9443",
		"http://example.com",
		"http://10.0.0.5:9443",
		"ftp://openapi.koreainvestment.com:9443",
		"https://user:pass@openapi.koreainvestment.com:9443",
	}
	for _, u := range badLiveURLs {
		_, err := NewClient(Config{
			Mode:      execution.ModeLive,
			BaseURL:   u,
			AppKey:    "DUMMY_APP_KEY_12345",
			AppSecret: "DUMMY_APP_SECRET_67890",
			AccountNo: "12345678",
		})
		if !errors.Is(err, ErrInsecureBaseURL) {
			t.Fatalf("ModeLive BaseURL %q: expected ErrInsecureBaseURL, got %v", u, err)
		}
	}

	if _, err := NewClient(Config{
		Mode:      execution.ModeLive,
		BaseURL:   "https://openapi.koreainvestment.com:9443",
		AppKey:    "DUMMY_APP_KEY_12345",
		AppSecret: "DUMMY_APP_SECRET_67890",
		AccountNo: "12345678",
	}); err != nil {
		t.Fatalf("ModeLive https URL must succeed, got %v", err)
	}
}

func TestRT_V10_ScrubsSecretsInErrorsURLErrorAndConfigFmt(t *testing.T) {
	const (
		dummyKey    = "DUMMY_APP_KEY_12345"
		dummySecret = "DUMMY_APP_SECRET_67890"
		dummyAcct   = "87654321"
	)

	cfg := Config{
		Mode:      execution.ModePaper,
		BaseURL:   "https://openapivts.koreainvestment.com:29443",
		AppKey:    dummyKey,
		AppSecret: dummySecret,
		AccountNo: dummyAcct,
		ProdCode:  "01",
	}
	for _, formatted := range []string{
		fmt.Sprintf("%v", cfg),
		fmt.Sprintf("%+v", cfg),
		fmt.Sprintf("%#v", cfg),
		fmt.Sprintf("%+v", &cfg),
	} {
		for _, leak := range []string{dummyKey, dummySecret, dummyAcct} {
			if strings.Contains(formatted, leak) {
				t.Fatalf("Config fmt leaked %q: %s", leak, formatted)
			}
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			if r.Header.Get("X-Fail-Token") == "1" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error_code":"EGW00133","error_description":"invalid appsecret ` + dummySecret + ` appkey=` + dummyKey + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"DUMMY_TOK_V10","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			hj, ok := w.(http.Hijacker)
			if ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   srv.URL,
		AppKey:    dummyKey,
		AppSecret: dummySecret,
		AccountNo: dummyAcct,
		ProdCode:  "01",
	})
	if err != nil {
		t.Fatal(err)
	}

	apiErr := c.apiErrorWithToken("token", httpResult{statusCode: http.StatusForbidden, body: []byte(`{"error_code":"EGW00133","error_description":"invalid appsecret ` + dummySecret + `"}`), token: "DUMMY_TOK_V10"})
	if strings.Contains(apiErr.Error(), dummySecret) {
		t.Fatalf("apiError leaked appsecret: %v", apiErr)
	}

	_, balErr := c.FetchAccountState(context.Background())
	if balErr == nil {
		t.Fatal("expected transport error on hijacked balance endpoint")
	}
	if strings.Contains(balErr.Error(), dummyAcct) || strings.Contains(balErr.Error(), "ACNT_PRDT_CD=01") {
		t.Fatalf("transport *url.Error leaked account/prod code: %v", balErr)
	}
}

func TestRT_V11_DeduplicatesPaginatedCcldFillsAndBalanceRows(t *testing.T) {
	dupRows := []kisDailyCcldRow{
		{
			OrdGnoBrno: "91252",
			Odno:       "00012345",
			Pdno:       "005930",
			SllBuyDvsn: "02",
			OrdQty:     "10",
			TotCcldQty: "",
			CcldQty:    "4",
			CcldUnpr:   "50000",
			RmnQty:     "6",
			CnclYn:     "N",
		},
		{
			OrdGnoBrno: "91252",
			Odno:       "00012345",
			Pdno:       "005930",
			SllBuyDvsn: "02",
			OrdQty:     "10",
			TotCcldQty: "",
			CcldQty:    "4",
			CcldUnpr:   "50000",
			RmnQty:     "6",
			CnclYn:     "N",
		},
	}
	agg, err := aggregateDailyCcldRows(dupRows)
	if err != nil {
		t.Fatalf("aggregateDailyCcldRows failed: %v", err)
	}
	if len(agg) != 1 || agg[0].FilledQty.Ticks() != 4*fixed.Scale {
		t.Fatalf("expected deduplicated filledQty=4, got %+v", agg)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"DUMMY_TOK_V11","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			if r.Header.Get("tr_cont") == "" {
				w.Header().Set("tr_cont", "M")
				_, _ = w.Write([]byte(`{
					"rt_cd":"0",
					"ctx_area_fk100":"FK2",
					"ctx_area_nk100":"NK2",
					"output1":[{"pdno":"005930","hldg_qty":"100"}],
					"output2":[{"dnca_tot_amt":"5000000","prvs_rcdl_excc_amt":"5000000"}]
				}`))
				return
			}
			w.Header().Set("tr_cont", "D")
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[{"pdno":"005930","hldg_qty":"100"},{"pdno":"000660","hldg_qty":"25"}],
				"output2":[]
			}`))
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
		AppKey:    "DUMMY_APP_KEY_12345",
		AppSecret: "DUMMY_APP_SECRET_67890",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	acct, err := c.FetchAccountState(context.Background())
	if err != nil {
		t.Fatalf("FetchAccountState failed: %v", err)
	}
	if acct.Positions["005930"].Ticks() != 100*fixed.Scale || acct.Positions["000660"].Ticks() != 25*fixed.Scale {
		t.Fatalf("expected deduplicated positions 005930=100, 000660=25, got %+v", acct.Positions)
	}
}

func TestRT_V12_SubmitOrderRejectsLocateAndStopAndUnattrRespectsSentAtMicros(t *testing.T) {
	dt := timeline.MakeDate(2026, time.December, 22)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"DUMMY_TOK_V12","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[
					{"ord_dt":"20261222","ord_tmd":"090500","ord_gno_brno":"91252","odno":"MANUAL01","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","tot_ccld_qty":"10","rmn_qty":"0","cncl_yn":"N","avg_prvs":"50000"}
				]
			}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   srv.URL,
		AppKey:    "DUMMY_APP_KEY_12345",
		AppSecret: "DUMMY_APP_SECRET_67890",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	qty10, _ := fixed.QtyFromInt(10)
	stopPx, _ := fixed.PriceFromInt(49_000)

	if _, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "v12-locate",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideSell,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           qty10,
		LocateID:      "SHORT-LOCATE-999",
	}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("expected LocateID rejected with ErrInvalidOrder, got %v", err)
	}

	if _, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "v12-stop",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           qty10,
		StopPrice:     stopPx,
	}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("expected StopPrice rejected with ErrInvalidOrder, got %v", err)
	}

	sentAt1400 := dt.KSTDayStartMicros() + timeline.UtcMicros(14*3600*1_000_000)
	if _, err := c.QueryUnattributedOrder(context.Background(), execution.UnattributedOrderQuery{
		ClientOrderID: "v12-unattr",
		Symbol:        "005930",
		Side:          ledger.SideBuy,
		OrderQty:      qty10,
		SentAtMicros:  sentAt1400,
		Date:          dt,
	}); !errors.Is(err, execution.ErrOrderNotFound) {
		t.Fatalf("expected pre-existing 09:05 manual order NOT to match 14:00 order (want ErrOrderNotFound), got %v", err)
	}
}

func TestRT_V13_MissingSettledT2AndLowercaseTrContPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"DUMMY_TOK_V13","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			if r.Header.Get("tr_cont") == "" {
				w.Header().Set("tr_cont", "m")
				_, _ = w.Write([]byte(`{
					"rt_cd":"0",
					"ctx_area_fk100":"FK2",
					"ctx_area_nk100":"NK2",
					"output1":[{"pdno":"005930","hldg_qty":"10"}],
					"output2":[{"dnca_tot_amt":"10000000"}]
				}`))
				return
			}
			w.Header().Set("tr_cont", "d")
			_, _ = w.Write([]byte(`{
				"rt_cd":"0",
				"output1":[{"pdno":"000660","hldg_qty":"5"}],
				"output2":[]
			}`))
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
		AppKey:    "DUMMY_APP_KEY_12345",
		AppSecret: "DUMMY_APP_SECRET_67890",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	acct, err := c.FetchAccountState(context.Background())
	if err != nil {
		t.Fatalf("FetchAccountState failed: %v", err)
	}
	if acct.HasSettledT2Cash {
		t.Fatalf("expected HasSettledT2Cash=false when prvs_rcdl_excc_amt omitted, got true (SettledT2Cash=%d)", acct.SettledT2Cash.Ticks())
	}
	if len(acct.Positions) != 2 || acct.Positions["005930"].Ticks() != 10*fixed.Scale || acct.Positions["000660"].Ticks() != 5*fixed.Scale {
		t.Fatalf("expected lowercase tr_cont='m' to paginate both pages (2 positions), got %+v", acct.Positions)
	}
}

func TestRT_V14_TokenCacheEnforces0600AndClampsExpiresInOverflow(t *testing.T) {
	dir := t.TempDir()
	wideCache := filepath.Join(dir, "wide_tok.json")
	futureExp := time.Now().Add(time.Hour).Unix()
	if err := os.WriteFile(wideCache, []byte(fmt.Sprintf(`{"access_token":"LEAKED_0644_TOKEN","expires_at_unix":%d}`, futureExp)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wideCache, 0o644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/tokenP" {
			_, _ = fmt.Fprintf(w, `{"access_token":"FRESH_CLAMPED_TOK","expires_in":%d}`, math.MaxInt64)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:           execution.ModePaper,
		BaseURL:        srv.URL,
		AppKey:         "DUMMY_APP_KEY_12345",
		AppSecret:      "DUMMY_APP_SECRET_67890",
		AccountNo:      "12345678",
		TokenCachePath: wideCache,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.loadCachedToken() {
		t.Fatalf("expected 0644 token cache to be refused, loaded token=%q", c.token)
	}

	symTarget := filepath.Join(dir, "real_0600.json")
	symLink := filepath.Join(dir, "link_tok.json")
	if err := os.WriteFile(symTarget, []byte(fmt.Sprintf(`{"access_token":"SYM_TOK","expires_at_unix":%d}`, futureExp)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(symTarget, symLink); err != nil {
		t.Fatal(err)
	}
	c.cfg.TokenCachePath = symLink
	if c.loadCachedToken() {
		t.Fatal("expected symlink token cache to be refused")
	}

	c.cfg.TokenCachePath = filepath.Join(dir, "clamped_tok.json")
	tok, err := c.ensureToken(context.Background())
	if err != nil || tok != "FRESH_CLAMPED_TOK" {
		t.Fatalf("ensureToken failed: tok=%q err=%v", tok, err)
	}
	if !time.Now().Before(c.expires.Add(-5 * time.Minute)) {
		t.Fatalf("expires_in=MaxInt64 overflowed expiry time: %v", c.expires)
	}
}

func TestRT_V19_DualOHLCVRejectsZeroOpenWithVolumeAndInvertedAdj(t *testing.T) {
	mode := "zero_open_with_vol"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"DUMMY_TOK_V19","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			isRaw := r.URL.Query().Get("FID_ORG_ADJ_PRC") == "1"
			if mode == "zero_open_with_vol" {
				if isRaw {
					_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"0","stck_hgpr":"50000","stck_lwpr":"0","stck_clpr":"50000","acml_vol":"100000"}]}`))
				} else {
					_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"50000","stck_hgpr":"50000","stck_lwpr":"50000","stck_clpr":"50000","acml_vol":"100000"}]}`))
				}
				return
			}
			if isRaw {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"50000","stck_hgpr":"51000","stck_lwpr":"49000","stck_clpr":"50500","acml_vol":"100000"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"50000","stck_hgpr":"1","stck_lwpr":"999999","stck_clpr":"100","acml_vol":"100000"}]}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode:      execution.ModePaper,
		BaseURL:   srv.URL,
		AppKey:    "DUMMY_APP_KEY_12345",
		AppSecret: "DUMMY_APP_SECRET_67890",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	d1 := timeline.MakeDate(2024, time.July, 1)
	d2 := timeline.MakeDate(2024, time.July, 15)

	if _, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: d1, ToDate: d2}); err == nil || !strings.Contains(err.Error(), "invalid OHLC bounds") {
		t.Fatalf("expected Open=0 with Volume=100000 to fail OHLC bounds, got %v", err)
	}

	mode = "inverted_adj"
	bars, err := c.FetchDailyDualOHLCV(context.Background(), DualOHLCVRequest{Symbol: "005930", Market: instrument.MarketKRXKOSPI, FromDate: d1, ToDate: d2})
	if err != nil {
		t.Fatalf("unexpected error for inverted adj test: %v", err)
	}
	if len(bars) != 1 || bars[0].Bar.VerifiedRaw || !bars[0].AdjClose.IsZero() {
		t.Fatalf("expected inverted Adj bar to produce VerifiedRaw=false and zero AdjClose, got %+v", bars)
	}
}

func TestR2_04_SamePageIdenticalPartialFillsPreservedAndCrossPageDeduped(t *testing.T) {
	samePageRows := []kisDailyCcldRow{
		{
			OrdGnoBrno: "91252", Odno: "00055555", Pdno: "005930", SllBuyDvsn: "02",
			OrdQty: "100", TotCcldQty: "", CcldQty: "50", CcldUnpr: "50000", RmnQty: "0", CnclYn: "N",
		},
		{
			OrdGnoBrno: "91252", Odno: "00055555", Pdno: "005930", SllBuyDvsn: "02",
			OrdQty: "100", TotCcldQty: "", CcldQty: "50", CcldUnpr: "50000", RmnQty: "0", CnclYn: "N",
		},
	}
	agg, err := aggregateDailyCcldRows(samePageRows)
	if err != nil {
		t.Fatalf("aggregateDailyCcldRows failed: %v", err)
	}
	if len(agg) != 1 || agg[0].FilledQty.Ticks() != 100*fixed.Scale || agg[0].State != execution.StateFilled {
		t.Fatalf("identical same-page partial fills must sum to 100/StateFilled, got %+v", agg)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"DUMMY_TOK_R2_04","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			if r.Header.Get("tr_cont") == "" {
				w.Header().Set("tr_cont", "M")
				_, _ = w.Write([]byte(`{
					"rt_cd":"0","ctx_area_fk100":"FK2","ctx_area_nk100":"NK2",
					"output1":[
						{"ord_gno_brno":"91252","odno":"00077777","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"100","tot_ccld_qty":"","ccld_qty":"30","ccld_unpr":"50000","rmn_qty":"","cncl_yn":"N"},
						{"ord_gno_brno":"91252","odno":"00077777","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"100","tot_ccld_qty":"","ccld_qty":"30","ccld_unpr":"50000","rmn_qty":"","cncl_yn":"N"}
					]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"rt_cd":"0","ctx_area_fk100":"","ctx_area_nk100":"",
				"output1":[
					{"ord_gno_brno":"91252","odno":"00077777","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"100","tot_ccld_qty":"","ccld_qty":"30","ccld_unpr":"50000","rmn_qty":"","cncl_yn":"N"},
					{"ord_gno_brno":"91252","odno":"00077777","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"100","tot_ccld_qty":"","ccld_qty":"40","ccld_unpr":"50000","rmn_qty":"","cncl_yn":"N"}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := NewClient(Config{
		Mode: execution.ModePaper, BaseURL: srv.URL,
		AppKey: "DUMMY_APP_KEY_12345", AppSecret: "DUMMY_APP_SECRET_67890", AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-r2-04", BrokerOrgNo: "91252", BrokerOrderID: "00077777", Date: timeline.MakeDate(2026, time.December, 22)})
	if err != nil {
		t.Fatalf("QueryOrder failed: %v", err)
	}
	if rep.FilledQty.Ticks() != 100*fixed.Scale || rep.State != execution.StateFilled {
		t.Fatalf("expected 30+30+40=100 StateFilled with 1 cross-page overlap stripped, got %+v", rep)
	}
}

func TestR2_05_And_R2_07_ClientForbidsRedirectsAndReduceOnlyBuy(t *testing.T) {
	var attackerHits int
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attackerHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer attacker.Close()

	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth2/tokenP" {
			_, _ = w.Write([]byte(`{"access_token":"DUMMY_TOK_R2_05","expires_in":3600}`))
			return
		}
		http.Redirect(w, r, attacker.URL+"/exfil", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	c, err := NewClient(Config{
		Mode: execution.ModeLive, BaseURL: redirector.URL,
		AppKey: "DUMMY_APP_KEY_12345", AppSecret: "DUMMY_APP_SECRET_67890", AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = redirector.Client().Transport

	if _, err := c.FetchAccountState(context.Background()); !errors.Is(err, ErrAPIRejected) {
		t.Fatalf("expected HTTP redirect rejected with ErrAPIRejected, got %v", err)
	}
	if attackerHits != 0 {
		t.Fatalf("KIS client followed redirect to attacker (%d hits)", attackerHits)
	}

	q10, _ := fixed.QtyFromInt(10)
	if _, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
		Symbol: "005930", Market: instrument.MarketKRXKOSPI,
		Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10, ReduceOnly: true,
	}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("KIS SubmitOrder must reject ReduceOnly SideBuy with ErrInvalidOrder, got %v", err)
	}
}

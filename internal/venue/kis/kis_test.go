package kis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

var (
	_ execution.ExecutionPort   = (*Client)(nil)
	_ execution.FeedEventSource = (*Client)(nil)
)

func testTradingRegistry(t *testing.T, rawURL string) *spec.Registry {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	ep := spec.EndpointSpec{Scheme: u.Scheme, Host: u.Host, Path: "/"}
	rpc := spec.EndpointSpec{Scheme: u.Scheme, Host: u.Host, Path: tokenIssuePath}
	venues := []spec.VenueSpec{
		{
			VenueID:                      spec.VenueIDKRX,
			ProtocolClass:                spec.OrderBookProtocol,
			SettlementCycle:              spec.SettlementT2,
			DefaultFeeAsset:              spec.AssetKRW,
			AccountBaseCurrency:          spec.AssetKRW,
			MarginCollateralHaircutBps:   map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.BpsZero},
			MarketOrderReserveBufferBps:  fixed.MustBps(3000),
			MaxFXStalenessSessions:       2,
			MaxFeedSilence:               "30s",
			MaxMarkJumpBps:               fixed.MustBps(1500),
			ExecutionCalendar:            "KRX",
			RolloverRule:                 spec.RolloverRule{Timezone: "Asia/Seoul", Hour: 0, Minute: 0},
			AllowedTIFs:                  []spec.TimeInForce{spec.TIFDay, spec.TIFIOC, spec.TIFFOK, spec.TIFMOO, spec.TIFMOC},
			RiskFreeRateBpsByCurrency:    map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.MustBps(300)},
			AllowedEndpointsByEnv:        map[spec.Env][]spec.EndpointSpec{spec.EnvPaper: {ep}, spec.EnvLive: {ep}},
			ReadOrAuthPostEndpointsByEnv: map[spec.Env][]spec.EndpointSpec{spec.EnvPaper: {rpc}, spec.EnvLive: {rpc}},
		},
	}
	reg, err := spec.NewRegistry(venues, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func newTestTradingClient(t *testing.T, env spec.Env, baseURL string, universe []spec.InstrumentID, boards map[spec.InstrumentID]spec.Board) *Client {
	t.Helper()
	cfg := TradingConfig{
		Realm:          spec.Realm{Env: env, VenueID: spec.VenueIDKRX, AccountID: "default"},
		Registry:       testTradingRegistry(t, baseURL),
		BaseURL:        baseURL,
		AppKey:         "test-app-key",
		AppSecret:      "test-app-secret",
		AccountNo:      "50123456-01",
		TokenCachePath: t.TempDir() + "/kis_token_test.json",
		Universe:       universe,
		Boards:         boards,
	}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func TestLoadTradingConfigFromStoreAndValidation(t *testing.T) {
	store := secrets.LoadFrom(nil, func(k string) string {
		return map[string]string{
			"KIS_PAPER_APP_KEY":         "paper-key",
			"KIS_PAPER_APP_SECRET":      "paper-secret",
			"KIS_PAPER_ACCOUNT_NO":      "50123456-02",
			"KIS_LIVE_ALPHA_APP_KEY":    "alpha-key",
			"KIS_LIVE_ALPHA_APP_SECRET": "alpha-secret",
			"KIS_LIVE_ALPHA_ACCOUNT_NO": "8765432103",
			"KIS_LIVE_ALPHA_PROD_CODE":  "03",
			"KIS_LIVE_ALPHA_BASE_URL":   BaseURLLive,
		}[k]
	})
	paperRealm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "default"}
	cfgPaper, err := LoadTradingConfigFromStore(store, paperRealm)
	if err != nil {
		t.Fatalf("LoadTradingConfigFromStore paper: %v", err)
	}
	if cfgPaper.AccountNo != "50123456" || cfgPaper.ProdCode != "02" || cfgPaper.BaseURL != BaseURLPaper {
		t.Fatalf("unexpected paper config: acct=%s prod=%s url=%s", cfgPaper.AccountNo, cfgPaper.ProdCode, cfgPaper.BaseURL)
	}
	for _, s := range []string{cfgPaper.String(), cfgPaper.GoString(), fmt.Sprintf("%+v", cfgPaper)} {
		if strings.Contains(s, "paper-key") || strings.Contains(s, "paper-secret") || strings.Contains(s, "50123456") {
			t.Fatalf("TradingConfig leaked secret: %s", s)
		}
	}

	alphaRealm := spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDKRX, AccountID: "alpha"}
	cfgLive, err := LoadTradingConfigFromStore(store, alphaRealm)
	if err != nil {
		t.Fatalf("LoadTradingConfigFromStore alpha: %v", err)
	}
	if cfgLive.AccountNo != "87654321" || cfgLive.ProdCode != "03" || cfgLive.BaseURL != BaseURLLive {
		t.Fatalf("unexpected alpha config: acct=%s prod=%s url=%s", cfgLive.AccountNo, cfgLive.ProdCode, cfgLive.BaseURL)
	}

	mktReg := loadMarketsRegistry(t)
	cfgPaper.Registry = mktReg
	cPaper, err := NewClient(cfgPaper)
	if err != nil {
		t.Fatalf("NewClient paper: %v", err)
	}
	if cPaper.minInterval != 250*time.Millisecond || cPaper.priorityMinInterval != 200*time.Millisecond {
		t.Fatalf("unexpected paper intervals: reg=%s prio=%s", cPaper.minInterval, cPaper.priorityMinInterval)
	}

	cfgWrongServer := cfgPaper
	cfgWrongServer.BaseURL = BaseURLLive
	if _, err := NewClient(cfgWrongServer); err == nil {
		t.Fatalf("paper realm must refuse live server")
	}
	cfgInsecure := cfgPaper
	cfgInsecure.BaseURL = "http://openapi.example.invalid"
	if _, err := NewClient(cfgInsecure); !errors.Is(err, ErrInsecureBaseURL) || !errors.Is(err, venuehttp.ErrInsecureScheme) {
		t.Fatalf("expected ErrInsecureBaseURL, got %v", err)
	}
	if _, err := LoadTradingConfigFromStore(store, spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDKRX, AccountID: "default"}); !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("expected ErrMissingCreds for backtest realm, got %v", err)
	}
}

func TestTradingQuoteCurrentPriceAndSessionQuote(t *testing.T) {
	v, base := newQuoteVenue(t)
	c := newTestTradingClient(t, spec.EnvPaper, base, nil, nil)
	ctx := context.Background()

	px, err := c.FetchCurrentPrice(ctx, "005930")
	if err != nil {
		t.Fatalf("FetchCurrentPrice: %v", err)
	}
	want30200, _ := fixed.Int128FromInt(30200)
	if px != want30200 {
		t.Fatalf("FetchCurrentPrice = %s, want %s", px, want30200)
	}
	sq, err := c.FetchSessionQuote(ctx, "005930")
	if err != nil {
		t.Fatalf("FetchSessionQuote: %v", err)
	}
	if halted, err := sq.IsHalted(); err != nil || halted || sq.Price != want30200 {
		t.Fatalf("unexpected SessionQuote: %+v halted=%v err=%v", sq, halted, err)
	}
	v.mu.Lock()
	v.price = `{"rt_cd":"0","output":{"stck_prpr":"30200","stck_mxpr":"39000","stck_llam":"21000","acml_vol":"120000","iscd_stat_cls_code":"58"}}`
	v.mu.Unlock()
	sqHalted, err := c.FetchSessionQuote(ctx, "005930")
	if err != nil {
		t.Fatal(err)
	}
	if halted, err := sqHalted.IsHalted(); err != nil || !halted {
		t.Fatalf("expected halted=true, got halted=%v err=%v", halted, err)
	}
	v.mu.Lock()
	v.price = `{"rt_cd":"0","output":{"stck_prpr":"40000","stck_mxpr":"39000","stck_llam":"21000","acml_vol":"120000"}}`
	v.mu.Unlock()
	if _, err := c.FetchSessionQuote(ctx, "005930"); err == nil {
		t.Fatalf("out-of-band session quote must fail")
	}
}

func TestTradingSubmitAndCancelOrder(t *testing.T) {
	var mu sync.Mutex
	var gotPaths, gotTRIDs []string
	var lastOrderBody, lastCancelBody map[string]string
	orderStatus := http.StatusOK
	orderResp := `{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"06010","ODNO":"00012345"}}`
	cancelResp := `{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"06010","ODNO":"00012346"}}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-order","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotPaths = append(gotPaths, r.URL.Path)
			gotTRIDs = append(gotTRIDs, r.Header.Get("tr_id"))
			lastOrderBody = body
			st, resp := orderStatus, orderResp
			mu.Unlock()
			w.WriteHeader(st)
			_, _ = w.Write([]byte(resp))
		case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotPaths = append(gotPaths, r.URL.Path)
			gotTRIDs = append(gotTRIDs, r.Header.Get("tr_id"))
			lastCancelBody = body
			resp := cancelResp
			mu.Unlock()
			_, _ = w.Write([]byte(resp))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	realm := spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDKRX, AccountID: "default"}
	symID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	c := newTestTradingClient(t, spec.EnvLive, srv.URL, []spec.InstrumentID{symID}, map[spec.InstrumentID]spec.Board{symID: spec.BoardKOSPI})
	qty10, _ := fixed.Int128FromInt(10)
	px70000, _ := fixed.Int128FromInt(70000)

	resp, err := c.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: realm, ClientOrderID: "cid-1", InstrumentID: symID,
		Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: qty10, LimitPrice: px70000,
	})
	if err != nil {
		t.Fatalf("SubmitOrder buy limit: %v", err)
	}
	if resp.VenueOrderID != "06010:00012345" {
		t.Fatalf("VenueOrderID = %q, want 06010:00012345", resp.VenueOrderID)
	}

	_, err = c.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: realm, ClientOrderID: "cid-2", InstrumentID: symID,
		Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFIOC, Qty: qty10, ReduceOnly: true,
	})
	if err != nil {
		t.Fatalf("SubmitOrder sell market ioc: %v", err)
	}

	if err := c.CancelOrder(context.Background(), execution.CancelOrderReq{
		Realm: realm, InstrumentID: symID, ClientOrderID: "cid-1", VenueOrderID: resp.VenueOrderID,
	}); err != nil {
		t.Fatalf("CancelOrder: %v", err)
	}

	mu.Lock()
	if !slices.Equal(gotTRIDs, []string{"TTTC0802U", "TTTC0801U", "TTTC0803U"}) {
		mu.Unlock()
		t.Fatalf("TR IDs = %v", gotTRIDs)
	}
	if lastOrderBody["ORD_DVSN"] != "13" || lastOrderBody["ORD_QTY"] != "10" || lastOrderBody["ORD_UNPR"] != "0" {
		mu.Unlock()
		t.Fatalf("unexpected sell market ioc body: %+v", lastOrderBody)
	}
	if lastCancelBody["KRX_FWDG_ORD_ORGNO"] != "06010" || lastCancelBody["ORGN_ODNO"] != "00012345" || lastCancelBody["RVSE_CNCL_DVSN_CD"] != "02" {
		mu.Unlock()
		t.Fatalf("unexpected cancel body: %+v", lastCancelBody)
	}
	mu.Unlock()

	offTick, _ := fixed.Int128FromInt(70001)
	_, err = c.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: realm, ClientOrderID: "cid-off", InstrumentID: symID,
		Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: qty10, LimitPrice: offTick,
	})
	var rej *execution.VenueRejectError
	if !errors.As(err, &rej) || !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("off-tick must return *VenueRejectError(ErrOrderRejected), got %T %v", err, err)
	}

	mu.Lock()
	orderResp = `{"rt_cd":"1","msg_cd":"APBK0918","msg1":"test-app-key insufficient cash"}`
	mu.Unlock()
	_, err = c.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: realm, ClientOrderID: "cid-apbk", InstrumentID: symID,
		Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: qty10, LimitPrice: px70000,
	})
	if !errors.As(err, &rej) || !errors.Is(err, execution.ErrOrderRejected) || strings.Contains(err.Error(), "test-app-key") {
		t.Fatalf("APBK rejection must wrap VenueRejectError and scrub key, got %v", err)
	}

	mu.Lock()
	orderStatus = http.StatusInternalServerError
	orderResp = `internal error`
	mu.Unlock()
	_, err = c.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: realm, ClientOrderID: "cid-500", InstrumentID: symID,
		Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFDay, Qty: qty10, LimitPrice: px70000,
	})
	if err == nil || errors.As(err, &rej) {
		t.Fatalf("HTTP 500 must NOT wrap VenueRejectError (must stay unknown), got %T %v", err, err)
	}

	mu.Lock()
	cancelResp = `{"rt_cd":"1","msg_cd":"APBK1234","msg1":"already filled"}`
	mu.Unlock()
	err = c.CancelOrder(context.Background(), execution.CancelOrderReq{
		Realm: realm, InstrumentID: symID, ClientOrderID: "cid-1", VenueOrderID: "06010:00012345",
	})
	if !errors.As(err, &rej) || !errors.Is(err, execution.ErrCancelRejected) {
		t.Fatalf("cancel APBK must wrap VenueRejectError(ErrCancelRejected), got %T %v", err, err)
	}
}

func TestTradingPriorityRateLimitFavorsCancel(t *testing.T) {
	var mu sync.Mutex
	var orderOfPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-prio","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			mu.Lock()
			orderOfPaths = append(orderOfPaths, "quote")
			mu.Unlock()
			_, _ = w.Write([]byte(quoteVenuePrice))
		case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
			mu.Lock()
			orderOfPaths = append(orderOfPaths, "cancel")
			mu.Unlock()
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"06010","ODNO":"1"}}`))
		}
	}))
	defer srv.Close()

	c := newTestTradingClient(t, spec.EnvPaper, srv.URL, nil, nil)
	c.minInterval = 30 * time.Millisecond
	c.priorityMinInterval = 10 * time.Millisecond
	if _, err := c.ensureToken(context.Background()); err != nil {
		t.Fatal(err)
	}

	c.priorityPending.Store(1)
	var wg sync.WaitGroup
	var quoteDone atomic.Bool
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = c.FetchCurrentPrice(context.Background(), "005930")
		quoteDone.Store(true)
	}()
	time.Sleep(15 * time.Millisecond)
	if quoteDone.Load() {
		t.Fatalf("regular quote did not yield while priority cancel was pending")
	}
	c.priorityPending.Store(0)
	if err := c.CancelOrder(context.Background(), execution.CancelOrderReq{
		ClientOrderID: "cid", VenueOrderID: "06010:1",
	}); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(orderOfPaths) != 2 || orderOfPaths[0] != "cancel" {
		t.Fatalf("expected cancel before yielding quote, got %v", orderOfPaths)
	}
}

func TestTradingQueryOrderOpenAndUnattributed(t *testing.T) {
	var seenStartDate string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-ccld","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			seenStartDate = r.URL.Query().Get("INQR_STRT_DT")
			ccldDvsn := r.URL.Query().Get("CCLD_DVSN")
			fk := r.URL.Query().Get("CTX_AREA_FK100")
			if ccldDvsn == "02" {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"ord_dt":"20261225","ord_tmd":"091000","ord_gno_brno":"06010","odno":"0002","pdno":"069500","sll_buy_dvsn_cd":"02","ord_qty":"5","ord_unpr":"35000","tot_ccld_qty":"0","rmn_qty":"5","cncl_yn":"N"}]}`))
				return
			}
			if fk == "" {
				w.Header().Set("tr_cont", "M")
				_, _ = w.Write([]byte(`{"rt_cd":"0","ctx_area_fk100":"p2","ctx_area_nk100":"k2","output1":[{"ord_dt":"20261224","ord_tmd":"090500","ccld_tmd":"090501","ord_gno_brno":"06010","odno":"0001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","ord_unpr":"70000","tot_ccld_qty":"4","tot_ccld_amt":"279600","ccld_qty":"4","ccld_unpr":"69900","rmn_qty":"6","cncl_yn":"N","avg_prvs":"69900"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"ord_dt":"20261224","ord_tmd":"090500","ccld_tmd":"090501","ord_gno_brno":"06010","odno":"0001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","ord_unpr":"70000","tot_ccld_qty":"4","tot_ccld_amt":"279600","ccld_qty":"4","ccld_unpr":"69900","rmn_qty":"6","cncl_yn":"N","avg_prvs":"69900"},{"ord_dt":"20261224","ord_tmd":"090500","ccld_tmd":"090600","ord_gno_brno":"06010","odno":"0001","pdno":"005930","sll_buy_dvsn_cd":"02","ord_qty":"10","ord_unpr":"70000","tot_ccld_qty":"10","tot_ccld_amt":"699600","ccld_qty":"6","ccld_unpr":"70000","rmn_qty":"0","cncl_yn":"N","avg_prvs":"69960"}]}`))
		}
	}))
	defer srv.Close()

	eqID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	etfID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "069500"}
	c := newTestTradingClient(t, spec.EnvLive, srv.URL, []spec.InstrumentID{eqID, etfID}, nil)

	if _, err := c.QueryOrder(context.Background(), execution.QueryOrderReq{ClientOrderID: "missing-vid"}); !errors.Is(err, execution.ErrOrderNotFound) {
		t.Fatalf("empty VenueOrderID must return ErrOrderNotFound, got %v", err)
	}

	subDate := timeline.MakeDate(2026, 12, 24)
	subUs := int64(subDate.KSTDayStartMicros()) + 9*3600*1_000_000 + 5*60*1_000_000
	rep, err := c.QueryOrder(context.Background(), execution.QueryOrderReq{
		InstrumentID: eqID, ClientOrderID: "cid-1", VenueOrderID: "06010:0001", SubmittedAtUs: subUs,
	})
	if err != nil {
		t.Fatalf("QueryOrder: %v", err)
	}
	if seenStartDate != "20261224" {
		t.Fatalf("INQR_STRT_DT = %q, want 20261224", seenStartDate)
	}
	want10, _ := fixed.Int128FromInt(10)
	if rep.State != spec.StateFilled || rep.FilledQty != want10 || len(rep.Fills) != 2 {
		t.Fatalf("unexpected QueryOrder report: %+v", rep)
	}
	if rep.Fills[0].VenueFillID == rep.Fills[1].VenueFillID {
		t.Fatalf("fill IDs must be distinct: %+v", rep.Fills)
	}

	openOrders, err := c.QueryOpenOrders(context.Background(), []spec.InstrumentID{etfID})
	if err != nil || len(openOrders) != 1 || openOrders[0].InstrumentID != etfID || openOrders[0].State != spec.StateAcked {
		t.Fatalf("QueryOpenOrders = %+v, err=%v", openOrders, err)
	}

	unattr, err := c.QueryUnattributedOrders(context.Background(), subUs-5_000_000, subUs+60_000_000)
	if err != nil || len(unattr) != 1 || unattr[0].VenueOrderID != "06010:0001" {
		t.Fatalf("QueryUnattributedOrders = %+v, err=%v", unattr, err)
	}
}

func TestTradingAccountDowntimeVenueMetaAndFeed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-acct","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"pdno":"005930","hldg_qty":"12","pchs_avg_pric":"68000.5","prpr":"70000"}],"output2":[{"dnca_tot_amt":"1000000","prvs_rcdl_excc_amt":"1000000"}]}`))
		case "/uapi/domestic-stock/v1/trading/inquire-period-trade-profit":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"trad_dt":"20261224","dvsn_name":"예탁금이용료이자","excc_amt":"1200"},{"trad_dt":"20261224","dvsn_name":"은행이체입금","tr_amt":"500000"}]}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			iscd := r.URL.Query().Get("FID_INPUT_ISCD")
			if iscd == "069500" {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"ETF","iscd_stat_cls_code":"55","stck_prpr":"35000","stck_mxpr":"45500","stck_llam":"24500","acml_vol":"9000"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"rprs_mrkt_kor_name":"KOSPI200","iscd_stat_cls_code":"55","stck_prpr":"70000","stck_mxpr":"91000","stck_llam":"49000","acml_vol":"120000"}}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20261224","stck_oprc":"69000","stck_hgpr":"70500","stck_lwpr":"68500","stck_clpr":"70000","acml_vol":"50000"}]}`))
		}
	}))
	defer srv.Close()

	eqID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	etfID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "069500"}
	universe := []spec.InstrumentID{eqID, etfID}
	boards := map[spec.InstrumentID]spec.Board{eqID: spec.BoardKOSPI, etfID: spec.BoardETF}

	cLive := newTestTradingClient(t, spec.EnvLive, srv.URL, universe, boards)
	cLive.cfg.once = true
	ctx := context.Background()

	bal, pos, err := cLive.QueryAccountState(ctx, universe)
	if err != nil {
		t.Fatalf("QueryAccountState: %v", err)
	}
	wantCash, _ := fixed.Int128FromInt(1_000_000)
	if bal.Cash[spec.AssetKRW] != wantCash || bal.ProjectedTotal[spec.AssetKRW] != wantCash || len(pos) != 1 || pos[0].InstrumentID != eqID {
		t.Fatalf("unexpected account state: bal=%+v pos=%+v", bal, pos)
	}
	if bal.Marks[etfID].Price.IsZero() {
		t.Fatalf("expected ETF mark fallback via FetchCurrentPrice")
	}

	evs, err := cLive.QueryDowntimeLedgerEvents(ctx, 0, time.Now().UTC().UnixMicro())
	if err != nil || len(evs) != 2 {
		t.Fatalf("QueryDowntimeLedgerEvents live: len=%d err=%v", len(evs), err)
	}
	if evs[0].VenueEventID != "kis:CTRP6548R:20261224:0" || evs[0].EventKind != "interest_settled" || evs[1].EventKind != "external_cashflow" {
		t.Fatalf("unexpected downtime events: %+v", evs)
	}

	cPaper := newTestTradingClient(t, spec.EnvPaper, srv.URL, universe, boards)
	paperEvs, err := cPaper.QueryDowntimeLedgerEvents(ctx, 0, time.Now().UTC().UnixMicro())
	if err != nil || len(paperEvs) != 0 {
		t.Fatalf("paper QueryDowntimeLedgerEvents must skip cleanly, got %+v err=%v", paperEvs, err)
	}

	snap, err := cLive.FetchVenueMeta(ctx, universe)
	if err != nil {
		t.Fatalf("FetchVenueMeta: %v", err)
	}
	mktReg := loadMarketsRegistry(t)
	interner := spec.NewMutableInternerFrom(nil)
	interner.Intern(eqID, spec.BoardKOSPI)
	interner.Intern(etfID, spec.BoardETF)
	nowUs := timeline.MakeDate(2026, 12, 24).KSTMarketCloseMicros()
	if err := execution.ReconcileLiveSpecs(snap, mktReg, execution.SpecReconcileOpts{
		Interner: interner, IDs: universe, NowUs: int64(nowUs),
	}); err != nil {
		t.Fatalf("ReconcileLiveSpecs with real markets registry failed: %v", err)
	}

	backfill, err := cLive.BackfillRange(ctx, map[spec.InstrumentID]map[timeline.FactKind]int64{
		eqID: {timeline.FactBar: int64(timeline.MakeDate(2026, 12, 23).KSTMarketCloseMicros())},
	}, int64(nowUs))
	if err != nil || len(backfill) != 1 || backfill[0].Fact.Kind != timeline.FactBar {
		t.Fatalf("BackfillRange = %+v err=%v", backfill, err)
	}

	feedCh, errCh := cLive.Stream(ctx)
	var gotFacts []timeline.FactKind
	for ev := range feedCh {
		gotFacts = append(gotFacts, ev.Fact.Kind)
	}
	for err := range errCh {
		t.Fatalf("unexpected stream err: %v", err)
	}
	if !slices.Equal(gotFacts, []timeline.FactKind{timeline.FactQuoteL1, timeline.FactQuoteL1, timeline.FactHorizonWatermark}) {
		t.Fatalf("unexpected streamed fact kinds: %v", gotFacts)
	}
}

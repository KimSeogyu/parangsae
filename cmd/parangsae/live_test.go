package main

import (
	"archive/zip"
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

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func liveTestStore(vals map[string]string) *secrets.Store {
	return secrets.LoadFrom(nil, func(k string) string { return vals[k] })
}

func makeTestZipBytes(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newMockKISAndDartServers(t *testing.T) (*httptest.Server, *httptest.Server) {
	t.Helper()
	var mu sync.Mutex
	ordSeq := 0
	var orders []map[string]string
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro())).Compact()

	kisSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-kis", "expires_in": 3600})
		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			sym := q.Get("FID_INPUT_ISCD")
			mktName := "유가증권"
			if sym == "069500" {
				mktName = "ETF"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd": "0",
				"output": map[string]string{
					"rprs_mrkt_kor_name": mktName,
					"iscd_stat_cls_code": "55",
					"stck_prpr":          "10000",
					"stck_mxpr":          "13000",
					"stck_llam":          "7000",
					"acml_vol":           "100000",
				},
			})
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd": "0",
				"output2": []map[string]string{{
					"stck_bsop_date": today,
					"stck_oprc":      "10000",
					"stck_hgpr":      "10100",
					"stck_lwpr":      "9900",
					"stck_clpr":      "10000",
					"acml_vol":       "100000",
				}},
			})
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd":   "0",
				"output1": []any{},
				"output2": []map[string]string{{
					"dnca_tot_amt":       "100000000",
					"prvs_rcdl_excc_amt": "100000000",
				}},
			})
		case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
			mu.Lock()
			out := append([]map[string]string(nil), orders...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output1": out})
		case "/uapi/domestic-stock/v1/trading/order-cash":
			mu.Lock()
			ordSeq++
			odno := fmt.Sprintf("000%04d", ordSeq)
			orders = append(orders, map[string]string{"odno": odno, "ord_qty": "1", "tot_ccld_qty": "0"})
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd":  "0",
				"output": map[string]string{"KRX_FWDG_ORD_ORGNO": "91252", "ODNO": odno},
			})
		case "/uapi/domestic-stock/v1/trading/order-rvsecncl":
			_ = json.NewEncoder(w).Encode(map[string]any{"rt_cd": "0", "output": map[string]string{}})
		default:
			http.NotFound(w, r)
		}
	}))

	corpZip := makeTestZipBytes(t, "CORPCODE.xml", []byte("<result><list><corp_code>00126380</corp_code><corp_name>삼성전자</corp_name><stock_code>005930</stock_code><modify_date>20241201</modify_date></list></result>"))
	docZip := makeTestZipBytes(t, "20241201000001.xml", []byte("<DOCUMENT><P>현금 공개매수가격 12,500원 공개매수예정수량 50,000주 응모주식수 전부를 매수 공개매수기간 2024.12.02 ~ 2024.12.31</P></DOCUMENT>"))

	dartSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":      "000",
				"page_no":     1,
				"total_count": 1,
				"total_page":  1,
				"list": []map[string]string{{
					"corp_cls":   "Y",
					"corp_name":  "삼성전자",
					"corp_code":  "00126380",
					"stock_code": "005930",
					"report_nm":  "공개매수신고서",
					"rcept_no":   today + "000001",
					"rcept_dt":   today,
				}},
			})
		case "/api/corpCode.xml":
			_, _ = w.Write(corpZip)
		case "/api/document.xml":
			_, _ = w.Write(docZip)
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "013", "list": []any{}})
		}
	}))
	return kisSrv, dartSrv
}

func newMockBinanceRESTServer(t *testing.T) *httptest.Server {
	t.Helper()
	nowMs := time.Now().UTC().UnixMilli()
	openMs := nowMs - 3600_000
	closeMs := nowMs - 1000
	kline := []any{openMs, "50000.0", "50100.0", "49900.0", "50000.0", "10.0", closeMs}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/exchangeInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"symbols": []map[string]any{{
					"symbol": "BTCUSDT", "status": "TRADING", "quoteAsset": "USDT", "marginAsset": "USDT",
					"filters": []map[string]string{
						{"filterType": "PRICE_FILTER", "tickSize": "0.01"},
						{"filterType": "LOT_SIZE", "stepSize": "0.00001"},
						{"filterType": "MIN_NOTIONAL", "minNotional": "5"},
					},
				}},
			})
		case "/fapi/v1/exchangeInfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"symbols": []map[string]any{{
					"symbol": "BTCUSDT", "status": "TRADING", "quoteAsset": "USDT", "marginAsset": "USDT",
					"filters": []map[string]string{
						{"filterType": "PRICE_FILTER", "tickSize": "0.1"},
						{"filterType": "LOT_SIZE", "stepSize": "0.001"},
						{"filterType": "MIN_NOTIONAL", "notional": "5"},
					},
				}},
			})
		case "/fapi/v1/leverageBracket":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"symbol": "BTCUSDT",
				"brackets": []map[string]any{{
					"initialLeverage": 10, "notionalCap": "100000000", "maintMarginRatio": "0.05", "cum": "0",
				}},
			}})
		case "/api/v3/account":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"balances": []map[string]string{{"asset": "USDT", "free": "10000", "locked": "0"}},
			})
		case "/fapi/v2/account":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"assets":    []map[string]string{{"asset": "USDT", "walletBalance": "10000"}},
				"positions": []any{},
			})
		case "/api/v3/ticker/price":
			_ = json.NewEncoder(w).Encode(map[string]string{"symbol": "BTCUSDT", "price": "50000.00"})
		case "/api/v3/ticker/bookTicker", "/fapi/v1/ticker/bookTicker":
			_ = json.NewEncoder(w).Encode(map[string]string{"symbol": "BTCUSDT", "bidPrice": "49999.0", "bidQty": "1", "askPrice": "50001.0", "askQty": "1"})
		case "/fapi/v1/premiumIndex":
			_ = json.NewEncoder(w).Encode(map[string]string{"symbol": "BTCUSDT", "markPrice": "50000.0", "indexPrice": "50000.0"})
		case "/api/v3/klines", "/fapi/v1/klines", "/fapi/v1/markPriceKlines", "/fapi/v1/indexPriceKlines":
			_ = json.NewEncoder(w).Encode([][]any{kline})
		case "/api/v3/openOrders", "/fapi/v1/openOrders", "/api/v3/allOrders", "/fapi/v1/allOrders", "/fapi/v1/income", "/fapi/v1/forceOrders":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/fapi/v1/countdownCancelAll":
			_ = json.NewEncoder(w).Encode(map[string]any{"symbol": "BTCUSDT", "countdownTime": "10000"})
		default:
			http.NotFound(w, r)
		}
	}))
}

type mockFlattenExec struct {
	mu           sync.Mutex
	reg          *spec.Registry
	ids          []spec.InstrumentID
	boards       map[spec.InstrumentID]spec.Board
	cash         map[spec.AssetID]fixed.Int128
	marks        map[spec.InstrumentID]execution.MarkReport
	positions    []execution.VenuePositionReport
	submitted    []execution.SubmitOrderReq
	canceled     []execution.CancelOrderReq
	clearOnOrder bool
}

func (m *mockFlattenExec) FetchVenueMeta(_ context.Context, ids []spec.InstrumentID) (execution.VenueMetaSnapshot, error) {
	snap := execution.VenueMetaSnapshot{
		Listings: make(map[spec.InstrumentID]spec.ListingSpec, len(ids)),
		Tradable: make(map[spec.InstrumentID]bool, len(ids)),
	}
	nowUs := time.Now().UTC().UnixMicro()
	for _, id := range ids {
		b := m.boards[id]
		l, err := m.reg.ListingAt(id, b, nowUs)
		if err != nil {
			return execution.VenueMetaSnapshot{}, err
		}
		snap.Listings[id] = l
		snap.Tradable[id] = true
	}
	return snap, nil
}

func (m *mockFlattenExec) SubmitOrder(_ context.Context, req execution.SubmitOrderReq) (execution.SubmitOrderResp, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.submitted = append(m.submitted, req)
	if m.clearOnOrder && req.ReduceOnly {
		m.positions = nil
	}
	return execution.SubmitOrderResp{VenueOrderID: fmt.Sprintf("V-%d", len(m.submitted)), AcceptedAtUs: time.Now().UTC().UnixMicro()}, nil
}

func (m *mockFlattenExec) CancelOrder(_ context.Context, req execution.CancelOrderReq) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.canceled = append(m.canceled, req)
	return nil
}

func (m *mockFlattenExec) QueryOrder(_ context.Context, req execution.QueryOrderReq) (execution.OrderStatusReport, error) {
	return execution.OrderStatusReport{ClientOrderID: req.ClientOrderID, VenueOrderID: req.VenueOrderID, InstrumentID: req.InstrumentID, State: spec.StateFilled}, nil
}

func (m *mockFlattenExec) QueryOpenOrders(_ context.Context, _ []spec.InstrumentID) ([]execution.OrderStatusReport, error) {
	return nil, nil
}

func (m *mockFlattenExec) QueryUnattributedOrders(_ context.Context, _, _ int64) ([]execution.OrderStatusReport, error) {
	return nil, nil
}

func (m *mockFlattenExec) QueryAccountState(_ context.Context, _ []spec.InstrumentID) (execution.AccountBalanceReport, []execution.VenuePositionReport, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return execution.AccountBalanceReport{
		Cash:           m.cash,
		ProjectedTotal: m.cash,
		Marks:          m.marks,
	}, append([]execution.VenuePositionReport(nil), m.positions...), nil
}

func (m *mockFlattenExec) QueryDowntimeLedgerEvents(_ context.Context, _, _ int64) ([]execution.DowntimeLedgerEvent, error) {
	return nil, nil
}

type mockBlockingFeed struct {
	block bool
	ready chan struct{}
}

func (f *mockBlockingFeed) BackfillRange(_ context.Context, _ map[spec.InstrumentID]map[timeline.FactKind]int64, _ int64) ([]execution.FeedEvent, error) {
	return nil, nil
}

func (f *mockBlockingFeed) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	evCh := make(chan execution.FeedEvent, 1)
	errCh := make(chan error, 1)
	if f.ready != nil {
		close(f.ready)
	}
	go func() {
		if f.block {
			<-ctx.Done()
		}
		close(evCh)
		close(errCh)
	}()
	return evCh, errCh
}

func TestLiveFlagRefusalsAndPhase2bGuards(t *testing.T) {
	dir := t.TempDir()
	sleevePath := filepath.Join(dir, "sleeves.json")
	if err := os.WriteFile(sleevePath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	badReceipt := filepath.Join(dir, "bad.receipt.json")
	if err := os.WriteFile(badReceipt, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		args []string
	}{
		{"allow_unverified_rejected", []string{"live", "--allow-unverified", "--mode=paper"}},
		{"hedge_group_phase2b", []string{"live", "--hedge-group-config=" + sleevePath}},
		{"dissolve_phase2b", []string{"live", "--dissolve"}},
		{"sleeves_exclusive_strategy", []string{"live", "--sleeves-config=" + sleevePath, "--strategy=etf_cta"}},
		{"sleeves_exclusive_universe", []string{"live", "--sleeves-config=" + sleevePath, "--universe=KRX:equity:005930"}},
		{"sleeves_exclusive_slippage", []string{"live", "--sleeves-config=" + sleevePath, "--max-slippage-bps=25"}},
		{"trial_log_without_receipt", []string{"live", "--mode=paper", "--venue=KRX", "--strategy=etf_cta", "--universe=KRX:equity:005930:KOSPI", "--trial-log=" + sleevePath}},
		{"live_missing_confirm", []string{"live", "--mode=live", "--venue=KRX", "--strategy=etf_cta", "--universe=KRX:equity:005930:KOSPI", "--receipt=" + badReceipt, "--max-order-notional=KRW:1000000", "--max-daily-loss=KRW:100000", "--reporting-currency=KRW"}},
		{"live_missing_receipt", []string{"live", "--mode=live", "--confirm-live=true", "--venue=KRX", "--strategy=etf_cta", "--universe=KRX:equity:005930:KOSPI", "--max-order-notional=KRW:1000000", "--max-daily-loss=KRW:100000", "--reporting-currency=KRW"}},
		{"live_missing_limits", []string{"live", "--mode=live", "--confirm-live=true", "--venue=KRX", "--strategy=etf_cta", "--universe=KRX:equity:005930:KOSPI", "--receipt=" + badReceipt, "--reporting-currency=KRW"}},
		{"live_zero_daily_loss", []string{"live", "--mode=live", "--confirm-live=true", "--venue=KRX", "--strategy=etf_cta", "--universe=KRX:equity:005930:KOSPI", "--receipt=" + badReceipt, "--max-order-notional=KRW:1000000", "--max-daily-loss=KRW:0", "--reporting-currency=KRW"}},
		{"live_zero_order_notional", []string{"live", "--mode=live", "--confirm-live=true", "--venue=KRX", "--strategy=etf_cta", "--universe=KRX:equity:005930:KOSPI", "--receipt=" + badReceipt, "--max-order-notional=KRW:0", "--max-daily-loss=KRW:100000", "--reporting-currency=KRW"}},
		{"binance_mixed_spot_perp", []string{"live", "--mode=paper", "--venue=BINANCE", "--strategy=crypto_funding_carry", "--universe=BINANCE:spot:BTCUSDT,BINANCE:perp:BTCUSDT", "--realm-root=" + dir}},
		{"binance_bnb_base", []string{"live", "--mode=paper", "--venue=BINANCE", "--strategy=crypto_funding_carry", "--universe=BINANCE:spot:BNBUSDT", "--realm-root=" + dir}},
		{"binance_multi_quote", []string{"live", "--mode=paper", "--venue=BINANCE", "--strategy=crypto_funding_carry", "--universe=BINANCE:spot:BTCUSDT,BINANCE:spot:BTCUSDC", "--realm-root=" + dir}},
		{"flatten_reduce_only_false", []string{"emergency-flatten", "--realm=paper/KRX/default", "--reduce-only=false"}},
		{"flatten_hedge_group_phase2b", []string{"emergency-flatten", "--realm=paper/KRX/default", "--hedge-group-config=" + sleevePath}},
		{"flatten_binance_force_needs_mkt", []string{"emergency-flatten", "--realm=paper/BINANCE/default", "--force-venue-state=true", "--realm-root=" + dir}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rc := run(tc.args); rc != 2 {
				t.Fatalf("%v exit=%d, want 2", tc.args, rc)
			}
		})
	}
}

func TestLiveReceiptVerificationRefusesUntrustedAndTampered(t *testing.T) {
	dir := t.TempDir()
	kisSrv, _ := newMockKISAndDartServers(t)
	defer kisSrv.Close()
	store := liveTestStore(map[string]string{
		"KIS_LIVE_APP_KEY":    "k",
		"KIS_LIVE_APP_SECRET": "s",
		"KIS_LIVE_ACCOUNT_NO": "12345678",
		"KIS_LIVE_PROD_CODE":  "01",
	})
	receiptPath := filepath.Join(dir, "untrusted.receipt.json")
	if err := os.WriteFile(receiptPath, []byte(`{"schema_version":2,"payload":{"strategy_id":"kr_etf_cta_v1"},"signature_base64":"AAAA"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rc := runLiveWithEnv([]string{
		"--mode=live", "--confirm-live=true", "--venue=KRX", "--strategy=etf_cta",
		"--universe=KRX:etf:069500", "--receipt=" + receiptPath,
		"--max-order-notional=KRW:1000000", "--max-daily-loss=KRW:500000",
		"--reporting-currency=KRW", "--bootstrap-from-broker=true", "--once=true",
		"--realm-root=" + filepath.Join(dir, "realms"),
	}, liveEnv{store: store, kisBaseURL: kisSrv.URL})
	if rc != 2 {
		t.Fatalf("untrusted receipt in --mode=live exited %d, want 2", rc)
	}
}

func TestLiveKISSingleRealmPaperBootstrapAndOpenForensic(t *testing.T) {
	kisSrv, _ := newMockKISAndDartServers(t)
	defer kisSrv.Close()
	store := liveTestStore(map[string]string{
		"KIS_PAPER_ACCT1_APP_KEY":    "k",
		"KIS_PAPER_ACCT1_APP_SECRET": "s",
		"KIS_PAPER_ACCT1_ACCOUNT_NO": "12345678",
		"KIS_PAPER_ACCT1_PROD_CODE":  "01",
	})
	realmRoot := t.TempDir()
	rc := runLiveWithEnv([]string{
		"--mode=paper", "--venue=KRX", "--account=acct1", "--strategy=etf_cta",
		"--universe=KRX:etf:069500", "--bootstrap-from-broker=true", "--once=true",
		"--realm-root=" + realmRoot,
	}, liveEnv{store: store, kisBaseURL: kisSrv.URL})
	if rc != 0 {
		t.Fatalf("KIS single-realm paper live failed: exit=%d", rc)
	}
	realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "acct1"}
	realmDir := execution.RealmDir(realmRoot, realm)
	snap, err := execution.LoadAndVerifySnapshot(execution.RealmSnapshotPath(realmDir))
	if err != nil {
		t.Fatalf("LoadAndVerifySnapshot: %v", err)
	}
	interner := spec.NewMutableInternerFrom(nil)
	src, err := execution.OpenForensic(realmDir, execution.RealmSnapshotPath(realmDir), interner)
	if err != nil {
		t.Fatalf("OpenForensic: %v", err)
	}
	reg := loadTestCLIRegistry(t)
	res, err := runtime.Run(context.Background(), runtime.RunConfig{
		Mode: runtime.RunModeForensicReplay, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
	}, src, newDefaultETFCTAStrat())
	if err != nil {
		t.Fatalf("forensic runtime.Run: %v", err)
	}
	if res.RollingHash == (runtime.Hash32{}) {
		t.Fatalf("expected non-zero forensic rolling hash")
	}
	if !res.ConservationOK {
		t.Fatalf("forensic conservation failed: %s", res.ConservationErr)
	}
	if len(res.EquityCurve) == 0 || res.EquityCurve[len(res.EquityCurve)-1].Equity.Cmp(fixedInt(t, "100000000")) != 0 {
		t.Fatalf("forensic equity mismatch: %+v", res.EquityCurve)
	}
	_ = snap
	interner2 := spec.NewMutableInternerFrom(nil)
	src2, err := execution.OpenForensic(realmDir, execution.RealmSnapshotPath(realmDir), interner2)
	if err != nil {
		t.Fatalf("second OpenForensic: %v", err)
	}
	res2, err := runtime.Run(context.Background(), runtime.RunConfig{
		Mode: runtime.RunModeForensicReplay, Registry: reg, Interner: interner2,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
	}, src2, newDefaultETFCTAStrat())
	if err != nil || res2.RollingHash != res.RollingHash {
		t.Fatalf("forensic replay not deterministic: %x != %x err=%v", res2.RollingHash, res.RollingHash, err)
	}
}

func TestLiveKISMultiSleeveWithOpenDARTMuxAndForensicReplay(t *testing.T) {
	kisSrv, dartSrv := newMockKISAndDartServers(t)
	defer kisSrv.Close()
	defer dartSrv.Close()
	store := liveTestStore(map[string]string{
		"KIS_PAPER_SHARED_APP_KEY":    "k",
		"KIS_PAPER_SHARED_APP_SECRET": "s",
		"KIS_PAPER_SHARED_ACCOUNT_NO": "12345678",
		"KIS_PAPER_SHARED_PROD_CODE":  "01",
		"OPENDART_API_KEY":            "dart-k",
	})
	dir, err := os.MkdirTemp("", "ps-ms-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	realmRoot := filepath.Join(dir, "r")
	realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "shared"}
	sleevesCfgPath := filepath.Join(dir, "sleeves.json")
	doc := execution.SleevesConfigDoc{
		SchemaVersion: 1,
		Realm:         realm,
		Sleeves: []execution.SleeveConfigEntry{
			{
				SleeveID: "s_tender", StrategyID: "kr_tender_exchange_v1",
				Universe:          []spec.InstrumentID{{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}},
				Boards:            map[string]spec.Board{"KRX:equity:005930": spec.BoardKOSPI},
				ReportingCurrency: spec.AssetKRW, BarInterval: "1d", DetailTy: []string{"D004"},
				AllocatedCapital: execution.MoneyLimit{Asset: spec.AssetKRW, Amount: fixedInt(t, "50000000")},
				MaxOrderNotional: execution.MoneyLimit{Asset: spec.AssetKRW, Amount: fixedInt(t, "10000000")},
				MaxDailyLoss:     execution.MoneyLimit{Asset: spec.AssetKRW, Amount: fixedInt(t, "5000000")},
				MaxSlippageBps:   fixed.MustBps(50),
			},
			{
				SleeveID: "s_cta", StrategyID: "kr_etf_cta_v1",
				Universe:          []spec.InstrumentID{{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "069500"}},
				Boards:            map[string]spec.Board{"KRX:etf:069500": spec.BoardETF},
				ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
				AllocatedCapital: execution.MoneyLimit{Asset: spec.AssetKRW, Amount: fixedInt(t, "40000000")},
				MaxOrderNotional: execution.MoneyLimit{Asset: spec.AssetKRW, Amount: fixedInt(t, "10000000")},
				MaxDailyLoss:     execution.MoneyLimit{Asset: spec.AssetKRW, Amount: fixedInt(t, "5000000")},
				MaxSlippageBps:   fixed.MustBps(50),
			},
		},
	}
	rawDoc, _ := json.MarshalIndent(doc, "", "  ")
	if err := os.WriteFile(sleevesCfgPath, rawDoc, 0o600); err != nil {
		t.Fatal(err)
	}
	rc := runLiveWithEnv([]string{
		"--mode=paper", "--sleeves-config=" + sleevesCfgPath,
		"--bootstrap-from-broker=true", "--once=true", "--realm-root=" + realmRoot,
	}, liveEnv{store: store, kisBaseURL: kisSrv.URL, openDARTBaseURL: dartSrv.URL})
	if rc != 0 {
		t.Fatalf("multi-sleeve KIS+OpenDART live failed: exit=%d", rc)
	}
	realmDir := execution.RealmDir(realmRoot, realm)
	reg := loadTestCLIRegistry(t)
	replayRes, err := execution.ReplayMultiSleeveForensic(realmDir, execution.MultiSleeveReplayConfig{
		BaseSnapshotPath:  execution.RealmSnapshotPath(realmDir),
		Registry:          reg,
		SleevesConfigPath: sleevesCfgPath,
		StrategyFactories: map[string]func() runtime.Strategy{
			"kr_tender_exchange_v1": newDefaultTenderExchangeStrat,
			"kr_etf_cta_v1":         newDefaultETFCTAStrat,
		},
	})
	if err != nil {
		t.Fatalf("ReplayMultiSleeveForensic: %v", err)
	}
	if replayRes.SleeveStates["s_tender"].RollingHash == (runtime.Hash32{}) && replayRes.FinalWALSeq == 0 {
		t.Fatalf("expected non-empty replay WAL/state")
	}
	defaultDartCache := filepath.Join(realmRoot, "paper", "KRX", "shared", "dart_docs")
	if _, err := os.Stat(defaultDartCache); err != nil {
		t.Fatalf("expected default OpenDART cache dir %s created: %v", defaultDartCache, err)
	}
}

func TestLiveBinanceSpotAndPerpPaperAndForensic(t *testing.T) {
	binSrv := newMockBinanceRESTServer(t)
	defer binSrv.Close()
	store := liveTestStore(map[string]string{
		"BINANCE_PAPER_ACC_SPOT1_API_KEY":    "sk",
		"BINANCE_PAPER_ACC_SPOT1_API_SECRET": "ss",
		"BINANCE_PAPER_ACC_PERP1_API_KEY":    "pk",
		"BINANCE_PAPER_ACC_PERP1_API_SECRET": "ps",
	})
	for _, tc := range []struct {
		acct string
		inst string
	}{
		{"spot1", "BINANCE:spot:BTCUSDT"},
		{"perp1", "BINANCE:perp:BTCUSDT"},
	} {
		t.Run(tc.acct, func(t *testing.T) {
			realmRoot := t.TempDir()
			rc := runLiveWithEnv([]string{
				"--mode=paper", "--venue=BINANCE", "--account=" + tc.acct, "--strategy=crypto_funding_carry",
				"--universe=" + tc.inst, "--bootstrap-from-broker=true", "--once=true", "--realm-root=" + realmRoot,
			}, liveEnv{store: store, binanceRESTURL: binSrv.URL})
			if rc != 0 {
				t.Fatalf("Binance %s live failed: exit=%d", tc.acct, rc)
			}
			realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: tc.acct}
			realmDir := execution.RealmDir(realmRoot, realm)
			interner := spec.NewMutableInternerFrom(nil)
			src, err := execution.OpenForensic(realmDir, execution.RealmSnapshotPath(realmDir), interner)
			if err != nil {
				t.Fatalf("OpenForensic: %v", err)
			}
			res, err := runtime.Run(context.Background(), runtime.RunConfig{
				Mode: runtime.RunModeForensicReplay, Registry: loadTestCLIRegistry(t), Interner: interner,
				DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
			}, src, newCryptoFundingCarryStrat())
			if err != nil {
				t.Fatalf("forensic replay %s: %v", tc.acct, err)
			}
			if !res.ConservationOK || res.RollingHash == (runtime.Hash32{}) {
				t.Fatalf("binance %s forensic invalid: conservation=%v err=%s hash=%x", tc.acct, res.ConservationOK, res.ConservationErr, res.RollingHash)
			}
			if len(res.EquityCurve) == 0 || res.EquityCurve[len(res.EquityCurve)-1].Equity.Cmp(fixedInt(t, "10000")) != 0 {
				t.Fatalf("binance %s forensic equity mismatch: %+v", tc.acct, res.EquityCurve)
			}
		})
	}
}

func TestLiveCrashRecovery(t *testing.T) {
	reg := loadTestCLIRegistry(t)
	realmRoot := t.TempDir()
	btcPerp := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}

	exec := &mockFlattenExec{
		reg:    reg,
		ids:    []spec.InstrumentID{btcPerp},
		boards: map[spec.InstrumentID]spec.Board{btcPerp: spec.BoardPERP},
		cash:   map[spec.AssetID]fixed.Int128{spec.AssetUSDT: fixedInt(t, "10000")},
		marks:  map[spec.InstrumentID]execution.MarkReport{btcPerp: {Price: fixedInt(t, "50000")}},
	}
	pf := func(spec.Realm, spec.MarketType) (execution.VenuePorts, error) {
		return execution.VenuePorts{Exec: exec, Feed: &mockBlockingFeed{block: false}}, nil
	}
	if rc := runLiveWithEnv([]string{
		"--mode=paper", "--venue=BINANCE", "--account=crash1", "--strategy=crypto_funding_carry",
		"--universe=BINANCE:perp:BTCUSDT", "--bootstrap-from-broker=true", "--once=true", "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pf, registry: reg}); rc != 0 {
		t.Fatalf("initial bootstrap failed: exit=%d", rc)
	}
	if rc := runLiveWithEnv([]string{
		"--mode=paper", "--venue=BINANCE", "--account=crash1", "--strategy=crypto_funding_carry",
		"--universe=BINANCE:perp:BTCUSDT", "--once=true", "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pf, registry: reg}); rc != 0 {
		t.Fatalf("crash recovery restart failed: exit=%d", rc)
	}
}

func TestEmergencyFlattenE2E(t *testing.T) {
	reg := loadTestCLIRegistry(t)
	realmRoot, err := os.MkdirTemp("", "ps-flat-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(realmRoot) })
	realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "flat1"}
	btcPerp := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}

	exec := &mockFlattenExec{
		reg:    reg,
		ids:    []spec.InstrumentID{btcPerp},
		boards: map[spec.InstrumentID]spec.Board{btcPerp: spec.BoardPERP},
		cash:   map[spec.AssetID]fixed.Int128{spec.AssetUSDT: fixedInt(t, "10000")},
		marks:  map[spec.InstrumentID]execution.MarkReport{btcPerp: {Price: fixedInt(t, "50000")}},
	}
	pf := func(spec.Realm, spec.MarketType) (execution.VenuePorts, error) {
		return execution.VenuePorts{Exec: exec, Feed: &mockBlockingFeed{block: false}}, nil
	}

	ready := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- runLiveWithEnv([]string{
			"--mode=paper", "--venue=BINANCE", "--account=flat1", "--strategy=crypto_funding_carry",
			"--universe=BINANCE:perp:BTCUSDT", "--bootstrap-from-broker=true", "--poll-interval=10s", "--realm-root=" + realmRoot,
		}, liveEnv{
			ctx: ctx,
			portFactory: func(spec.Realm, spec.MarketType) (execution.VenuePorts, error) {
				return execution.VenuePorts{Exec: exec, Feed: &mockBlockingFeed{block: true, ready: ready}}, nil
			},
			registry: reg,
		})
	}()
	<-ready
	sockPath := execution.RealmSockPath(execution.RealmDir(realmRoot, realm))
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("realm.sock did not appear")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rc := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/BINANCE/flat1", "--market-type=perp", "--force-venue-state=true", "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pf, registry: reg}); rc != 2 {
		cancel()
		t.Fatalf("expected exit 2 for --force-venue-state while daemon runs, got %d", rc)
	}
	if rc := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/BINANCE/flat1", "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pf, registry: reg}); rc != 0 {
		cancel()
		t.Fatalf("online IPC emergency-flatten exit=%d, want 0", rc)
	}
	cancel()
	if rc := <-done; rc != 0 && !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("live daemon exited %d", rc)
	}

	exec.positions = []execution.VenuePositionReport{{
		InstrumentID: btcPerp, SignedQty: fixedInt(t, "1"), EntryPrice: fixedInt(t, "50000"),
		MarkPrice: fixedInt(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: fixedInt(t, "5000"),
	}}
	exec.clearOnOrder = true
	if rc := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/BINANCE/flat1", "--market-type=perp", "--force-venue-state=true", "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pf, registry: reg}); rc != 0 {
		t.Fatalf("offline force-venue-state flatten exit=%d, want 0", rc)
	}
	exec.positions = []execution.VenuePositionReport{{
		InstrumentID: btcPerp, SignedQty: fixedInt(t, "1"), EntryPrice: fixedInt(t, "50000"),
		MarkPrice: fixedInt(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: fixedInt(t, "5000"),
	}}
	exec.clearOnOrder = false
	if rc := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/BINANCE/flat1", "--market-type=perp", "--force-venue-state=true", "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pf, registry: reg}); rc != 1 {
		t.Fatalf("partial unflattened offline flatten exit=%d, want 1", rc)
	}
}

func fixedInt(t *testing.T, s string) fixed.Int128 {
	t.Helper()
	v, err := fixed.ParseInt128(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func loadTestCLIRegistry(t *testing.T) *spec.Registry {
	t.Helper()
	reg, err := loadCLIRegistry("spec/markets", false)
	if err != nil {
		t.Fatal(err)
	}
	if reg == nil {
		t.Fatal("nil registry")
	}
	return reg
}

type liveHeartbeatFeed struct {
	id         spec.InstrumentID
	board      spec.Board
	burstCount int
	bid, ask   fixed.Int128
	qty        fixed.Int128
}

func (f *liveHeartbeatFeed) BackfillRange(_ context.Context, _ map[spec.InstrumentID]map[timeline.FactKind]int64, _ int64) ([]execution.FeedEvent, error) {
	return nil, nil
}

func (f *liveHeartbeatFeed) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	evCh := make(chan execution.FeedEvent, 256)
	errCh := make(chan error, 1)
	go func() {
		defer close(evCh)
		defer close(errCh)
		makeEv := func(seq int64) execution.FeedEvent {
			nowUs := time.Now().UTC().UnixMicro()
			ts := timeline.Timestamps{SourceEvent: nowUs + seq, SourceAvailable: nowUs + seq, LocalReceived: nowUs + seq}
			return execution.FeedEvent{
				InstrumentID: f.id, Board: f.board,
				Fact: timeline.NewQuoteL1Fact(ts, 0, timeline.QuoteL1Payload{
					BidPrice: f.bid, BidQty: f.qty,
					AskPrice: f.ask, AskQty: f.qty,
				}),
			}
		}
		for i := 1; i <= f.burstCount; i++ {
			select {
			case evCh <- makeEv(int64(i)):
			case <-ctx.Done():
				return
			}
		}
		<-ctx.Done()
	}()
	return evCh, errCh
}

type scriptStreamFeed struct {
	events []execution.FeedEvent
}

func (f *scriptStreamFeed) BackfillRange(_ context.Context, _ map[spec.InstrumentID]map[timeline.FactKind]int64, _ int64) ([]execution.FeedEvent, error) {
	return nil, nil
}

func (f *scriptStreamFeed) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	evCh := make(chan execution.FeedEvent, len(f.events)+1)
	errCh := make(chan error, 1)
	go func() {
		defer close(evCh)
		defer close(errCh)
		for _, ev := range f.events {
			select {
			case evCh <- ev:
			case <-ctx.Done():
				return
			}
		}
		<-ctx.Done()
	}()
	return evCh, errCh
}

type captureAlertSink struct {
	mu     sync.Mutex
	events []execution.AlertEvent
	hitCh  chan execution.AlertEvent
}

func (s *captureAlertSink) NotifyAlert(_ context.Context, ev execution.AlertEvent) error {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
	select {
	case s.hitCh <- ev:
	default:
	}
	return nil
}

func TestLiveWALCompactionAndMTMKillSwitch(t *testing.T) {
	reg := loadTestCLIRegistry(t)
	btcPerp := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	btcSpot := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}

	t.Run("compaction_and_unconditional_forensic_hash", func(t *testing.T) {
		realmRoot, err := os.MkdirTemp("", "ps-cmp-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(realmRoot) })
		t.Chdir(realmRoot)

		realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "cmp1"}
		exec := &mockFlattenExec{
			reg:    reg,
			ids:    []spec.InstrumentID{btcPerp},
			boards: map[spec.InstrumentID]spec.Board{btcPerp: spec.BoardPERP},
			cash:   map[spec.AssetID]fixed.Int128{spec.AssetUSDT: fixedInt(t, "10000")},
			marks:  map[spec.InstrumentID]execution.MarkReport{btcPerp: {Price: fixedInt(t, "50000")}},
		}
		feed := &liveHeartbeatFeed{
			id: btcPerp, board: spec.BoardPERP, burstCount: 10005,
			bid: fixedInt(t, "50000"), ask: fixedInt(t, "50000"), qty: fixedInt(t, "1"),
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		go func() {
			done <- runLiveWithEnv([]string{
				"--mode=paper", "--venue=BINANCE", "--account=cmp1", "--strategy=crypto_funding_carry",
				"--universe=BINANCE:perp:BTCUSDT", "--bootstrap-from-broker=true",
				"--poll-interval=100ms", "--realm-root=" + realmRoot,
			}, liveEnv{
				ctx: ctx,
				portFactory: func(spec.Realm, spec.MarketType) (execution.VenuePorts, error) {
					return execution.VenuePorts{Exec: exec, Feed: feed}, nil
				},
			})
		}()

		realmDir := execution.RealmDir(realmRoot, realm)
		snapPath := execution.RealmSnapshotPath(realmDir)
		var snap execution.RealmSnapshot
		deadline := time.Now().Add(90 * time.Second)
		for {
			s, err := execution.LoadAndVerifySnapshot(snapPath)
			if err == nil && s.SnapshotWALSeq >= 10000 {
				snap = s
				break
			}
			if time.Now().After(deadline) {
				cancel()
				<-done
				t.Fatalf("compaction did not advance snapshot_wal_seq >= 10000 (last seq=%d, err=%v)", s.SnapshotWALSeq, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		cancel()
		<-done

		rotPath := filepath.Join(execution.RealmWALDir(realmDir), "realm.00000000000000000000.jsonl")
		if _, err := os.Stat(rotPath); err != nil {
			t.Fatalf("expected rotated WAL segment %s: %v", rotPath, err)
		}
		base0Path := filepath.Join(realmRoot, "base0.snapshot.json")
		if err := execution.SaveSnapshotAtomic(base0Path, execution.RealmSnapshot{
			StrategyID:          snap.StrategyID,
			CanonicalSpecSHA256: snap.CanonicalSpecSHA256,
			StrategyCodeSHA256:  snap.StrategyCodeSHA256,
			SnapshotWALSeq:      0,
		}); err != nil {
			t.Fatalf("SaveSnapshotAtomic base0: %v", err)
		}
		interner := spec.NewMutableInternerFrom(nil)
		src, err := execution.OpenForensic(realmDir, base0Path, interner)
		if err != nil {
			t.Fatalf("OpenForensic: %v", err)
		}
		res, err := runtime.Run(context.Background(), runtime.RunConfig{
			Mode: runtime.RunModeForensicReplay, Registry: reg, Interner: interner,
			DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		}, src, newCryptoFundingCarryStrat())
		if err != nil {
			t.Fatalf("forensic run after compaction: %v", err)
		}
		if snap.RollingHash == (runtime.Hash32{}) || res.RollingHash != snap.RollingHash {
			t.Fatalf("unconditional compacted hash mismatch: replay=%x snap=%x seq=%d", res.RollingHash, snap.RollingHash, snap.SnapshotWALSeq)
		}
		if !res.ConservationOK || len(res.EquityCurve) == 0 || res.EquityCurve[len(res.EquityCurve)-1].Equity.Cmp(fixedInt(t, "10000")) != 0 {
			t.Fatalf("compacted equity/conservation mismatch: ok=%v curve=%+v", res.ConservationOK, res.EquityCurve)
		}
	})

	t.Run("mtm_daily_loss_kill_switch", func(t *testing.T) {
		realmRoot, err := os.MkdirTemp("", "ps-mtm-*")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(realmRoot) })

		realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "mtm1"}
		exec := &mockFlattenExec{
			reg:    reg,
			ids:    []spec.InstrumentID{btcSpot},
			boards: map[spec.InstrumentID]spec.Board{btcSpot: spec.BoardSPOT},
			cash:   map[spec.AssetID]fixed.Int128{spec.AssetUSDT: fixedInt(t, "5000")},
			marks:  map[spec.InstrumentID]execution.MarkReport{btcSpot: {Price: fixedInt(t, "50000"), BidPrice: fixedInt(t, "50000"), AskPrice: fixedInt(t, "50000"), HasBid: true, HasAsk: true}},
			positions: []execution.VenuePositionReport{{
				InstrumentID: btcSpot, SignedQty: fixedInt(t, "1"), EntryPrice: fixedInt(t, "50000"),
				MarkPrice: fixedInt(t, "50000"), MarginMode: spec.MarginCashOnly,
			}},
		}
		nowUs := time.Now().UTC().UnixMicro()
		ts1 := timeline.Timestamps{SourceEvent: nowUs + 1000, SourceAvailable: nowUs + 1000, LocalReceived: nowUs + 1000}
		ts2 := timeline.Timestamps{SourceEvent: nowUs + 2000, SourceAvailable: nowUs + 2000, LocalReceived: nowUs + 2000}
		feed := &scriptStreamFeed{events: []execution.FeedEvent{
			{
				InstrumentID: btcSpot, Board: spec.BoardSPOT,
				Fact: timeline.NewQuoteL1Fact(ts1, 0, timeline.QuoteL1Payload{
					BidPrice: fixedInt(t, "50000"), BidQty: fixedInt(t, "1"),
					AskPrice: fixedInt(t, "50000"), AskQty: fixedInt(t, "1"),
				}),
			},
			{
				InstrumentID: btcSpot, Board: spec.BoardSPOT,
				Fact: timeline.NewQuoteL1Fact(ts2, 0, timeline.QuoteL1Payload{
					BidPrice: fixedInt(t, "49800"), BidQty: fixedInt(t, "1"),
					AskPrice: fixedInt(t, "49800"), AskQty: fixedInt(t, "1"),
				}),
			},
		}}
		sink := &captureAlertSink{hitCh: make(chan execution.AlertEvent, 4)}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		go func() {
			done <- runLiveWithEnv([]string{
				"--mode=paper", "--venue=BINANCE", "--account=mtm1", "--strategy=crypto_funding_carry",
				"--universe=BINANCE:spot:BTCUSDT", "--max-daily-loss=USDT:100",
				"--bootstrap-from-broker=true", "--poll-interval=10ms", "--realm-root=" + realmRoot,
			}, liveEnv{
				ctx:       ctx,
				alertSink: sink,
				registry:  reg,
				portFactory: func(spec.Realm, spec.MarketType) (execution.VenuePorts, error) {
					return execution.VenuePorts{Exec: exec, Feed: feed}, nil
				},
			})
		}()

		select {
		case ev := <-sink.hitCh:
			if ev.Code != "daily_loss_breached" {
				cancel()
				<-done
				t.Fatalf("alert code=%q msg=%q, want daily_loss_breached", ev.Code, ev.Message)
			}
		case <-time.After(10 * time.Second):
			cancel()
			<-done
			t.Fatal("timed out waiting for daily_loss_breached alert")
		}
		cancel()
		<-done

		walPath := execution.RealmActiveWALPath(execution.RealmDir(realmRoot, realm))
		walRaw, err := os.ReadFile(walPath)
		if err != nil || !strings.Contains(string(walRaw), "daily_loss_breached") {
			t.Fatalf("expected daily_loss_breached halt recorded in WAL (err=%v)", err)
		}
	})
}

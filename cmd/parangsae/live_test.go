package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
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
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/hlmargin"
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

func writeTestBinanceHedgeGroupJSON(t *testing.T, path, groupID, minPerpMargin string) execution.HedgeGroupConfigDoc {
	t.Helper()
	btcSpot := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	btcPerp := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	doc := execution.HedgeGroupConfigDoc{
		HedgeGroupID:         groupID,
		ReportingCurrency:    spec.AssetUSDT,
		BarInterval:          "1h",
		RolloverRule:         spec.RolloverRule{Timezone: "UTC"},
		GracePeriodSec:       1,
		ImbalanceGraceSec:    1,
		MaxDeltaImbalanceBps: fixed.MustBps(100),
		MaxUnhedgedNotional:  execution.MoneyLimit{Asset: spec.AssetUSDT, Amount: fixedInt(t, "500")},
		MaxGroupDailyLoss:    execution.MoneyLimit{Asset: spec.AssetUSDT, Amount: fixedInt(t, "5000")},
		MaxSlippageBps:       fixed.MustBps(50),
		PriceRelaxSteps:      2,
		Legs: []execution.HedgeGroupLegConfig{
			{
				Realm:            spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "spot_leg"},
				SleeveID:         "CARRY",
				InstrumentID:     btcSpot,
				Board:            spec.BoardSPOT,
				HedgeRatio:       fixedInt(t, "1"),
				MaxOrderNotional: execution.MoneyLimit{Asset: spec.AssetUSDT, Amount: fixedInt(t, "200000")},
			},
			{
				Realm:            spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "perp_leg"},
				SleeveID:         "CARRY",
				InstrumentID:     btcPerp,
				Board:            spec.BoardPERP,
				HedgeRatio:       fixedInt(t, "1"),
				MaxOrderNotional: execution.MoneyLimit{Asset: spec.AssetUSDT, Amount: fixedInt(t, "200000")},
				MinFreeMargin:    execution.MoneyLimit{Asset: spec.AssetUSDT, Amount: fixedInt(t, minPerpMargin)},
			},
		},
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return doc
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
	hgPath := filepath.Join(dir, "hg.json")
	writeTestBinanceHedgeGroupJSON(t, hgPath, "hg_guard", "100")

	cases := []struct {
		name string
		args []string
	}{
		{"allow_unverified_rejected", []string{"live", "--allow-unverified", "--mode=paper"}},
		{"hedge_group_missing_strategy", []string{"live", "--hedge-group-config=" + hgPath}},
		{"hedge_group_exclusive_venue", []string{"live", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry", "--venue=BINANCE"}},
		{"hedge_group_exclusive_account", []string{"live", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry", "--account=default"}},
		{"hedge_group_exclusive_bar_interval", []string{"live", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry", "--bar-interval=1h"}},
		{"hedge_group_exclusive_universe", []string{"live", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry", "--universe=BINANCE:spot:BTCUSDT"}},
		{"hedge_group_exclusive_sleeves", []string{"live", "--hedge-group-config=" + hgPath, "--sleeves-config=" + sleevePath, "--strategy=crypto_funding_carry"}},
		{"hedge_group_exclusive_slippage", []string{"live", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry", "--max-slippage-bps=25"}},
		{"hedge_group_live_needs_confirm_receipt", []string{"live", "--mode=live", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry"}},
		{"dissolve_without_config", []string{"live", "--dissolve"}},
		{"dissolve_forbids_strategy", []string{"live", "--dissolve", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry"}},
		{"dissolve_forbids_confirm_live", []string{"live", "--dissolve", "--hedge-group-config=" + hgPath, "--confirm-live=true"}},
		{"dissolve_forbids_once", []string{"live", "--dissolve", "--hedge-group-config=" + hgPath, "--once=true"}},
		{"dissolve_forbids_bootstrap", []string{"live", "--dissolve", "--hedge-group-config=" + hgPath, "--bootstrap-from-broker=true"}},
		{"dissolve_env_mismatch", []string{"live", "--mode=live", "--dissolve", "--hedge-group-config=" + hgPath}},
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
		{"flatten_hedge_group_non_member", []string{"emergency-flatten", "--realm=paper/BINANCE/other", "--hedge-group-config=" + hgPath, "--realm-root=" + dir}},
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
		deadline := time.Now().Add(180 * time.Second)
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

func TestHedgeGroupSpotPerpCarryAndReplayMultiRealmForensic(t *testing.T) {
	binSrv := newMockBinanceRESTServer(t)
	defer binSrv.Close()
	store := liveTestStore(map[string]string{
		"BINANCE_PAPER_ACC_SPOT_LEG_API_KEY":    "sk",
		"BINANCE_PAPER_ACC_SPOT_LEG_API_SECRET": "ss",
		"BINANCE_PAPER_ACC_PERP_LEG_API_KEY":    "pk",
		"BINANCE_PAPER_ACC_PERP_LEG_API_SECRET": "ps",
	})
	dir, err := os.MkdirTemp("", "ps-hg1-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	realmRoot := filepath.Join(dir, "r")
	hgPath := filepath.Join(dir, "hg.json")
	doc := writeTestBinanceHedgeGroupJSON(t, hgPath, "carry_btc", "100")

	rc := runLiveWithEnv([]string{
		"--mode=paper", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry",
		"--bootstrap-from-broker=true", "--once=true", "--realm-root=" + realmRoot,
	}, liveEnv{store: store, binanceRESTURL: binSrv.URL})
	if rc != 0 {
		t.Fatalf("hedge group carry live failed: exit=%d", rc)
	}

	spotRealm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "spot_leg"}
	perpRealm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "perp_leg"}
	for _, r := range []spec.Realm{spotRealm, perpRealm} {
		if _, ok, err := execution.ReadHedgeGroupRef(execution.RealmDir(realmRoot, r)); err != nil || !ok {
			t.Fatalf("expected hedge_group.ref in %s: ok=%v err=%v", r, ok, err)
		}
	}

	standaloneRC := runLiveWithEnv([]string{
		"--mode=paper", "--venue=BINANCE", "--account=spot_leg", "--strategy=crypto_funding_carry",
		"--universe=BINANCE:spot:BTCUSDT", "--once=true", "--realm-root=" + realmRoot,
	}, liveEnv{store: store, binanceRESTURL: binSrv.URL})
	if standaloneRC != 2 {
		t.Fatalf("expected standalone live exit 2 when hedge_group.ref exists, got %d", standaloneRC)
	}

	groupDir := execution.HedgeGroupDir(realmRoot, spec.EnvPaper, doc.HedgeGroupID)
	groupSnap, err := execution.LoadAndVerifySnapshot(execution.RealmSnapshotPath(groupDir))
	if err != nil {
		t.Fatalf("LoadAndVerifySnapshot group: %v", err)
	}
	res, err := execution.ReplayMultiRealmForensic(groupDir, execution.MultiRealmReplayConfig{
		Registry:        loadTestCLIRegistry(t),
		HedgeGroupPath:  hgPath,
		StrategyFactory: newCryptoFundingCarryStrat,
	})
	if err != nil {
		t.Fatalf("ReplayMultiRealmForensic: %v", err)
	}
	if res.FinalWALSeq == 0 || res.RollingHash == (runtime.Hash32{}) || res.CoordinatorState.HedgeGroupID != doc.HedgeGroupID {
		t.Fatalf("unexpected group replay result: seq=%d hash=%x coord=%+v", res.FinalWALSeq, res.RollingHash, res.CoordinatorState)
	}
	if groupSnap.SnapshotWALSeq > 0 && res.RollingHash != groupSnap.RollingHash {
		t.Fatalf("group snapshot hash mismatch")
	}
}

func TestHedgeGroupDissolveAndMultiRealmEmergencyFlattenE2E(t *testing.T) {
	reg := loadTestCLIRegistry(t)
	dir, err := os.MkdirTemp("", "ps-hg2-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	realmRoot := filepath.Join(dir, "r")
	hgPath := filepath.Join(dir, "hg.json")
	writeTestBinanceHedgeGroupJSON(t, hgPath, "carry_dissolve", "100")

	spotID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	perpID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	spotRealm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "spot_leg"}
	perpRealm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "perp_leg"}

	spotExec := &mockFlattenExec{
		reg: reg, ids: []spec.InstrumentID{spotID}, boards: map[spec.InstrumentID]spec.Board{spotID: spec.BoardSPOT},
		cash:  map[spec.AssetID]fixed.Int128{spec.AssetUSDT: fixedInt(t, "10000")},
		marks: map[spec.InstrumentID]execution.MarkReport{spotID: {Price: fixedInt(t, "50000"), BidPrice: fixedInt(t, "50000"), AskPrice: fixedInt(t, "50000"), HasBid: true, HasAsk: true}},
	}
	perpExec := &mockFlattenExec{
		reg: reg, ids: []spec.InstrumentID{perpID}, boards: map[spec.InstrumentID]spec.Board{perpID: spec.BoardPERP},
		cash:  map[spec.AssetID]fixed.Int128{spec.AssetUSDT: fixedInt(t, "10000")},
		marks: map[spec.InstrumentID]execution.MarkReport{perpID: {Price: fixedInt(t, "50000")}},
	}

	spotReady := make(chan struct{})
	perpReady := make(chan struct{})
	pfLive := func(r spec.Realm, _ spec.MarketType) (execution.VenuePorts, error) {
		if r == spotRealm {
			return execution.VenuePorts{Exec: spotExec, Feed: &mockBlockingFeed{block: true, ready: spotReady}}, nil
		}
		return execution.VenuePorts{Exec: perpExec, Feed: &mockBlockingFeed{block: true, ready: perpReady}}, nil
	}
	pfSync := func(r spec.Realm, _ spec.MarketType) (execution.VenuePorts, error) {
		if r == spotRealm {
			return execution.VenuePorts{Exec: spotExec, Feed: &mockBlockingFeed{block: false}}, nil
		}
		return execution.VenuePorts{Exec: perpExec, Feed: &mockBlockingFeed{block: false}}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- runLiveWithEnv([]string{
			"--mode=paper", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry",
			"--bootstrap-from-broker=true", "--poll-interval=10s", "--realm-root=" + realmRoot,
		}, liveEnv{ctx: ctx, portFactory: pfLive, registry: reg})
	}()
	<-spotReady
	<-perpReady
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, err1 := os.Stat(execution.RealmSockPath(execution.RealmDir(realmRoot, spotRealm)))
		_, err2 := os.Stat(execution.RealmSockPath(execution.RealmDir(realmRoot, perpRealm)))
		if err1 == nil && err2 == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("member realm.sock files did not appear")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if rc := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/BINANCE/spot_leg", "--hedge-group-config=" + hgPath, "--force-venue-state=true", "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pfSync, registry: reg}); rc != 2 {
		cancel()
		<-done
		t.Fatalf("expected exit 2 for --force-venue-state while group daemon runs, got %d", rc)
	}
	if rc := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/BINANCE/spot_leg", "--hedge-group-config=" + hgPath, "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pfSync, registry: reg}); rc != 0 {
		cancel()
		<-done
		t.Fatalf("online multi-realm IPC emergency-flatten exit=%d, want 0", rc)
	}
	cancel()
	if rc := <-done; rc != 0 && !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("live hedge group daemon exited %d", rc)
	}

	spotExec.positions = []execution.VenuePositionReport{{
		InstrumentID: spotID, SignedQty: fixedInt(t, "1"), EntryPrice: fixedInt(t, "50000"),
		MarkPrice: fixedInt(t, "50000"), MarginMode: spec.MarginCashOnly,
	}}
	perpExec.positions = []execution.VenuePositionReport{{
		InstrumentID: perpID, SignedQty: fixedInt(t, "-1"), EntryPrice: fixedInt(t, "50000"),
		MarkPrice: fixedInt(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: fixedInt(t, "5000"),
	}}
	if rc := runLiveWithEnv([]string{
		"--mode=paper", "--dissolve", "--hedge-group-config=" + hgPath, "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pfSync, registry: reg}); rc != 2 {
		t.Fatalf("expected non-flat --dissolve exit 2, got %d", rc)
	}
	if _, ok, err := execution.ReadHedgeGroupRef(execution.RealmDir(realmRoot, spotRealm)); err != nil || !ok {
		t.Fatalf("expected hedge_group.ref preserved on refused dissolve")
	}

	spotExec.clearOnOrder = true
	perpExec.clearOnOrder = true
	if rc := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/BINANCE/spot_leg", "--hedge-group-config=" + hgPath, "--force-venue-state=true", "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pfSync, registry: reg}); rc != 0 {
		t.Fatalf("offline multi-realm emergency-flatten exit=%d, want 0", rc)
	}

	if rc := runLiveWithEnv([]string{
		"--mode=paper", "--dissolve", "--hedge-group-config=" + hgPath, "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pfSync, registry: reg}); rc != 0 {
		t.Fatalf("flat --dissolve exit=%d, want 0", rc)
	}
	for _, r := range []spec.Realm{spotRealm, perpRealm} {
		if _, ok, err := execution.ReadHedgeGroupRef(execution.RealmDir(realmRoot, r)); err != nil || ok {
			t.Fatalf("expected hedge_group.ref removed from %s after dissolve: ok=%v err=%v", r, ok, err)
		}
	}

	if rc := runLiveWithEnv([]string{
		"--mode=paper", "--venue=BINANCE", "--account=spot_leg", "--strategy=crypto_funding_carry",
		"--universe=BINANCE:spot:BTCUSDT", "--bootstrap-from-broker=true", "--once=true", "--realm-root=" + realmRoot,
	}, liveEnv{portFactory: pfSync, registry: reg}); rc != 0 {
		t.Fatalf("standalone spot_leg after dissolve exit=%d, want 0", rc)
	}
}

func TestHedgeGroupCoordinatorDeleverageCLI(t *testing.T) {
	reg := loadTestCLIRegistry(t)
	dir, err := os.MkdirTemp("", "ps-hg-dlv-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	realmRoot := filepath.Join(dir, "r")
	hgPath := filepath.Join(dir, "hg.json")
	doc := writeTestBinanceHedgeGroupJSON(t, hgPath, "carry_dlv", "6000")

	spotID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	perpID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	spotRealm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "spot_leg"}

	spotExec := &mockFlattenExec{
		reg: reg, ids: []spec.InstrumentID{spotID}, boards: map[spec.InstrumentID]spec.Board{spotID: spec.BoardSPOT},
		cash:  map[spec.AssetID]fixed.Int128{spec.AssetUSDT: fixedInt(t, "5000")},
		marks: map[spec.InstrumentID]execution.MarkReport{spotID: {Price: fixedInt(t, "50000"), BidPrice: fixedInt(t, "50000"), AskPrice: fixedInt(t, "50000"), HasBid: true, HasAsk: true}},
		positions: []execution.VenuePositionReport{{
			InstrumentID: spotID, SignedQty: fixedInt(t, "1"), EntryPrice: fixedInt(t, "50000"),
			MarkPrice: fixedInt(t, "50000"), MarginMode: spec.MarginCashOnly,
		}},
		clearOnOrder: true,
	}
	perpExec := &mockFlattenExec{
		reg: reg, ids: []spec.InstrumentID{perpID}, boards: map[spec.InstrumentID]spec.Board{perpID: spec.BoardPERP},
		cash:  map[spec.AssetID]fixed.Int128{spec.AssetUSDT: fixedInt(t, "5000")},
		marks: map[spec.InstrumentID]execution.MarkReport{perpID: {Price: fixedInt(t, "50000")}},
		positions: []execution.VenuePositionReport{{
			InstrumentID: perpID, SignedQty: fixedInt(t, "-1"), EntryPrice: fixedInt(t, "50000"),
			MarkPrice: fixedInt(t, "50000"), MarginMode: spec.MarginCross, InitialMargin: fixedInt(t, "5000"),
		}},
		clearOnOrder: true,
	}
	nowUs := time.Now().UTC().UnixMicro()
	ts := timeline.Timestamps{SourceEvent: nowUs + 1000, SourceAvailable: nowUs + 1000, LocalReceived: nowUs + 1000}
	spotFeed := &scriptStreamFeed{events: []execution.FeedEvent{{
		InstrumentID: spotID, Board: spec.BoardSPOT,
		Fact: timeline.NewQuoteL1Fact(ts, 0, timeline.QuoteL1Payload{
			BidPrice: fixedInt(t, "50000"), BidQty: fixedInt(t, "1"),
			AskPrice: fixedInt(t, "50000"), AskQty: fixedInt(t, "1"),
		}),
	}}}
	perpFeed := &scriptStreamFeed{events: []execution.FeedEvent{{
		InstrumentID: perpID, Board: spec.BoardPERP,
		Fact: timeline.NewMarkIndexFact(ts, 0, timeline.MarkIndexPayload{
			Mark: fixedInt(t, "50000"), Index: fixedInt(t, "50000"),
		}),
	}}}

	sink := &captureAlertSink{hitCh: make(chan execution.AlertEvent, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- runLiveWithEnv([]string{
			"--mode=paper", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry",
			"--bootstrap-from-broker=true", "--poll-interval=10ms", "--realm-root=" + realmRoot,
		}, liveEnv{
			ctx: ctx, alertSink: sink, registry: reg,
			portFactory: func(r spec.Realm, _ spec.MarketType) (execution.VenuePorts, error) {
				if r == spotRealm {
					return execution.VenuePorts{Exec: spotExec, Feed: spotFeed}, nil
				}
				return execution.VenuePorts{Exec: perpExec, Feed: perpFeed}, nil
			},
		})
	}()

	walPath := filepath.Join(execution.RealmWALDir(execution.HedgeGroupDir(realmRoot, spec.EnvPaper, doc.HedgeGroupID)), "group.wal.jsonl")
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(walPath)
		if err == nil && strings.Contains(string(b), `"kind":"COORD"`) {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("timed out waiting for COORD transition in group.wal.jsonl (err=%v)", err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()
	<-done

	groupDir := execution.HedgeGroupDir(realmRoot, spec.EnvPaper, doc.HedgeGroupID)
	res, err := execution.ReplayMultiRealmForensic(groupDir, execution.MultiRealmReplayConfig{
		Registry:        reg,
		HedgeGroupPath:  hgPath,
		StrategyFactory: newCryptoFundingCarryStrat,
	})
	if err != nil {
		t.Fatalf("ReplayMultiRealmForensic deleverage: %v", err)
	}
	if res.CoordinatorState.HedgeGroupID != doc.HedgeGroupID || res.FinalWALSeq == 0 {
		t.Fatalf("unexpected replay coordinator state: %+v seq=%d", res.CoordinatorState, res.FinalWALSeq)
	}
}

type mockHLOrder struct {
	oid    int64
	cloid  string
	sz     string
	px     string
	side   string
	status string
}

type mockHLState struct {
	mu             sync.Mutex
	exchanges      []string
	orders         map[int64]*mockHLOrder
	cloidToOID     map[string]int64
	fills          []map[string]any
	positions      []map[string]any
	accountValue   string
	nextOID        int64
	fillNextOrder  bool
	enableBackfill bool
	wsQueue        chan string
}

func newMockHLState(acctVal string) *mockHLState {
	return &mockHLState{
		orders:       make(map[int64]*mockHLOrder),
		cloidToOID:   make(map[string]int64),
		accountValue: acctVal,
		nextOID:      100,
		wsQueue:      make(chan string, 32),
	}
}

func newMockHyperliquidServer(t *testing.T, st *mockHLState) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/info":
			handleMockHLInfo(w, r, st)
		case "/exchange":
			handleMockHLExchange(w, r, st)
		case "/ws":
			handleMockHLWS(w, r, st)
		default:
			http.NotFound(w, r)
		}
	}))
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	return srv, wsURL
}

func handleMockHLInfo(w http.ResponseWriter, r *http.Request, st *mockHLState) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Type string `json:"type"`
		OID  any    `json:"oid"`
	}
	_ = json.Unmarshal(body, &req)
	nowMs := time.Now().UTC().UnixMilli()
	w.Header().Set("Date", time.UnixMilli(nowMs).UTC().Format(http.TimeFormat))
	switch req.Type {
	case "exchangeStatus":
		_ = json.NewEncoder(w).Encode(map[string]any{"time": nowMs})
	case "perpDexs":
		_, _ = w.Write([]byte(`[null]`))
	case "metaAndAssetCtxs":
		_, _ = w.Write([]byte(`[{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}],"marginTables":[]},[{"markPx":"50000","oraclePx":"50000","funding":"0.0005"}]]`))
	case "clearinghouseState":
		st.mu.Lock()
		acctVal := st.accountValue
		pos := append([]map[string]any(nil), st.positions...)
		st.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"marginSummary":      map[string]any{"accountValue": acctVal, "totalRawUsd": acctVal},
			"crossMarginSummary": map[string]any{"accountValue": acctVal, "totalRawUsd": acctVal},
			"assetPositions":     pos,
		})
	case "frontendOpenOrders":
		writeMockHLOpenOrders(w, st)
	case "orderStatus":
		writeMockHLOrderStatus(w, st, req.OID)
	case "userFillsByTime":
		st.mu.Lock()
		fills := append([]map[string]any(nil), st.fills...)
		st.mu.Unlock()
		_ = json.NewEncoder(w).Encode(fills)
	case "userFunding", "userNonFundingLedgerUpdates":
		_, _ = w.Write([]byte(`[]`))
	case "candleSnapshot":
		st.mu.Lock()
		on := st.enableBackfill
		st.mu.Unlock()
		if !on {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"t": nowMs - 3600_000, "T": nowMs - 1000, "s": "BTC", "i": "1h",
			"o": "50000", "c": "50000", "h": "50100", "l": "49900", "v": "10",
		}})
	case "fundingHistory":
		st.mu.Lock()
		on := st.enableBackfill
		st.mu.Unlock()
		if !on {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"coin": "BTC", "time": nowMs - 1000, "fundingRate": "0.0005", "premium": "0.0001",
		}})
	default:
		http.NotFound(w, r)
	}
}

func writeMockHLOpenOrders(w http.ResponseWriter, st *mockHLState) {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]map[string]any, 0)
	for _, ord := range st.orders {
		if ord.status != "open" {
			continue
		}
		out = append(out, map[string]any{
			"coin": "BTC", "oid": ord.oid, "cloid": ord.cloid, "side": ord.side,
			"limitPx": ord.px, "sz": ord.sz, "origSz": ord.sz, "timestamp": time.Now().UTC().UnixMilli(),
		})
	}
	_ = json.NewEncoder(w).Encode(out)
}

func writeMockHLOrderStatus(w http.ResponseWriter, st *mockHLState, rawOID any) {
	st.mu.Lock()
	defer st.mu.Unlock()
	var target *mockHLOrder
	switch v := rawOID.(type) {
	case float64:
		target = st.orders[int64(v)]
	case string:
		if oid, ok := st.cloidToOID[strings.ToLower(v)]; ok {
			target = st.orders[oid]
		}
	}
	if target == nil {
		_, _ = w.Write([]byte(`{"status":"unknownOid"}`))
		return
	}
	remSz := target.sz
	if target.status == "filled" {
		remSz = "0"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": "order",
		"order": map[string]any{
			"order": map[string]any{
				"coin": "BTC", "oid": target.oid, "cloid": target.cloid,
				"side": target.side, "limitPx": target.px, "sz": remSz, "origSz": target.sz,
			},
			"status":          target.status,
			"statusTimestamp": time.Now().UTC().UnixMilli(),
		},
	})
}

func handleMockHLExchange(w http.ResponseWriter, r *http.Request, st *mockHLState) {
	body, _ := io.ReadAll(r.Body)
	var env struct {
		Action struct {
			Type   string `json:"type"`
			Orders []struct {
				IsBuy      bool   `json:"b"`
				Px         string `json:"p"`
				Sz         string `json:"s"`
				ReduceOnly bool   `json:"r"`
				Cloid      string `json:"c"`
			} `json:"orders"`
			Cancels []struct {
				OID   int64  `json:"o"`
				Cloid string `json:"cloid"`
			} `json:"cancels"`
		} `json:"action"`
	}
	_ = json.Unmarshal(body, &env)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.exchanges = append(st.exchanges, env.Action.Type)
	switch env.Action.Type {
	case "order":
		statuses := applyMockHLOrderExchange(st, env.Action.Orders)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"response": map[string]any{
				"type": "order",
				"data": map[string]any{"statuses": statuses},
			},
		})
	case "cancel", "cancelByCloid":
		for _, c := range env.Action.Cancels {
			if c.OID > 0 {
				if ord := st.orders[c.OID]; ord != nil {
					ord.status = "canceled"
				}
			}
			if c.Cloid != "" {
				if oid, ok := st.cloidToOID[strings.ToLower(c.Cloid)]; ok && st.orders[oid] != nil {
					st.orders[oid].status = "canceled"
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ok",
			"response": map[string]any{"type": "cancel", "data": map[string]any{"statuses": []string{"success"}}},
		})
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   "ok",
			"response": map[string]any{"type": env.Action.Type, "data": map[string]any{"statuses": []string{"success"}}},
		})
	}
}

func applyMockHLOrderExchange(st *mockHLState, orders []struct {
	IsBuy      bool   `json:"b"`
	Px         string `json:"p"`
	Sz         string `json:"s"`
	ReduceOnly bool   `json:"r"`
	Cloid      string `json:"c"`
}) []map[string]any {
	statuses := make([]map[string]any, 0, len(orders))
	nowMs := time.Now().UTC().UnixMilli()
	for _, o := range orders {
		st.nextOID++
		oid := st.nextOID
		side := "A"
		if o.IsBuy {
			side = "B"
		}
		rec := &mockHLOrder{oid: oid, cloid: o.Cloid, sz: o.Sz, px: o.Px, side: side, status: "open"}
		if st.fillNextOrder {
			rec.status = "filled"
			st.fills = append(st.fills, map[string]any{
				"coin": "BTC", "px": o.Px, "sz": o.Sz, "side": side,
				"time": nowMs, "oid": oid, "tid": oid + 8000, "fee": "0.25", "feeToken": "USDC", "cloid": o.Cloid,
			})
			if o.ReduceOnly {
				st.positions = nil
			} else {
				st.positions = []map[string]any{{
					"position": map[string]any{
						"coin": "BTC", "szi": o.Sz, "entryPx": o.Px,
						"positionValue": "500", "unrealizedPnl": "0", "marginUsed": "12.5",
					},
				}}
			}
			statuses = append(statuses, map[string]any{"filled": map[string]any{"oid": oid}})
		} else {
			statuses = append(statuses, map[string]any{"resting": map[string]any{"oid": oid}})
		}
		st.orders[oid] = rec
		if o.Cloid != "" {
			st.cloidToOID[strings.ToLower(o.Cloid)] = oid
		}
	}
	return statuses
}

func handleMockHLWS(w http.ResponseWriter, r *http.Request, st *mockHLState) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n")
	_ = rw.Flush()
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	}()
	for {
		select {
		case <-done:
			return
		case msg := <-st.wsQueue:
			_ = writeUnmaskedWSTextFrame(conn, []byte(msg))
		}
	}
}

func writeUnmaskedWSTextFrame(w io.Writer, payload []byte) error {
	hdr := []byte{0x81}
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, byte(n))
	default:
		hdr = append(hdr, 126, 0, 0)
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
	}
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

const (
	hlTestPrivHex = "0xac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80"
	hlTestAcct    = "0x1111111111111111111111111111111111111111"
)

func hlTestSecretsMap(accts ...string) map[string]string {
	m := make(map[string]string, len(accts)*2)
	for _, acct := range accts {
		upper := strings.ToUpper(acct)
		m["HYPERLIQUID_PAPER_"+upper+"_AGENT_PRIVATE_KEY"] = hlTestPrivHex
		m["HYPERLIQUID_PAPER_"+upper+"_ACCOUNT_ADDRESS"] = hlTestAcct
	}
	return m
}

func TestLiveHyperliquidSingleRealmPaperAndForensic(t *testing.T) {
	st := newMockHLState("10000")
	st.enableBackfill = true
	hlSrv, wsURL := newMockHyperliquidServer(t, st)
	defer hlSrv.Close()
	store := liveTestStore(hlTestSecretsMap("hl1"))
	realmRoot := t.TempDir()

	rc := runLiveWithEnv([]string{
		"--mode=paper", "--venue=HYPERLIQUID", "--account=hl1", "--strategy=crypto_funding_carry",
		"--universe=HYPERLIQUID:perp:BTC", "--bootstrap-from-broker=true", "--once=true", "--realm-root=" + realmRoot,
	}, liveEnv{store: store, hlRESTURL: hlSrv.URL, hlWSURL: wsURL})
	if rc != 0 {
		t.Fatalf("HYPERLIQUID paper live failed: exit=%d", rc)
	}
	realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "hl1"}
	realmDir := execution.RealmDir(realmRoot, realm)
	_, recs, err := execution.ReadFramedLogReadOnly(execution.RealmActiveWALPath(realmDir))
	if err != nil {
		t.Fatal(err)
	}
	var sawBar, sawBootstrap bool
	for _, rec := range recs {
		switch rec.Kind {
		case execution.WALKindFACT:
			if len(rec.PayloadJSON) > 0 && strings.Contains(string(rec.PayloadJSON), `"Open"`) {
				sawBar = true
			}
		case execution.WALKindLedgerEvent:
			if strings.Contains(string(rec.PayloadJSON), `"bootstrap"`) {
				sawBootstrap = true
			}
		}
	}
	if !sawBootstrap || !sawBar {
		t.Fatalf("missing expected WAL records on HYPERLIQUID once run: boot=%v bar=%v", sawBootstrap, sawBar)
	}
	snap, err := execution.LoadAndVerifySnapshot(execution.RealmSnapshotPath(realmDir))
	if err != nil || snap.StrategyID != "crypto_funding_carry_v1" || snap.SHA256 == "" {
		t.Fatalf("LoadAndVerifySnapshot HYPERLIQUID: snap=%+v err=%v", snap, err)
	}
	if badRC := runLiveWithEnv([]string{
		"--mode=live", "--venue=HYPERLIQUID", "--account=hl1", "--strategy=crypto_funding_carry",
		"--universe=HYPERLIQUID:perp:BTC", "--realm-root=" + realmRoot,
	}, liveEnv{store: store, hlRESTURL: hlSrv.URL, hlWSURL: wsURL}); badRC != 2 {
		t.Fatalf("expected exit 2 for live HYPERLIQUID missing receipt/confirm, got %d", badRC)
	}
	if badMktRC := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/HYPERLIQUID/hl1", "--market-type=spot", "--realm-root=" + realmRoot,
	}, liveEnv{store: store, hlRESTURL: hlSrv.URL, hlWSURL: wsURL}); badMktRC != 2 {
		t.Fatalf("expected exit 2 for HYPERLIQUID --market-type=spot, got %d", badMktRC)
	}
}

type barBarrierFeed struct {
	inner execution.FeedEventSource
}

func (b *barBarrierFeed) BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]execution.FeedEvent, error) {
	return b.inner.BackfillRange(ctx, fromByInstrumentKind, toUs)
}

func (b *barBarrierFeed) Stream(ctx context.Context) (<-chan execution.FeedEvent, <-chan error) {
	inEv, inErr := b.inner.Stream(ctx)
	outEv := make(chan execution.FeedEvent, 64)
	go func() {
		defer close(outEv)
		for ev := range inEv {
			select {
			case outEv <- ev:
			case <-ctx.Done():
				return
			}
			if ev.Fact.Kind == timeline.FactBar {
				wm := execution.FeedEvent{
					InstrumentID: ev.InstrumentID, Board: ev.Board,
					Fact: timeline.NewHorizonWatermarkFact(ev.Fact.TS, 0, true),
				}
				select {
				case outEv <- wm:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return outEv, inErr
}

type hlOnChainScriptStrat struct {
	mu          sync.Mutex
	t           *testing.T
	realm       spec.Realm
	id          spec.InstrumentID
	step        int
	cancelSent  bool
	fillOrdSent bool
}

func (s *hlOnChainScriptStrat) Ready() bool           { return true }
func (s *hlOnChainScriptStrat) CanonicalSpec() string { return "{}" }
func (s *hlOnChainScriptStrat) OnWarmupFact(_ timeline.Causal[timeline.Fact], _ runtime.PortfolioView) error {
	return nil
}
func (s *hlOnChainScriptStrat) OnFact(_ timeline.Causal[timeline.Fact], _ runtime.PortfolioView) error {
	return nil
}
func (s *hlOnChainScriptStrat) Snapshot() ([]byte, error) { return []byte("{}"), nil }
func (s *hlOnChainScriptStrat) Restore([]byte) error      { return nil }
func (s *hlOnChainScriptStrat) OnDecision(availUs int64, v runtime.PortfolioView) ([]runtime.Intent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.step++
	wo := v.WorkingOrders(s.realm, s.id)
	switch {
	case s.step == 1:
		return []runtime.Intent{{
			IntentID: fmt.Sprintf("hl-sub-%d", availUs), Action: runtime.IntentSubmit, Realm: s.realm,
			InstrumentID: s.id, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC,
			Qty: fixedInt(s.t, "0.01"), LimitPrice: fixedInt(s.t, "49000"),
		}}, nil
	case !s.cancelSent && len(wo) > 0:
		s.cancelSent = true
		return []runtime.Intent{{
			IntentID: fmt.Sprintf("hl-can-%d", availUs), Action: runtime.IntentCancel, Realm: s.realm,
			InstrumentID: s.id, TargetClientOrderID: wo[0].ClientOrderID,
		}}, nil
	case s.cancelSent && !s.fillOrdSent && len(wo) == 0:
		s.fillOrdSent = true
		return []runtime.Intent{{
			IntentID: fmt.Sprintf("hl-fill-%d", availUs), Action: runtime.IntentSubmit, Realm: s.realm,
			InstrumentID: s.id, Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFIOC,
			Qty: fixedInt(s.t, "0.01"), LimitPrice: fixedInt(s.t, "50000"),
		}}, nil
	default:
		return nil, nil
	}
}

func TestLiveHyperliquidOnChainCLOBSubmitCancelFill(t *testing.T) {
	st := newMockHLState("10000")
	hlSrv, wsURL := newMockHyperliquidServer(t, st)
	defer hlSrv.Close()
	store := liveTestStore(hlTestSecretsMap("hl_clob"))
	realmRoot := t.TempDir()

	f, err := parseLiveFlags([]string{
		"--mode=paper", "--venue=HYPERLIQUID", "--account=hl_clob", "--strategy=crypto_funding_carry",
		"--universe=HYPERLIQUID:perp:BTC", "--bar-interval=1h", "--bootstrap-from-broker=true",
		"--poll-interval=150ms", "--poll-timeout=2s", "--realm-root=" + realmRoot,
	})
	if err != nil {
		t.Fatalf("parseLiveFlags: %v", err)
	}
	reg := loadTestCLIRegistry(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc := liveRunCtx{
		mode: spec.EnvPaper, reg: reg,
		env: liveEnv{ctx: ctx, store: store, registry: reg, hlRESTURL: hlSrv.URL, hlWSURL: wsURL},
	}
	cfg, ok := buildSingleRealmConfig(f, rc)
	if !ok {
		t.Fatal("buildSingleRealmConfig failed for HYPERLIQUID")
	}
	if cfg.AssetSpecProvider == nil || cfg.ExpectedVersions.AssetSpec != "" {
		t.Fatalf("unexpected provider/assetSpec: prov=%v spec=%q", cfg.AssetSpecProvider != nil, cfg.ExpectedVersions.AssetSpec)
	}
	basePF := cfg.PortFactory
	cfg.PortFactory = func(r spec.Realm, mkt spec.MarketType) (execution.VenuePorts, error) {
		ports, err := basePF(r, mkt)
		if err != nil {
			return execution.VenuePorts{}, err
		}
		if ports.Feed != nil {
			ports.Feed = &barBarrierFeed{inner: ports.Feed}
		}
		return ports, nil
	}
	realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "hl_clob"}
	btc := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"}
	newScript := func() runtime.Strategy { return &hlOnChainScriptStrat{t: t, realm: realm, id: btc} }
	cfg.StrategyFactory = newScript

	done := make(chan error, 1)
	go func() { done <- execution.RunLiveSingleRealm(ctx, cfg) }()

	baseMs := time.Now().UTC().Add(-4 * time.Hour).Truncate(time.Hour).UnixMilli()
	pushCandle := func(i int64) {
		msg, _ := json.Marshal(map[string]any{
			"channel": "candle",
			"data": map[string]any{
				"t": baseMs + i*3600_000, "T": baseMs + (i+1)*3600_000, "s": "BTC", "i": "1h",
				"o": "50000", "c": "50000", "h": "50100", "l": "49900", "v": "10", "x": true,
			},
		})
		st.wsQueue <- string(msg)
	}
	waitExchange := func(wantType string, wantCount int) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for {
			select {
			case rerr := <-done:
				t.Fatalf("RunLiveSingleRealm exited prematurely while waiting for %q: %v", wantType, rerr)
			default:
			}
			st.mu.Lock()
			cnt := 0
			for _, ex := range st.exchanges {
				if ex == wantType {
					cnt++
				}
			}
			st.mu.Unlock()
			if cnt >= wantCount {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %d %q exchanges", wantCount, wantType)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	walPath := execution.RealmActiveWALPath(execution.RealmDir(realmRoot, realm))
	waitWAL := func(pred func(execution.WALRecord) bool, label string) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for {
			_, recs, rerr := execution.ReadFramedLogReadOnly(walPath)
			if rerr == nil {
				for _, rec := range recs {
					if pred(rec) {
						return
					}
				}
			}
			select {
			case rerr := <-done:
				t.Fatalf("RunLiveSingleRealm exited prematurely while waiting for %s: %v", label, rerr)
			default:
			}
			if time.Now().After(deadline) {
				cancel()
				if dErr := <-done; dErr != nil && !errors.Is(dErr, context.Canceled) {
					t.Fatalf("RunLiveSingleRealm error before %s: %v", label, dErr)
				}
				t.Fatalf("timed out waiting for WAL %s record", label)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	pushCandle(1)
	waitExchange("order", 1)
	waitWAL(func(rec execution.WALRecord) bool { return rec.StateAfter == spec.StateAcked.String() }, "StateAcked")
	pushCandle(2)
	waitExchange("cancelByCloid", 1)
	waitWAL(func(rec execution.WALRecord) bool { return rec.StateAfter == spec.StateCanceled.String() }, "StateCanceled")
	st.mu.Lock()
	st.fillNextOrder = true
	st.mu.Unlock()
	pushCandle(3)
	waitExchange("order", 2)
	waitWAL(func(rec execution.WALRecord) bool { return rec.Kind == execution.WALKindFill }, "WALKindFill")
	cancel()
	if rerr := <-done; rerr != nil && !errors.Is(rerr, context.Canceled) {
		t.Fatalf("RunLiveSingleRealm(HYPERLIQUID): %v", rerr)
	}

	_, recs, err := execution.ReadFramedLogReadOnly(walPath)
	if err != nil {
		t.Fatal(err)
	}
	var sawSigned, sawSubmitted, sawCancel, sawFill bool
	for _, rec := range recs {
		if rec.Kind == execution.WALKindPreSubmit && rec.StateAfter == spec.StateSigned.String() {
			sawSigned = true
		}
		if rec.Kind == execution.WALKindEvent && rec.StateAfter == spec.StateAcked.String() {
			sawSubmitted = true
		}
		if rec.StateAfter == spec.StateCanceled.String() {
			sawCancel = true
		}
		if rec.Kind == execution.WALKindFill {
			sawFill = true
		}
	}
	if !sawSigned || !sawSubmitted || !sawCancel || !sawFill {
		t.Fatalf("missing WAL lifecycle flags: signed=%v acked=%v canceled=%v filled=%v", sawSigned, sawSubmitted, sawCancel, sawFill)
	}
	realmDir := execution.RealmDir(realmRoot, realm)
	interner := spec.NewMutableInternerFrom(nil)
	src, err := execution.OpenForensic(realmDir, execution.RealmSnapshotPath(realmDir), interner)
	if err != nil {
		t.Fatalf("OpenForensic: %v", err)
	}
	fRes, err := runtime.Run(context.Background(), runtime.RunConfig{
		Mode: runtime.RunModeForensicReplay, Registry: reg, Interner: interner,
		DefaultRealm: realm, DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDC, BarInterval: "1h",
		AssetSpecProvider: hlmargin.NewProvider(), MarginRules: hlmargin.NewProvider().MarginRules(),
	}, src, newScript())
	if err != nil || !fRes.ConservationOK || fRes.RollingHash == (runtime.Hash32{}) {
		t.Fatalf("forensic replay HYPERLIQUID CLOB failed: ok=%v err=%v hash=%x", fRes.ConservationOK, err, fRes.RollingHash)
	}
}

func writeTestBinanceHLHedgeGroupJSON(t *testing.T, path, groupID string) execution.HedgeGroupConfigDoc {
	t.Helper()
	btcSpot := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	btcHL := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"}
	doc := execution.HedgeGroupConfigDoc{
		HedgeGroupID:         groupID,
		ReportingCurrency:    spec.AssetUSDC,
		BarInterval:          "1h",
		RolloverRule:         spec.RolloverRule{Timezone: "UTC"},
		GracePeriodSec:       1,
		ImbalanceGraceSec:    1,
		MaxDeltaImbalanceBps: fixed.MustBps(100),
		MaxUnhedgedNotional:  execution.MoneyLimit{Asset: spec.AssetUSDC, Amount: fixedInt(t, "500")},
		MaxGroupDailyLoss:    execution.MoneyLimit{Asset: spec.AssetUSDC, Amount: fixedInt(t, "5000")},
		MaxSlippageBps:       fixed.MustBps(50),
		PriceRelaxSteps:      2,
		Legs: []execution.HedgeGroupLegConfig{
			{
				Realm:            spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "spot_leg"},
				SleeveID:         "CARRY",
				InstrumentID:     btcSpot,
				Board:            spec.BoardSPOT,
				HedgeRatio:       fixedInt(t, "1"),
				MaxOrderNotional: execution.MoneyLimit{Asset: spec.AssetUSDC, Amount: fixedInt(t, "200000")},
			},
			{
				Realm:            spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "hl_leg"},
				SleeveID:         "CARRY",
				InstrumentID:     btcHL,
				Board:            spec.BoardPERP,
				HedgeRatio:       fixedInt(t, "1"),
				MaxOrderNotional: execution.MoneyLimit{Asset: spec.AssetUSDC, Amount: fixedInt(t, "200000")},
				MinFreeMargin:    execution.MoneyLimit{Asset: spec.AssetUSDC, Amount: fixedInt(t, "100")},
			},
		},
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestHedgeGroupBinanceSpotHyperliquidPerpAndEmergencyFlattenE2E(t *testing.T) {
	binSrv := newMockBinanceRESTServer(t)
	defer binSrv.Close()
	hlSt := newMockHLState("10000")
	hlSrv, hlWSURL := newMockHyperliquidServer(t, hlSt)
	defer hlSrv.Close()

	secs := hlTestSecretsMap("hl_leg", "flat_hl")
	secs["BINANCE_PAPER_ACC_SPOT_LEG_API_KEY"] = "sk"
	secs["BINANCE_PAPER_ACC_SPOT_LEG_API_SECRET"] = "ss"
	store := liveTestStore(secs)

	dir, err := os.MkdirTemp("", "ps-bhl-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	realmRoot := filepath.Join(dir, "r")
	hgPath := filepath.Join(dir, "hg_bhl.json")
	doc := writeTestBinanceHLHedgeGroupJSON(t, hgPath, "carry_bhl")

	rc := runLiveWithEnv([]string{
		"--mode=paper", "--hedge-group-config=" + hgPath, "--strategy=crypto_funding_carry",
		"--bootstrap-from-broker=true", "--once=true", "--realm-root=" + realmRoot,
	}, liveEnv{store: store, binanceRESTURL: binSrv.URL, hlRESTURL: hlSrv.URL, hlWSURL: hlWSURL})
	if rc != 0 {
		t.Fatalf("Binance+HL hedge group live failed: exit=%d", rc)
	}

	spotRealm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "spot_leg"}
	hlRealm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "hl_leg"}
	for _, r := range []spec.Realm{spotRealm, hlRealm} {
		if _, ok, err := execution.ReadHedgeGroupRef(execution.RealmDir(realmRoot, r)); err != nil || !ok {
			t.Fatalf("expected hedge_group.ref in %s: ok=%v err=%v", r, ok, err)
		}
	}

	groupDir := execution.HedgeGroupDir(realmRoot, spec.EnvPaper, doc.HedgeGroupID)
	res, err := execution.ReplayMultiRealmForensic(groupDir, execution.MultiRealmReplayConfig{
		Registry:          loadTestCLIRegistry(t),
		HedgeGroupPath:    hgPath,
		StrategyFactory:   newCryptoFundingCarryStrat,
		AssetSpecProvider: hlmargin.NewProvider(),
	})
	if err != nil {
		t.Fatalf("ReplayMultiRealmForensic Binance+HL: %v", err)
	}
	if res.FinalWALSeq == 0 || res.RollingHash == (runtime.Hash32{}) {
		t.Fatalf("unexpected Binance+HL group replay: seq=%d hash=%x", res.FinalWALSeq, res.RollingHash)
	}

	if rc := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/HYPERLIQUID/hl_leg", "--hedge-group-config=" + hgPath, "--realm-root=" + realmRoot,
	}, liveEnv{store: store, binanceRESTURL: binSrv.URL, hlRESTURL: hlSrv.URL, hlWSURL: hlWSURL}); rc != 0 {
		t.Fatalf("multi-realm emergency-flatten on HYPERLIQUID leg failed: exit=%d", rc)
	}

	hlSt.mu.Lock()
	hlSt.fillNextOrder = true
	hlSt.positions = []map[string]any{{
		"position": map[string]any{
			"coin": "BTC", "szi": "-0.1", "entryPx": "50000",
			"positionValue": "5000", "unrealizedPnl": "0", "marginUsed": "125",
		},
	}}
	hlSt.exchanges = nil
	hlSt.mu.Unlock()
	if rc := runEmergencyFlattenWithEnv([]string{
		"--realm=paper/HYPERLIQUID/flat_hl", "--force-venue-state=true", "--realm-root=" + realmRoot,
	}, liveEnv{store: store, hlRESTURL: hlSrv.URL, hlWSURL: hlWSURL}); rc != 0 {
		t.Fatalf("HYPERLIQUID force-venue-state emergency-flatten without --market-type failed: exit=%d", rc)
	}
	hlSt.mu.Lock()
	sawReduceOrder := false
	for _, ex := range hlSt.exchanges {
		if ex == "order" {
			sawReduceOrder = true
		}
	}
	hlSt.mu.Unlock()
	if !sawReduceOrder {
		t.Fatal("expected emergency-flatten on HYPERLIQUID to submit signed order on /exchange")
	}
}

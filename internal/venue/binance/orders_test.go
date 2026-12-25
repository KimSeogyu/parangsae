package binance

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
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

func mustDec(t *testing.T, s string) fixed.Int128 {
	t.Helper()
	v, err := fixed.ParseQuantize(s, fixed.Int128{}, fixed.RoundTrunc)
	if err != nil {
		t.Fatalf("ParseQuantize(%q): %v", s, err)
	}
	return v
}

func testBinanceRegistry(t *testing.T, restURL, wsURL, wsAPIURL string) *spec.Registry {
	t.Helper()
	ru, err := url.Parse(restURL)
	if err != nil {
		t.Fatal(err)
	}
	eps := []spec.EndpointSpec{{Scheme: ru.Scheme, Host: ru.Host, Path: "/"}}
	if wsURL != "" {
		wu, err := url.Parse(wsURL)
		if err != nil {
			t.Fatal(err)
		}
		p := wu.Path
		if p == "" {
			p = "/"
		}
		eps = append(eps, spec.EndpointSpec{Scheme: wu.Scheme, Host: wu.Host, Path: p})
	}
	if wsAPIURL != "" {
		au, err := url.Parse(wsAPIURL)
		if err != nil {
			t.Fatal(err)
		}
		p := au.Path
		if p == "" {
			p = "/"
		}
		eps = append(eps, spec.EndpointSpec{Scheme: au.Scheme, Host: au.Host, Path: p})
	}
	venue := spec.VenueSpec{
		VenueID:                     spec.VenueIDBinance,
		ProtocolClass:               spec.OrderBookProtocol,
		SettlementCycle:             spec.SettlementT0,
		AllowThirdPartyFeeAsset:     true,
		AccountBaseCurrency:         spec.AssetUSDT,
		MarginCollateralHaircutBps:  map[spec.AssetID]fixed.Bps{spec.AssetUSDT: fixed.BpsZero},
		MarketOrderReserveBufferBps: fixed.MustBps(500),
		MaxFXStalenessDuration:      "5m",
		MaxFeedSilence:              "15s",
		MaxMarkJumpBps:              fixed.MustBps(500),
		ExecutionCalendar:           "24x7",
		RolloverRule:                spec.RolloverRule{Timezone: "UTC"},
		AllowedTIFs:                 []spec.TimeInForce{spec.TIFGTC, spec.TIFIOC, spec.TIFFOK, spec.TIFPostOnly},
		RiskFreeRateBpsByCurrency:   map[spec.AssetID]fixed.Bps{spec.AssetUSDT: fixed.BpsZero},
		AllowedEndpointsByEnv: map[spec.Env][]spec.EndpointSpec{
			spec.EnvPaper: eps,
			spec.EnvLive:  eps,
		},
	}
	btcSpot := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	btcPerp := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	insts := []spec.InstrumentSpec{
		{InstrumentID: btcSpot, Board: spec.BoardSPOT, AssetClass: spec.AssetCryptoSpotPerp, UnderlyingCode: "BTC", AllowFractionalQty: true, BaseCurrency: "BTC"},
		{InstrumentID: btcPerp, Board: spec.BoardPERP, AssetClass: spec.AssetCryptoSpotPerp, UnderlyingCode: "BTC", AllowFractionalQty: true, BaseCurrency: "BTC"},
	}
	listings := []spec.ListingSpec{
		{
			InstrumentID: btcSpot, Board: spec.BoardSPOT, EffectiveFrom: "2020-01-01T00:00:00Z",
			TickTable: []spec.TickBand{{MinPrice: fixed.Int128{}, TickSize: mustDec(t, "0.01")}},
			LotStep:   mustDec(t, "0.00001"), MinNotional: mustDec(t, "5"),
			QuoteAsset: spec.AssetUSDT, MarginAsset: spec.AssetUSDT, MarginMode: spec.MarginCashOnly,
			MakerFeeBps: fixed.MustBps(10), TakerFeeBps: fixed.MustBps(10), SlippageBps: fixed.MustBps(5),
			SellTaxSchedule: "none", MaxMarkStalenessDuration: "2m", UnderlyingReferenceCalendar: "24x7",
		},
		{
			InstrumentID: btcPerp, Board: spec.BoardPERP, EffectiveFrom: "2020-01-01T00:00:00Z",
			TickTable: []spec.TickBand{{MinPrice: fixed.Int128{}, TickSize: mustDec(t, "0.1")}},
			LotStep:   mustDec(t, "0.001"), MinNotional: mustDec(t, "5"),
			QuoteAsset: spec.AssetUSDT, MarginAsset: spec.AssetUSDT, MarginMode: spec.MarginCross,
			MakerFeeBps: fixed.MustBps(2), TakerFeeBps: fixed.MustBps(5), SlippageBps: fixed.MustBps(5),
			SellTaxSchedule: "none", AllowShort: true, ShortMaintenanceCollateralBps: fixed.NewSignedBps(10000),
			FundingIntervalDuration: "8h", MaxMarkStalenessDuration: "2m", UnderlyingReferenceCalendar: "24x7",
			MarginTiers: []spec.MarginTier{{
				MaxNotional: mustDec(t, "100000000"), IMRBps: fixed.MustBps(1000), MMRBps: fixed.MustBps(500), MaxLeverage: mustDec(t, "10"),
			}},
		},
	}
	reg, err := spec.NewRegistry([]spec.VenueSpec{venue}, insts, listings)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return reg
}

func TestCredsScrubAndConfigValidation(t *testing.T) {
	t.Setenv("BINANCE_PAPER_SPOT_API_KEY", "spot-key-secret-123")
	t.Setenv("BINANCE_PAPER_SPOT_API_SECRET", "spot-sec-value-456")
	t.Setenv("BINANCE_LIVE_ACC_SUB1_API_KEY", "sub1-key-abc")
	t.Setenv("BINANCE_LIVE_ACC_SUB1_API_SECRET", "sub1-sec-xyz")
	store := secrets.Load()
	prodReg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		prodReg, err = spec.LoadRegistry("../../../spec/markets")
	}
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	cfg, err := LoadConfigFromStore(store, spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, spec.MarketSpot, prodReg)
	if err != nil {
		t.Fatalf("LoadConfigFromStore: %v", err)
	}
	if strings.Contains(cfg.String(), "spot-key-secret-123") || strings.Contains(cfg.GoString(), "spot-sec-value-456") {
		t.Fatalf("config leaked secret: %s", cfg.String())
	}
	if !strings.Contains(cfg.String(), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in %s", cfg.String())
	}
	subCfg, err := LoadConfigFromStore(store, spec.Realm{Env: spec.EnvLive, VenueID: spec.VenueIDBinance, AccountID: "sub1"}, spec.MarketPerp, prodReg)
	if err != nil {
		t.Fatalf("LoadConfigFromStore named account: %v", err)
	}
	if subCfg.RESTBaseURL != PerpRESTLive || subCfg.WSBaseURL != PerpWSLive {
		t.Fatalf("unexpected live perp endpoints: %+v", subCfg)
	}
	badCfg := cfg
	badCfg.RESTBaseURL = "https://evil.example.com"
	if err := badCfg.ValidateAndNormalize(); !errors.Is(err, venuehttp.ErrEndpointHostNotAllowed) {
		t.Fatalf("expected ErrEndpointHostNotAllowed, got %v", err)
	}
	if _, err := LoadCredentials(nil, cfg.Realm, spec.MarketSpot); !errors.Is(err, ErrMissingCreds) {
		t.Fatalf("expected ErrMissingCreds on nil store, got %v", err)
	}
	rawErr := scrubErr(fmt.Errorf("https://api.binance.com?signature=abc&secret=spot-sec-value-456"), cfg.Creds.APIKey, cfg.Creds.APISecret)
	if strings.Contains(rawErr.Error(), "spot-sec-value-456") || strings.Contains(rawErr.Error(), "signature=abc") {
		t.Fatalf("scrubErr leaked secret: %v", rawErr)
	}
}

func TestHMACAuthAndQuerySigning(t *testing.T) {
	q := url.Values{}
	q.Set("symbol", "BTCUSDT")
	q.Set("side", "BUY")
	signed := signQuery(q, "my-secret", 1700000000000, 5000)
	parsed, err := url.ParseQuery(signed)
	if err != nil {
		t.Fatal(err)
	}
	sig := parsed.Get("signature")
	parsed.Del("signature")
	mac := hmac.New(sha256.New, []byte("my-secret"))
	_, _ = mac.Write([]byte(parsed.Encode()))
	want := hex.EncodeToString(mac.Sum(nil))
	if sig != want {
		t.Fatalf("signature mismatch: got %s want %s", sig, want)
	}
}

func TestSpotOrdersFillsPaginationAndValidation(t *testing.T) {
	var seenReduceOnly atomic.Bool
	var seenPostOnlyType atomic.Value
	var lastOrderClientID atomic.Value
	var tradePageCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-MBX-APIKEY") != "k1" {
			http.Error(w, "missing key", http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/order":
			if q.Get("reduceOnly") != "" {
				seenReduceOnly.Store(true)
			}
			seenPostOnlyType.Store(q.Get("type"))
			lastOrderClientID.Store(q.Get("newClientOrderId"))
			if q.Get("newClientOrderId") == "cid-reject" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":-2010,"msg":"Account has insufficient balance"}`))
				return
			}
			if q.Get("newClientOrderId") == "cid-500" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"code":-1000,"msg":"internal error"}`))
				return
			}
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":9001,"clientOrderId":"` + q.Get("newClientOrderId") + `","transactTime":1700000000100}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v3/order":
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":9001,"status":"CANCELED"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/order":
			if q.Get("origClientOrderId") == "cid-missing" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":-2013,"msg":"Order does not exist."}`))
				return
			}
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":9001,"clientOrderId":"cid-1","price":"50000","origQty":"1","executedQty":"1","cummulativeQuoteQty":"50000","status":"FILLED","type":"LIMIT","side":"SELL","time":1700000000000,"updateTime":1700000000200}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/myTrades":
			call := tradePageCalls.Add(1)
			if call == 1 {
				items := make([]map[string]any, tradesPageLimit)
				for i := range tradesPageLimit {
					items[i] = map[string]any{"id": i + 1, "orderId": 9001, "price": "50000", "qty": "0.0005", "commission": "0.01", "commissionAsset": "BNB", "time": 1700000000150}
				}
				_ = json.NewEncoder(w).Encode(items)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": tradesPageLimit + 1, "orderId": 9001, "price": "50000", "qty": "0.5", "commission": "0.25", "commissionAsset": "BNB", "time": 1700000000200},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/openOrders":
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":9002,"clientOrderId":"cid-open","price":"49000","origQty":"0.5","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","time":1700000000000,"updateTime":1700000000050}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v3/allOrders":
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":9002,"clientOrderId":"cid-open","price":"49000","origQty":"0.5","executedQty":"0","status":"NEW","type":"LIMIT","side":"BUY","time":1700000000000,"updateTime":1700000000050}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	btcSpot := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	reg := testBinanceRegistry(t, srv.URL, "ws://127.0.0.1:9/ws", "ws://127.0.0.1:9/ws-api/v3")
	cfg := Config{
		Realm: spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, MarketType: spec.MarketSpot,
		Registry: reg, RESTBaseURL: srv.URL, WSBaseURL: "ws://127.0.0.1:9/ws", WSAPIBaseURL: "ws://127.0.0.1:9/ws-api/v3",
		Creds: Credentials{APIKey: "k1", APISecret: "s1"}, Universe: []spec.InstrumentID{btcSpot},
	}
	ports, err := NewVenuePorts(cfg)
	if err != nil {
		t.Fatalf("NewVenuePorts: %v", err)
	}
	if ports.ScheduleCancel != nil {
		t.Fatalf("Spot must have nil ScheduleCancelPort")
	}
	c := ports.Exec.(*Client)
	if err := c.ScheduleCancel(context.Background(), []spec.InstrumentID{btcSpot}, 5000); err != nil {
		t.Fatalf("Spot ScheduleCancel should be no-op, got %v", err)
	}
	if _, err := c.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: cfg.Realm, ClientOrderID: "cid-bad-buy", InstrumentID: btcSpot,
		Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFIOC, Qty: mustDec(t, "0.1"), ReduceOnly: true,
	}); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("expected ErrOrderRejected for Spot ReduceOnly buy, got %v", err)
	}
	resp, err := c.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: cfg.Realm, ClientOrderID: "cid-post", InstrumentID: btcSpot,
		Side: spec.SideSell, OrderType: spec.OrderLimit, TIF: spec.TIFPostOnly, Qty: mustDec(t, "0.1"), LimitPrice: mustDec(t, "50000"), ReduceOnly: true,
	})
	if err != nil || resp.VenueOrderID != "9001" {
		t.Fatalf("SubmitOrder spot failed: resp=%+v err=%v", resp, err)
	}
	if seenReduceOnly.Load() {
		t.Fatalf("Spot wire order must not send reduceOnly")
	}
	if seenPostOnlyType.Load() != "LIMIT_MAKER" || lastOrderClientID.Load() != "cid-post" {
		t.Fatalf("unexpected wire type/cid: %v / %v", seenPostOnlyType.Load(), lastOrderClientID.Load())
	}
	if _, err := c.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: cfg.Realm, ClientOrderID: "cid-reject", InstrumentID: btcSpot,
		Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFIOC, Qty: mustDec(t, "0.1"),
	}); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("expected VenueRejectError wrapping ErrOrderRejected, got %v", err)
	}
	if _, err := c.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: cfg.Realm, ClientOrderID: "cid-500", InstrumentID: btcSpot,
		Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFIOC, Qty: mustDec(t, "0.1"),
	}); err == nil || errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("5xx error must NOT wrap ErrOrderRejected, got %v", err)
	}
	rep, err := c.QueryOrder(context.Background(), execution.QueryOrderReq{InstrumentID: btcSpot, ClientOrderID: "cid-1"})
	if err != nil || len(rep.Fills) != tradesPageLimit+1 || rep.FeeAsset != spec.AssetBNB {
		t.Fatalf("QueryOrder paginated fills failed: len=%d feeAsset=%s err=%v", len(rep.Fills), rep.FeeAsset, err)
	}
	if _, err := c.QueryOrder(context.Background(), execution.QueryOrderReq{InstrumentID: btcSpot, ClientOrderID: "cid-missing"}); !errors.Is(err, execution.ErrOrderNotFound) {
		t.Fatalf("expected ErrOrderNotFound on -2013, got %v", err)
	}
	open, err := c.QueryOpenOrders(context.Background(), []spec.InstrumentID{btcSpot})
	if err != nil || len(open) != 1 || open[0].ClientOrderID != "cid-open" {
		t.Fatalf("QueryOpenOrders failed: %+v err=%v", open, err)
	}
	unattr, err := c.QueryUnattributedOrders(context.Background(), 1700000000000000, 1700000001000000)
	if err != nil || len(unattr) != 1 {
		t.Fatalf("QueryUnattributedOrders failed: %+v err=%v", unattr, err)
	}
	if err := c.CancelOrder(context.Background(), execution.CancelOrderReq{Realm: cfg.Realm, InstrumentID: btcSpot, ClientOrderID: "cid-open", VenueOrderID: "9001"}); err != nil {
		t.Fatalf("CancelOrder failed: %v", err)
	}
}

func TestPerpOrdersScheduleCancelAccountLedgerAndMeta(t *testing.T) {
	var seenCountdown atomic.Bool
	var seenPerpReduceOnly atomic.Bool
	var seenGTX atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/fapi/v1/order":
			if q.Get("reduceOnly") == "true" {
				seenPerpReduceOnly.Store(true)
			}
			if q.Get("timeInForce") == "GTX" {
				seenGTX.Store(true)
			}
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":777,"clientOrderId":"` + q.Get("newClientOrderId") + `","updateTime":1700000000500}`))
		case r.Method == http.MethodPost && r.URL.Path == "/fapi/v1/countdownCancelAll":
			if q.Get("symbol") == "BTCUSDT" && q.Get("countdownTime") == "10000" {
				seenCountdown.Store(true)
			}
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","countdownTime":"10000"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/fapi/v2/account":
			_, _ = w.Write([]byte(`{"assets":[{"asset":"USDT","walletBalance":"10000"}],"positions":[{"symbol":"BTCUSDT","positionAmt":"0.25","entryPrice":"50000","initialMargin":"1250","isolatedWallet":"0","isolated":false}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/fapi/v1/premiumIndex":
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","markPrice":"51000","indexPrice":"50990","time":1700000000600}`))
		case r.Method == http.MethodGet && r.URL.Path == "/fapi/v1/ticker/bookTicker":
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","bidPrice":"50999","askPrice":"51001"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/fapi/v1/income":
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","incomeType":"FUNDING_FEE","income":"-2.5","asset":"USDT","time":1700000000100,"tranId":11},{"symbol":"BTCUSDT","incomeType":"INSURANCE_CLEAR","income":"-15.0","asset":"USDT","time":1700000000200,"tranId":12},{"symbol":"","incomeType":"TRANSFER","income":"1000","asset":"USDT","time":1700000000050,"tranId":10}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/fapi/v1/forceOrders":
			_, _ = w.Write([]byte(`[{"orderId":888,"symbol":"BTCUSDT","status":"FILLED","executedQty":"0.1","avgPrice":"48000","updateTime":1700000000300}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/fapi/v1/exchangeInfo":
			_, _ = w.Write([]byte(`{"symbols":[{"symbol":"BTCUSDT","status":"TRADING","quoteAsset":"USDT","marginAsset":"USDT","filters":[{"filterType":"PRICE_FILTER","tickSize":"0.1"},{"filterType":"LOT_SIZE","stepSize":"0.001"},{"filterType":"MIN_NOTIONAL","notional":"5"}]}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/fapi/v1/leverageBracket":
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","brackets":[{"initialLeverage":10,"notionalCap":"100000000","maintMarginRatio":"0.05","cum":"0"}]}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	btcPerp := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	reg := testBinanceRegistry(t, srv.URL, "ws://127.0.0.1:9/ws", "")
	cfg := Config{
		Realm: spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, MarketType: spec.MarketPerp,
		Registry: reg, RESTBaseURL: srv.URL, WSBaseURL: "ws://127.0.0.1:9/ws",
		Creds: Credentials{APIKey: "k1", APISecret: "s1"}, Universe: []spec.InstrumentID{btcPerp},
	}
	ports, err := NewVenuePorts(cfg)
	if err != nil {
		t.Fatalf("NewVenuePorts: %v", err)
	}
	if ports.ScheduleCancel == nil {
		t.Fatalf("Perp must provide ScheduleCancelPort")
	}
	if err := ports.ScheduleCancel.ScheduleCancel(context.Background(), []spec.InstrumentID{btcPerp}, 10000); err != nil {
		t.Fatalf("ScheduleCancel failed: %v", err)
	}
	if !seenCountdown.Load() {
		t.Fatalf("expected POST /fapi/v1/countdownCancelAll")
	}
	if _, err := ports.Exec.SubmitOrder(context.Background(), execution.SubmitOrderReq{
		Realm: cfg.Realm, ClientOrderID: "perp-1", InstrumentID: btcPerp,
		Side: spec.SideSell, OrderType: spec.OrderLimit, TIF: spec.TIFPostOnly, Qty: mustDec(t, "0.1"), LimitPrice: mustDec(t, "51000"), ReduceOnly: true,
	}); err != nil {
		t.Fatalf("Perp SubmitOrder failed: %v", err)
	}
	if !seenPerpReduceOnly.Load() || !seenGTX.Load() {
		t.Fatalf("expected reduceOnly=true and GTX on perp order")
	}
	bal, pos, err := ports.Exec.QueryAccountState(context.Background(), []spec.InstrumentID{btcPerp})
	if err != nil {
		t.Fatalf("QueryAccountState failed: %v", err)
	}
	if bal.Cash[spec.AssetUSDT] != mustDec(t, "10000") || len(pos) != 1 || pos[0].InitialMargin != mustDec(t, "1250") {
		t.Fatalf("unexpected perp account/pos: cash=%v pos=%+v", bal.Cash, pos)
	}
	if bal.Marks[btcPerp].Price != mustDec(t, "51000") || bal.Marks[btcPerp].IndexPrice != mustDec(t, "50990") {
		t.Fatalf("unexpected perp mark/index: %+v", bal.Marks[btcPerp])
	}
	evs, err := ports.Exec.QueryDowntimeLedgerEvents(context.Background(), 1700000000000000, 1700000001000000)
	if err != nil || len(evs) != 4 {
		t.Fatalf("QueryDowntimeLedgerEvents got %d err=%v", len(evs), err)
	}
	kinds := map[string]bool{}
	for _, ev := range evs {
		kinds[ev.EventKind] = true
	}
	for _, want := range []string{"external_cashflow", "funding", "insurance_clearance", "liquidation_or_adl"} {
		if !kinds[want] {
			t.Fatalf("missing downtime event kind %q in %+v", want, evs)
		}
	}
	meta, err := ports.Exec.FetchVenueMeta(context.Background(), []spec.InstrumentID{btcPerp})
	if err != nil {
		t.Fatalf("FetchVenueMeta failed: %v", err)
	}
	if err := execution.ReconcileLiveSpecs(meta, reg, execution.SpecReconcileOpts{IDs: []spec.InstrumentID{btcPerp}, NowUs: 1700000000000000}); err != nil {
		t.Fatalf("ReconcileLiveSpecs failed: %v", err)
	}
}

func TestSpotAccountPositionSeparationAndBackfill(t *testing.T) {
	var spotZeroBase atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/account":
			if spotZeroBase.Load() {
				_, _ = w.Write([]byte(`{"balances":[{"asset":"USDT","free":"5000","locked":"0"},{"asset":"BTC","free":"0","locked":"0"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"balances":[{"asset":"USDT","free":"4000","locked":"1000"},{"asset":"BTC","free":"0.5","locked":"0.25"},{"asset":"BNB","free":"2","locked":"0"}]}`))
		case "/api/v3/ticker/bookTicker":
			_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","bidPrice":"49999","askPrice":"50001"}`))
		case "/fapi/v1/klines":
			_, _ = w.Write([]byte(`[[1700000000000,"50000","50100","49900","50050","10",1700000059999,"0",1,"0","0","0"]]`))
		case "/fapi/v1/markPriceKlines":
			_, _ = w.Write([]byte(`[[1700000000000,"50055","50055","50055","50055","0",1700000059999,"0",0,"0","0","0"]]`))
		case "/fapi/v1/indexPriceKlines":
			_, _ = w.Write([]byte(`[[1700000000000,"50045","50045","50045","50045","0",1700000059999,"0",0,"0","0","0"]]`))
		case "/fapi/v1/fundingRate":
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","fundingTime":1700000000000,"fundingRate":"0.0001"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	btcSpot := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}
	btcPerp := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	reg := testBinanceRegistry(t, srv.URL, "ws://127.0.0.1:9/ws", "ws://127.0.0.1:9/ws-api/v3")

	spotClient, err := NewClient(Config{
		Realm: spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, MarketType: spec.MarketSpot,
		Registry: reg, RESTBaseURL: srv.URL, WSBaseURL: "ws://127.0.0.1:9/ws", WSAPIBaseURL: "ws://127.0.0.1:9/ws-api/v3",
		Creds: Credentials{APIKey: "k1", APISecret: "s1"}, Universe: []spec.InstrumentID{btcSpot},
	})
	if err != nil {
		t.Fatal(err)
	}
	bal, pos, err := spotClient.QueryAccountState(context.Background(), []spec.InstrumentID{btcSpot})
	if err != nil {
		t.Fatal(err)
	}
	if _, hasBTC := bal.Cash["BTC"]; hasBTC {
		t.Fatalf("spot base asset BTC must be reported as position, not Cash")
	}
	if bal.Cash[spec.AssetUSDT] != mustDec(t, "5000") || bal.Cash[spec.AssetBNB] != mustDec(t, "2") {
		t.Fatalf("unexpected spot cash: %+v", bal.Cash)
	}
	if len(pos) != 1 || pos[0].SignedQty != mustDec(t, "0.75") {
		t.Fatalf("unexpected spot pos: %+v", pos)
	}
	spotZeroBase.Store(true)
	balZero, posZero, err := spotClient.QueryAccountState(context.Background(), []spec.InstrumentID{btcSpot})
	if err != nil {
		t.Fatal(err)
	}
	if len(posZero) != 0 {
		t.Fatalf("zero spot base balance must omit 0-qty VenuePositionReport, got %+v", posZero)
	}
	if balZero.Cash[spec.AssetUSDT] != mustDec(t, "5000") {
		t.Fatalf("unexpected zero-base spot cash: %+v", balZero.Cash)
	}
	if evs, err := spotClient.QueryDowntimeLedgerEvents(context.Background(), 0, 100); err != nil || len(evs) != 0 {
		t.Fatalf("spot downtime ledger must be empty: %+v err=%v", evs, err)
	}

	perpClient, err := NewClient(Config{
		Realm: spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "default"}, MarketType: spec.MarketPerp,
		Registry: reg, RESTBaseURL: srv.URL, WSBaseURL: "ws://127.0.0.1:9/ws",
		Creds: Credentials{APIKey: "k1", APISecret: "s1"}, Universe: []spec.InstrumentID{btcPerp}, BarInterval: "1m",
	})
	if err != nil {
		t.Fatal(err)
	}
	feed := NewWSFeed(perpClient, WSConfigFromConfig(perpClient.cfg))
	evs, err := feed.BackfillRange(context.Background(), map[spec.InstrumentID]map[timeline.FactKind]int64{
		btcPerp: {
			timeline.FactBar:         1700000000000000,
			timeline.FactMarkIndex:   1700000000000000,
			timeline.FactFundingRate: 1700000000000000,
		},
	}, 1700000060000000)
	if err != nil || len(evs) != 3 {
		t.Fatalf("BackfillRange expected 3 facts, got %d err=%v", len(evs), err)
	}
	var foundMark bool
	for _, ev := range evs {
		if mi, ok := ev.Fact.MarkIndex(); ok {
			foundMark = true
			if mi.Mark != mustDec(t, "50055") || mi.Index != mustDec(t, "50045") {
				t.Fatalf("unexpected MarkIndex backfill: %+v", mi)
			}
		}
	}
	if !foundMark {
		t.Fatalf("missing MarkIndex fact in BackfillRange: %+v", evs)
	}
	_ = strconv.Itoa(0)
	_ = time.Millisecond
}

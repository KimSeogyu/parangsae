package broker_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/broker"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestModeSimRefusedOnTradingClients(t *testing.T) {
	if _, err := broker.NewAlpacaClient(broker.AlpacaConfig{
		Mode:      broker.ModeSim,
		APIKey:    "k",
		APISecret: "s",
	}); err == nil {
		t.Fatal("NewAlpacaClient must reject ModeSim")
	}
	if _, err := broker.NewIBKRClient(broker.IBKRConfig{
		Mode:      broker.ModeSim,
		AccountID: "U1",
		Token:     "tok",
	}); err == nil {
		t.Fatal("NewIBKRClient must reject ModeSim")
	}
	if _, err := broker.NewKISClient(broker.KISConfig{
		Mode:      broker.ModeSim,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	}); err == nil {
		t.Fatal("NewKISClient must reject ModeSim")
	}
}

func TestBrokerFacadeAlpacaAndIBKREndToEnd(t *testing.T) {
	alpSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v2/account":
			_, _ = w.Write([]byte(`{"currency":"USD","cash":"10000"}`))
		case r.URL.Path == "/v2/positions":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/v2/orders" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/v2/orders" && r.Method == http.MethodPost:
			_, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{"id":"alp-1","client_order_id":"cid-1","symbol":"AAPL","side":"buy","type":"limit","time_in_force":"day","status":"new","qty":"0.5","filled_qty":"0"}`))
		case r.URL.Path == "/v2/stocks/AAPL/quotes/latest":
			_, _ = w.Write([]byte(`{"quote":{"bp":190.10,"bs":10,"ap":190.20,"as":20,"t":"2026-12-23T14:30:00Z"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(alpSrv.Close)

	pool := x509.NewCertPool()
	pool.AddCert(alpSrv.Certificate())

	alpStore := broker.LoadSecretsFrom(nil, func(k string) string {
		switch k {
		case "ALPACA_API_KEY":
			return "pub-alp-key"
		case "ALPACA_API_SECRET":
			return "pub-alp-secret"
		case "ALPACA_BASE_URL":
			return alpSrv.URL
		case "ALPACA_DATA_URL":
			return alpSrv.URL
		default:
			return ""
		}
	})

	alpCfg, err := broker.LoadAlpacaConfigFromStore(alpStore, broker.ModePaper)
	if err != nil {
		t.Fatal(err)
	}
	alpCfg.RootCAs = pool
	alpClient, err := broker.NewAlpacaClient(alpCfg)
	if err != nil {
		t.Fatal(err)
	}

	wal, err := broker.OpenVenueWAL(filepath.Join(t.TempDir(), "facade.wal.jsonl"), "alpaca")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wal.Close() })

	guard, err := broker.NewGuardedExecutor(alpClient, broker.LiveSafetyFlags{Mode: broker.ModePaper}, wal)
	if err != nil {
		t.Fatal(err)
	}

	cash, _ := fixed.CashFromInt(10_000)
	local, err := ledger.NewWithCurrency(cash, ledger.CurrencyUSD, ledger.AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}

	qHalf, _ := fixed.NewQty(fixed.Scale / 2)
	px190, _ := fixed.PriceFromInt(190)
	rep, err := guard.Dispatch(context.Background(), local, broker.OrderRequest{
		ClientOrderID: "cid-1",
		ApprovalEpoch: guard.CurrentHaltEpoch(),
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          broker.OrderLimit,
		TIF:           broker.TIFDay,
		Qty:           qHalf,
		LimitPrice:    px190,
	})
	if err != nil || rep.State != broker.StateAcked {
		t.Fatalf("Dispatch failed: rep=%+v err=%v", rep, err)
	}

	alpQCfg, err := broker.LoadAlpacaQuoteConfigFromStore(alpStore)
	if err != nil {
		t.Fatal(err)
	}
	alpQCfg.RootCAs = pool
	alpQC, err := broker.NewAlpacaQuoteClient(alpQCfg)
	if err != nil {
		t.Fatal(err)
	}
	q, err := alpQC.FetchLatestQuote(context.Background(), "AAPL")
	if err != nil || q.BidPrice.Ticks() == 0 {
		t.Fatalf("FetchLatestQuote failed: q=%+v err=%v", q, err)
	}

	ibkrSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/api/trsrv/stocks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"AAPL": []map[string]any{{"contracts": []map[string]any{{"conid": 265598}}}},
			})
		case "/v1/api/iserver/marketdata/snapshot":
			_, _ = w.Write([]byte(`[{"conid":265598,"31":"191.00","84":"190.90","86":"191.10"}]`))
		case "/v1/api/portfolio/U999/summary":
			_, _ = w.Write([]byte(`{"totalcashvalue":{"currency":"USD","amount":20000}}`))
		case "/v1/api/portfolio/U999/positions/0":
			_, _ = w.Write([]byte(`[]`))
		case "/v1/api/iserver/account/orders":
			_, _ = w.Write([]byte(`{"orders":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ibkrSrv.Close)

	ibkrStore := broker.LoadSecretsFrom(nil, func(k string) string {
		switch k {
		case "IBKR_BASE_URL":
			return ibkrSrv.URL
		case "IBKR_ACCOUNT_ID":
			return "U999"
		case "IBKR_TOKEN":
			return "ibkr-tok"
		default:
			return ""
		}
	})
	ibkrCfg, err := broker.LoadIBKRConfigFromStore(ibkrStore, broker.ModePaper)
	if err != nil {
		t.Fatal(err)
	}
	ibkrCfg.InsecureSkipVerify = true
	ibkrClient, err := broker.NewIBKRClient(ibkrCfg)
	if err != nil {
		t.Fatal(err)
	}
	acct, err := ibkrClient.FetchAccountState(context.Background())
	if err != nil || acct.CurrencyCash[ledger.CurrencyUSD].Ticks() != 20_000*fixed.Scale {
		t.Fatalf("IBKR FetchAccountState failed: acct=%+v err=%v", acct, err)
	}

	ibkrQCfg, err := broker.LoadIBKRQuoteConfigFromStore(ibkrStore)
	if err != nil {
		t.Fatal(err)
	}
	ibkrQCfg.InsecureSkipVerify = true
	ibkrQC, err := broker.NewIBKRQuoteClient(ibkrQCfg)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := ibkrQC.FetchMarketDataSnapshot(context.Background(), 265598)
	if err != nil || snap.LastPrice.Ticks() != 191*fixed.Scale {
		t.Fatalf("IBKR snapshot failed: snap=%+v err=%v", snap, err)
	}
}

func TestBrokerFacadeHelpersWALSecretsKISAndSim(t *testing.T) {
	if store := broker.LoadSecrets(); store == nil {
		t.Fatal("LoadSecrets returned nil")
	}

	wal, err := broker.OpenWAL(filepath.Join(t.TempDir(), "plain.wal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}

	kisStore := broker.LoadSecretsFrom(nil, func(k string) string {
		switch k {
		case "KIS_PAPER_APP_KEY":
			return "kis-key"
		case "KIS_PAPER_APP_SECRET":
			return "kis-secret"
		case "KIS_PAPER_ACCOUNT_NO":
			return "12345678-01"
		default:
			return ""
		}
	})
	kisCfg, err := broker.LoadKISConfigFromStore(kisStore, broker.ModePaper)
	if err != nil || kisCfg.AccountNo != "12345678" {
		t.Fatalf("LoadKISConfigFromStore failed: cfg=%+v err=%v", kisCfg, err)
	}
	kisQC, err := broker.NewKISQuoteClient(broker.KISQuoteConfig{
		AppKey:    "kis-key",
		AppSecret: "kis-secret",
	})
	if err != nil || kisQC == nil {
		t.Fatalf("NewKISQuoteClient failed: err=%v", err)
	}

	simPath := filepath.Join(t.TempDir(), "sim_acct.json")
	simCfg := broker.SimConfig{Path: simPath, Now: time.Now}
	initCash, _ := fixed.CashFromInt(1_000_000)
	sb, err := broker.NewSimBroker(simCfg, initCash)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Close(); err != nil {
		t.Fatal(err)
	}
	sb2, err := broker.OpenSimBroker(simCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb2.Close(); err != nil {
		t.Fatal(err)
	}
}

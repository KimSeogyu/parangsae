package kis

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
)

func TestKISDualRawAdjOHLCVAndGuardedLiveDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"tok-1","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			if r.URL.Query().Get("FID_ORG_ADJ_PRC") == "1" {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"30000","stck_hgpr":"30500","stck_lwpr":"29900","stck_clpr":"30200","acml_vol":"120000"}]}`))
			} else {
				_, _ = w.Write([]byte(`{"rt_cd":"0","output2":[{"stck_bsop_date":"20240710","stck_oprc":"28000","stck_hgpr":"28500","stck_lwpr":"27900","stck_clpr":"28200","acml_vol":"120000"}]}`))
			}
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[],"output2":[{"dnca_tot_amt":"10000000"}]}`))
		case "/uapi/domestic-stock/v1/trading/order-cash":
			if r.Header.Get("tr_id") != "TTTC0802U" {
				t.Errorf("expected live buy tr_id TTTC0802U, got %s", r.Header.Get("tr_id"))
			}
			_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"ODNO":"00012345"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewClient(Config{
		Mode:      execution.ModeLive,
		BaseURL:   srv.URL,
		AppKey:    "k",
		AppSecret: "s",
		AccountNo: "12345678",
	})
	if err != nil {
		t.Fatal(err)
	}
	bars, err := client.FetchDailyDualOHLCV(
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

	initCash, _ := fixed.CashFromInt(10_000_000)
	local := ledger.New(initCash, ledger.AccountingFIFO)
	maxOrd, _ := fixed.NotionalFromInt(5_000_000)
	maxLoss, _ := fixed.NotionalFromInt(500_000)
	wal, _ := execution.OpenWAL(filepath.Join(t.TempDir(), "kis.wal.jsonl"))
	guard, err := execution.NewGuardedExecutor(client, execution.LiveSafetyFlags{
		Mode:                execution.ModeLive,
		ConfirmLive:         true,
		MaxOrderKRW:         maxOrd,
		MaxDailyLossKRW:     maxLoss,
		ProvenReceiptSHA256: "verified-receipt",
	}, wal)
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Reconcile(local, 0); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	p, _ := fixed.PriceFromInt(30_200)
	q, _ := fixed.QtyFromInt(10)
	rep, err := guard.Dispatch(execution.OrderRequest{
		ClientOrderID: "kis-live-1",
		Symbol:        "000880",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		TIF:           execution.TIFDay,
		Qty:           q,
		ExpectedPrice: p,
	})
	if err != nil || rep.BrokerOrderID != "00012345" {
		t.Fatalf("live dispatch failed: %+v err=%v", rep, err)
	}
}

package kis

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestLimitBuyIsSentAtItsLimitAndItsFillsAreRead(t *testing.T) {
	day := timeline.MakeDate(2026, 12, 23)
	for _, tc := range []struct {
		mode execution.Mode
		trID string
	}{{execution.ModePaper, "VTTC0802U"}, {execution.ModeLive, "TTTC0802U"}} {
		var trID, row string
		body := map[string]string{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/oauth2/tokenP":
				_, _ = w.Write([]byte(`{"access_token":"limit-token","expires_in":3600}`))
			case "/uapi/domestic-stock/v1/trading/order-cash":
				trID = r.Header.Get("tr_id")
				_ = json.NewDecoder(r.Body).Decode(&body)
				_, _ = w.Write([]byte(`{"rt_cd":"0","output":{"KRX_FWDG_ORD_ORGNO":"91252","ODNO":"0000777"}}`))
			case "/uapi/domestic-stock/v1/trading/inquire-daily-ccld":
				_, _ = w.Write([]byte(`{"rt_cd":"0","output1":[{"ord_gno_brno":"91252","odno":"0000777","pdno":"069500","sll_buy_dvsn_cd":"02","ord_dvsn_cd":"00","ord_unpr":"20285","ord_qty":"50",` + row + `}]}`))
			case "/uapi/domestic-stock/v1/quotations/inquire-price":
				_, _ = w.Write([]byte(quoteVenuePrice))
			default:
				w.WriteHeader(http.StatusTeapot)
			}
		}))
		c, err := NewClient(Config{Mode: tc.mode, BaseURL: srv.URL, AppKey: "k", AppSecret: "s", AccountNo: "87654321", ProdCode: "01"})
		if err != nil {
			t.Fatal(err)
		}
		limit, _ := fixed.PriceFromInt(20_285)
		qty, _ := fixed.QtyFromInt(50)
		rep, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
			ClientOrderID: "limit-buy", Symbol: "069500", Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFDay,
			Qty: qty, LimitPrice: limit, Date: day,
		})
		if err != nil || rep.State != execution.StateAcked || rep.BrokerOrderID != "0000777" {
			t.Fatalf("limit buy: %+v, %v", rep, err)
		}
		if trID != tc.trID || body["ORD_DVSN"] != "00" || body["ORD_UNPR"] != "20285" || body["ORD_QTY"] != "50" || body["PDNO"] != "069500" {
			t.Fatalf("wire request: tr_id=%s body=%v", trID, body)
		}
		for name, want := range map[string]struct {
			row      string
			state    execution.OrderState
			filled   int64
			avgPrice int64
		}{
			"working":                     {`"tot_ccld_qty":"0","rmn_qty":"50","cncl_yn":"N","avg_prvs":"0"`, execution.StateAcked, 0, 0},
			"partly filled":               {`"tot_ccld_qty":"20","tot_ccld_amt":"401400","rmn_qty":"30","cncl_yn":"N","avg_prvs":"20070"`, execution.StatePartiallyFilled, 20, 20_070},
			"filled below the limit":      {`"tot_ccld_qty":"50","tot_ccld_amt":"1003500","rmn_qty":"0","cncl_yn":"N","avg_prvs":"20070"`, execution.StateFilled, 50, 20_070},
			"ended without a fill":        {`"tot_ccld_qty":"0","rmn_qty":"0","cncl_yn":"Y","avg_prvs":"0"`, execution.StateCanceled, 0, 0},
			"ended after a partial fill ": {`"tot_ccld_qty":"20","tot_ccld_amt":"401400","rmn_qty":"0","cncl_yn":"Y","avg_prvs":"20070"`, execution.StateCanceled, 20, 20_070},
		} {
			row = want.row
			got, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "limit-buy", BrokerOrgNo: "91252", BrokerOrderID: "0000777", Date: day})
			if err != nil || got.State != want.state || got.FilledQty.WholeInt() != want.filled || got.AvgFillPrice.Ticks() != want.avgPrice*fixed.Scale || got.CumFillNotional.Ticks() != want.filled*want.avgPrice*fixed.Scale {
				t.Fatalf("%s: %+v, %v", name, got, err)
			}
		}
		quote, err := c.FetchSessionQuote(context.Background(), "069500")
		if err != nil || quote.Price.Ticks() != 30_200*fixed.Scale || quote.UpperLimit.Ticks() != 39_000*fixed.Scale {
			t.Fatalf("the order client must read the price limits too: %+v, %v", quote, err)
		}
		srv.Close()
	}
}

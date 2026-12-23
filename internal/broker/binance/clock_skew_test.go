package binance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestOrderAfterClockSkewRejectIsSentWithCorrectedTime(t *testing.T) {
	const localMs, serverMs = 1_700_000_000_000, 1_700_000_060_000
	var posts atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fapi/v1/time" {
			_, _ = fmt.Fprintf(w, `{"serverTime":%d}`, int64(serverMs))
			return
		}
		posts.Add(1)
		if r.URL.Query().Get("timestamp") != strconv.Itoa(serverMs) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"symbol":"BTCUSDT","orderId":7,"clientOrderId":%q,"status":"NEW","executedQty":"0"}`, r.URL.Query().Get("newClientOrderId"))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, VenuePerp, execution.ModePaper)
	c.SetNowFn(func() time.Time { return time.UnixMilli(localMs) })
	g, _ := newTestGuard(t, c, nil, execution.ModePaper)

	qty, _ := fixed.QtyFromInt(1)
	px, _ := fixed.PriceFromInt(50_000)
	order := execution.OrderRequest{
		ClientOrderID: "skewed-1", Symbol: "BTCUSDT", Market: instrument.MarketCryptoPerp, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty, ExpectedPrice: px,
	}
	rep, err := g.Dispatch(context.Background(), nil, order)
	if !errors.Is(err, execution.ErrOrderRejected) || rep.State != execution.StateRejected || posts.Load() != 1 {
		t.Fatalf("a skewed order must be rejected and not resent: state=%s posts=%d err=%v", rep.State, posts.Load(), err)
	}
	order.ClientOrderID = "corrected-2"
	rep, err = g.Dispatch(context.Background(), nil, order)
	if err != nil || rep.State != execution.StateAcked || posts.Load() != 2 {
		t.Fatalf("the next order must use the server's time: state=%s posts=%d err=%v", rep.State, posts.Load(), err)
	}
}

func TestSignedReadRetriesOnceWhenClockSkewPersists(t *testing.T) {
	var reads, syncs atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fapi/v1/time" {
			syncs.Add(1)
			_, _ = w.Write([]byte(`{"serverTime":1700000060000}`))
			return
		}
		if reads.Add(1) > 5 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv, VenuePerp, execution.ModePaper)
	_, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "skewed-1", BrokerOrgNo: "BTCUSDT"})
	if err == nil || reads.Load() != 2 || syncs.Load() != 1 {
		t.Fatalf("want one resync and one retry: reads=%d syncs=%d err=%v", reads.Load(), syncs.Load(), err)
	}
}

package ibkr

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestLongAveragePriceIsRoundedAndTheFillBooked(t *testing.T) {
	for _, tc := range []struct {
		name  string
		price string
		want  int64
	}{
		{"rounded down", `"192.26333333333332"`, 19_226_333_333},
		{"rounded up", `"192.266666666667"`, 19_226_666_667},
		{"half rounded up", `192.000000005`, 19_200_000_001},
		{"carried into the whole part", `"192.999999999"`, 19_300_000_000},
		{"eight digits kept", `"192.26333333"`, 19_226_333_333},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newScriptedClient(t, map[string]int64{"IBM": 8314}, func(r *http.Request) (int, string) {
				if r.Method == http.MethodPost {
					return http.StatusOK, submittedReply
				}
				return http.StatusOK, `{"order_id":1799796559,"cum_fill":"2.0","order_status":"Submitted","average_price":` + tc.price + `}`
			})
			g := newPaperExecutor(t, c)
			if _, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, "cid-1")); err != nil {
				t.Fatal(err)
			}
			deltas, err := g.SyncWorkingOrders(context.Background(), timeline.Date{})
			if err != nil || g.IsHalted() {
				t.Fatalf("sync failed: halted=%v err=%v", g.IsHalted(), err)
			}
			if len(deltas) != 1 || deltas[0].DeltaQty.Ticks() != 2*fixed.Scale || deltas[0].FillPrice.Ticks() != tc.want {
				t.Fatalf("expected one delta of 2 shares at %d ticks, got %+v", tc.want, deltas)
			}
		})
	}
}

func TestLongAveragePriceInLiveOrdersRowIsRounded(t *testing.T) {
	script := &liveOrdersScript{replies: []string{`{"orders":[{"orderId":99,"ticker":"IBM","side":"BUY","status":"Submitted","totalSize":5.0,"filledQuantity":3.0,"avgPrice":"192.26333333333332","order_ref":"cid-1"}],"snapshot":true}`}}
	c := newScriptedClient(t, nil, script.serve)
	rep, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-1"})
	if err != nil || rep.AvgFillPrice.Ticks() != 19_226_333_333 {
		t.Fatalf("expected average price 192.26333333, got rep=%+v err=%v", rep, err)
	}
}

func TestMalformedAveragePriceAndLongQuantityStayInvalid(t *testing.T) {
	for name, fields := range map[string]string{
		"letter after eight digits": `"cum_fill":"2.0","average_price":"192.26333333x"`,
		"second point in the tail":  `"cum_fill":"2.0","average_price":"192.263333333.3"`,
		"exponent in the tail":      `"cum_fill":"2.0","average_price":192.263333333e2`,
		"rounding overflow":         `"cum_fill":"2.0","average_price":"92233720368.547758079"`,
		"long negative price":       `"cum_fill":"2.0","average_price":"-192.263333333"`,
		"tiny negative price":       `"cum_fill":"2.0","average_price":"-0.000000001"`,
		"long filled quantity":      `"cum_fill":"2.000000001","average_price":"192.26"`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newScriptedClient(t, nil, func(*http.Request) (int, string) {
				return http.StatusOK, `{"order_status":"Submitted",` + fields + `}`
			})
			rep, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-1", BrokerOrderID: "1799796559"})
			if !errors.Is(err, execution.ErrPayloadInvalid) {
				t.Fatalf("expected ErrPayloadInvalid, got rep=%+v err=%v", rep, err)
			}
		})
	}
}

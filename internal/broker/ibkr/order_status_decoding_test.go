package ibkr

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestSyncBooksFillsFromDocumentedOrderStatusReply(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    string
		wantState execution.OrderState
		wantFill  int64
	}{
		{
			name:      "filled",
			status:    `{"sub_type":null,"request_id":"209","symbol":"IBM","side":"B","size":"0.0","total_size":"5.0","currency":"USD","cum_fill":"5.0","order_status":"Filled","average_price":"192.26","order_status_description":"Order Filled"}`,
			wantState: execution.StateFilled,
			wantFill:  5,
		},
		{
			name:      "filled with numeric order id",
			status:    `{"order_id":1799796559,"symbol":"IBM","side":"B","total_size":"5.0","cum_fill":"5.0","order_status":"Filled","average_price":"192.26"}`,
			wantState: execution.StateFilled,
			wantFill:  5,
		},
		{
			name:      "filled with string order id",
			status:    `{"order_id":"1799796559","symbol":"IBM","side":"B","total_size":"5.0","cum_fill":"5.0","order_status":"Filled","average_price":"192.26"}`,
			wantState: execution.StateFilled,
			wantFill:  5,
		},
		{
			name:      "partly filled and working",
			status:    `{"symbol":"IBM","side":"B","total_size":"5.0","cum_fill":"2.0","order_status":"Submitted","average_price":"192.26"}`,
			wantState: execution.StatePartiallyFilled,
			wantFill:  2,
		},
		{
			name:      "cancelled after a partial fill",
			status:    `{"symbol":"IBM","side":"B","total_size":"5.0","cum_fill":"2.0","order_status":"Cancelled","average_price":"192.26"}`,
			wantState: execution.StateCanceled,
			wantFill:  2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newScriptedClient(t, map[string]int64{"IBM": 8314}, func(r *http.Request) (int, string) {
				if r.Method == http.MethodPost {
					return http.StatusOK, submittedReply
				}
				return http.StatusOK, tc.status
			})
			g := newPaperExecutor(t, c)
			if _, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, "cid-1")); err != nil {
				t.Fatal(err)
			}
			deltas, err := g.SyncWorkingOrders(context.Background(), timeline.Date{})
			if err != nil {
				t.Fatalf("sync failed: %v", err)
			}
			if len(deltas) != 1 || deltas[0].DeltaQty.Ticks() != tc.wantFill*fixed.Scale || deltas[0].FillPrice.Ticks() != 19_226*fixed.Scale/100 {
				t.Fatalf("expected one delta of %d shares at 192.26, got %+v", tc.wantFill, deltas)
			}
			e, ok := g.Order("cid-1")
			if !ok || e.State != tc.wantState || e.FilledQty.Ticks() != tc.wantFill*fixed.Scale || g.IsHalted() {
				t.Fatalf("unexpected local order: state=%v filled=%d halted=%v", e.State, e.FilledQty.Ticks(), g.IsHalted())
			}
		})
	}
}

func TestStatusReplyForAnotherOrderIsNeverBooked(t *testing.T) {
	for name, id := range map[string]string{"number": `1799796560`, "string": `"1799796560"`} {
		t.Run(name, func(t *testing.T) {
			c := newScriptedClient(t, map[string]int64{"IBM": 8314}, func(r *http.Request) (int, string) {
				if r.Method == http.MethodPost {
					return http.StatusOK, submittedReply
				}
				return http.StatusOK, `{"order_id":` + id + `,"symbol":"MSFT","side":"S","total_size":"5.0","cum_fill":"5.0","order_status":"Filled","average_price":"192.26"}`
			})
			g := newPaperExecutor(t, c)
			if _, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, "cid-1")); err != nil {
				t.Fatal(err)
			}
			deltas, err := g.SyncWorkingOrders(context.Background(), timeline.Date{})
			if !errors.Is(err, execution.ErrPayloadInvalid) || !strings.Contains(err.Error(), "1799796560") || len(deltas) != 0 {
				t.Fatalf("expected ErrPayloadInvalid naming order 1799796560, got deltas=%+v err=%v", deltas, err)
			}
			if e, ok := g.Order("cid-1"); !ok || e.State != execution.StateUnknown || !e.FilledQty.IsZero() || !g.IsHalted() {
				t.Fatalf("expected an unfilled Unknown order and a halt, got state=%v filled=%d halted=%v", e.State, e.FilledQty.Ticks(), g.IsHalted())
			}
		})
	}
}

func TestOrderReplyWithoutFilledQuantityIsInvalid(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  execution.QueryOrderRequest
		body string
	}{
		{
			name: "status reply",
			req:  execution.QueryOrderRequest{ClientOrderID: "cid-1", BrokerOrderID: "1799796559"},
			body: `{"symbol":"IBM","side":"B","total_size":"5.0","order_status":"Cancelled"}`,
		},
		{
			name: "live orders row",
			req:  execution.QueryOrderRequest{ClientOrderID: "cid-1"},
			body: `{"orders":[{"orderId":1799796559,"order_ref":"cid-1","ticker":"IBM","side":"BUY","status":"Cancelled","totalSize":5.0}],"snapshot":true}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newScriptedClient(t, nil, func(*http.Request) (int, string) { return http.StatusOK, tc.body })
			rep, err := c.QueryOrder(context.Background(), tc.req)
			if !errors.Is(err, execution.ErrPayloadInvalid) {
				t.Fatalf("a reply without a filled quantity must be ErrPayloadInvalid, got rep=%+v err=%v", rep, err)
			}
		})
	}
}

func TestQueryOrderReadsDocumentedLiveOrdersReply(t *testing.T) {
	for _, tc := range []struct {
		name string
		id   string
	}{
		{"orderId number", `"orderId":1370093238`},
		{"order_id number", `"order_id":1370093238`},
		{"order_id string", `"order_id":"1370093238"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"orders":[{"acct":"U1234567","conid":8314,` + tc.id + `,"ticker":"IBM","side":"BUY","status":"Filled","totalSize":5.0,"filledQuantity":5.0,"remainingQuantity":0.0,"avgPrice":"192.26","lastExecutionTime":"231211180049","lastExecutionTime_r":1702317649000,"order_ref":"cid-1"}],"snapshot":true}`
			c := newScriptedClient(t, nil, func(*http.Request) (int, string) { return http.StatusOK, body })
			rep, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "cid-1"})
			if err != nil || rep.State != execution.StateFilled || rep.BrokerOrderID != "1370093238" || rep.FilledQty.Ticks() != 5*fixed.Scale {
				t.Fatalf("unexpected report: rep=%+v err=%v", rep, err)
			}
		})
	}
}

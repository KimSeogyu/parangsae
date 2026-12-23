package ibkr

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestAcceptedCancelStaysPendingUntilTheOrderIsSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		statusCode, status := http.StatusNotFound, `{"error":"order not found"}`
		c := newScriptedClient(t, map[string]int64{"IBM": 8314}, func(r *http.Request) (int, string) {
			switch {
			case r.Method == http.MethodPost:
				return http.StatusOK, submittedReply
			case r.Method == http.MethodDelete:
				return http.StatusOK, `{"msg":"Request was submitted","order_id":1799796559}`
			case strings.HasPrefix(r.URL.Path, orderStatusPrefix):
				return statusCode, status
			default:
				return http.StatusOK, `{"orders":[],"snapshot":true}`
			}
		})
		g := newPaperExecutor(t, c)
		if _, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, "cid-1")); err != nil {
			t.Fatal(err)
		}
		rep, err := g.CancelOrder(context.Background(), "cid-1")
		if err != nil || rep.State != execution.StatePendingCancel || g.IsHalted() {
			t.Fatalf("an unconfirmed cancel must stay PendingCancel, got rep=%+v halted=%v err=%v", rep, g.IsHalted(), err)
		}

		statusCode, status = http.StatusOK, `{"order_id":1799796559,"symbol":"IBM","side":"B","total_size":"5.0","cum_fill":"2.0","order_status":"Cancelled","average_price":"192.26"}`
		deltas, err := g.SyncWorkingOrders(context.Background(), timeline.Date{})
		if err != nil || len(deltas) != 1 || deltas[0].DeltaQty.Ticks() != 2*fixed.Scale || deltas[0].State != execution.StateCanceled {
			t.Fatalf("expected the sync to book 2 shares and confirm the cancel, got deltas=%+v err=%v", deltas, err)
		}
	})
}

package ibkr

import (
	"context"
	"net/http"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestOrderFilledInSubmitReplyIsAckedThenBookedBySync(t *testing.T) {
	for _, replyStatus := range []string{"Filled", "PartiallyFilled"} {
		t.Run(replyStatus, func(t *testing.T) {
			c := newScriptedClient(t, map[string]int64{"IBM": 8314}, func(r *http.Request) (int, string) {
				if r.Method == http.MethodPost {
					return http.StatusOK, `[{"order_id":"1799796559","order_status":"` + replyStatus + `"}]`
				}
				return http.StatusOK, `{"order_id":1799796559,"symbol":"IBM","side":"B","total_size":"5.0","cum_fill":"5.0","order_status":"Filled","average_price":"192.26"}`
			})
			g := newPaperExecutor(t, c)
			rep, err := g.Dispatch(context.Background(), nil, buyFiveIBM(t, "cid-1"))
			if err != nil || rep.State != execution.StateAcked || rep.BrokerOrderID != "1799796559" || g.IsHalted() {
				t.Fatalf("expected Acked with the broker id and no halt, got rep=%+v halted=%v err=%v", rep, g.IsHalted(), err)
			}
			deltas, err := g.SyncWorkingOrders(context.Background(), timeline.Date{})
			if err != nil || len(deltas) != 1 || deltas[0].DeltaQty.Ticks() != 5*fixed.Scale || deltas[0].State != execution.StateFilled || g.IsHalted() {
				t.Fatalf("expected the sync to book the full fill, got deltas=%+v halted=%v err=%v", deltas, g.IsHalted(), err)
			}
		})
	}
}

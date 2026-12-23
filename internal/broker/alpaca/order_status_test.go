package alpaca

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestOrderPausedAtVenueStaysWorkingAndBlocksResend(t *testing.T) {
	for _, status := range []string{"done_for_day", "stopped", "suspended"} {
		for _, tc := range []struct {
			filled string
			avg    any
			want   execution.OrderState
		}{
			{"0", nil, execution.StateAcked},
			{"4", "200", execution.StatePartiallyFilled},
		} {
			t.Run(status+"/filled="+tc.filled, func(t *testing.T) {
				srv := newMockAlpacaServer(t, true)
				g, local := newUSDExecutor(t, srv, execution.ModePaper)
				if _, err := g.Dispatch(context.Background(), local, limitBuy(t, "first", "intent-1")); err != nil {
					t.Fatal(err)
				}
				srv.mu.Lock()
				srv.ordersByCID["first"]["status"] = status
				srv.ordersByCID["first"]["filled_qty"] = tc.filled
				srv.ordersByCID["first"]["filled_avg_price"] = tc.avg
				srv.mu.Unlock()
				if _, err := g.SyncWorkingOrders(context.Background(), timeline.Date{}); err != nil {
					t.Fatal(err)
				}
				if entry, ok := g.Order("first"); !ok || entry.State != tc.want {
					t.Fatalf("state = %s, want %s", entry.State, tc.want)
				}
				if _, err := g.Dispatch(context.Background(), local, limitBuy(t, "second", "intent-1")); !errors.Is(err, execution.ErrIntentConflict) {
					t.Fatalf("second order for a live intent must be refused, got %v", err)
				}
				srv.mu.Lock()
				defer srv.mu.Unlock()
				if len(srv.submittedReqs) != 1 {
					t.Fatalf("venue received %d orders, want 1", len(srv.submittedReqs))
				}
			})
		}
	}
}

func TestSubmitReplyStatusReflectsWhetherOrderIsAlive(t *testing.T) {
	for _, tc := range []struct {
		status string
		filled int64
		want   execution.OrderState
	}{
		{"done_for_day", 0, execution.StateAcked},
		{"stopped", 0, execution.StateAcked},
		{"stopped", 4, execution.StatePartiallyFilled},
		{"suspended", 0, execution.StateAcked},
		{"calculated", 0, execution.StateAcked},
		{"calculated", 4, execution.StatePartiallyFilled},
		{"calculated", 10, execution.StateFilled},
	} {
		t.Run(fmt.Sprintf("%s/filled=%d", tc.status, tc.filled), func(t *testing.T) {
			srv := newStubAlpacaServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"id":"b1","client_order_id":"c1","status":%q,"qty":"10","filled_qty":"%d","filled_avg_price":"200"}`, tc.status, tc.filled)
			})
			g, local := newUSDExecutor(t, srv, execution.ModePaper)
			rep, err := g.Dispatch(context.Background(), local, limitBuy(t, "c1", "intent-1"))
			if err != nil || rep.State != tc.want || rep.FilledQty.Ticks() != tc.filled*fixed.Scale || g.IsHalted() {
				t.Fatalf("got rep=%+v err=%v halted=%v, want state %s", rep, err, g.IsHalted(), tc.want)
			}
		})
	}
}

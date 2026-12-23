package alpaca

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestLostSubmitNeverBooksADifferentOrderUnderTheSameClientID(t *testing.T) {
	for _, tc := range []struct {
		name, symbol, side, status, qty, filled string
	}{
		{"another symbol", "MSFT", "buy", "filled", "10", "10"},
		{"another side", "AAPL", "sell", "filled", "10", "10"},
		{"another quantity", "AAPL", "buy", "canceled", "20", "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newStubAlpacaServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					dropConnection(t, w)
					return
				}
				_, _ = fmt.Fprintf(w, `{"id":"older-1","client_order_id":"same","symbol":%q,"side":%q,"status":%q,"qty":%q,"filled_qty":%q,"filled_avg_price":"199"}`,
					tc.symbol, tc.side, tc.status, tc.qty, tc.filled)
			})
			g, local := newUSDExecutor(t, srv, execution.ModePaper)
			if rep, err := g.Dispatch(context.Background(), local, limitBuy(t, "same", "intent-1")); err == nil || rep.State != execution.StateUnknown {
				t.Fatalf("lost submit must be Unknown, got rep=%+v err=%v", rep, err)
			}

			rep, err := g.ResolveUnknown(context.Background(), "same", timeline.Date{}, true)
			if !errors.Is(err, execution.ErrDuplicateOrder) || errors.Is(err, execution.ErrOrderNotFound) {
				t.Errorf("resolve must report the reused id, got rep=%+v err=%v", rep, err)
			}
			entry, ok := g.Order("same")
			if !ok || entry.State != execution.StateUnknown || !entry.FilledQty.IsZero() || entry.BrokerOrderID != "" || !g.IsHalted() {
				t.Fatalf("a different order was booked: entry=%+v halted=%v", entry, g.IsHalted())
			}
		})
	}
}

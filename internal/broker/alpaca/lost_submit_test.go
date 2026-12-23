package alpaca

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func newStubAlpacaServer(t *testing.T, handler http.HandlerFunc) *mockAlpacaServer {
	t.Helper()
	s := &mockAlpacaServer{srv: httptest.NewTLSServer(handler)}
	t.Cleanup(s.srv.Close)
	return s
}

func limitBuy(t *testing.T, cid, intent string) execution.OrderRequest {
	t.Helper()
	qty, err := fixed.QtyFromInt(10)
	if err != nil {
		t.Fatal(err)
	}
	px, err := fixed.PriceFromInt(200)
	if err != nil {
		t.Fatal(err)
	}
	return execution.OrderRequest{
		ClientOrderID: cid,
		IntentID:      intent,
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          execution.OrderLimit,
		TIF:           execution.TIFGTC,
		Qty:           qty,
		LimitPrice:    px,
	}
}

func dropConnection(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		t.Errorf("hijack: %v", err)
		return
	}
	_ = conn.Close()
}

func TestLostSubmitNeverAdoptsAnotherClientsOrder(t *testing.T) {
	srv := newStubAlpacaServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			dropConnection(t, w)
		case strings.HasSuffix(r.URL.Path, ":by_client_order_id"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":40410000,"message":"order not found"}`))
		default:
			_, _ = w.Write([]byte(`[{"id":"foreign-1","client_order_id":"OTHER-BOT-77","symbol":"AAPL","side":"buy","status":"filled","qty":"10","filled_qty":"10","filled_avg_price":"199","submitted_at":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"}]`))
		}
	})
	g, local := newUSDExecutor(t, srv, execution.ModePaper)
	if rep, err := g.Dispatch(context.Background(), local, limitBuy(t, "mine", "intent-mine")); err == nil || rep.State != execution.StateUnknown {
		t.Fatalf("lost submit must be Unknown, got rep=%+v err=%v", rep, err)
	}

	rep, err := g.ResolveUnknown(context.Background(), "mine", timeline.Date{}, false)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := g.Order("mine")
	if !ok || rep.State != execution.StateUnknown || entry.State != execution.StateUnknown || !entry.FilledQty.IsZero() || entry.BrokerOrderID != "" {
		t.Fatalf("another client's order was adopted: rep=%+v entry=%+v", rep, entry)
	}
}

func TestResendOfAcceptedOrderResolvesToItsRealFill(t *testing.T) {
	srv := newMockAlpacaServer(t, true)
	first, firstLedger := newUSDExecutor(t, srv, execution.ModePaper)
	if _, err := first.Dispatch(context.Background(), firstLedger, limitBuy(t, "same-id", "intent-1")); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	srv.ordersByCID["same-id"]["status"] = "filled"
	srv.ordersByCID["same-id"]["filled_qty"] = "10"
	srv.ordersByCID["same-id"]["filled_avg_price"] = "200"
	srv.mu.Unlock()

	fresh, freshLedger := newUSDExecutor(t, srv, execution.ModePaper)
	rep, err := fresh.Dispatch(context.Background(), freshLedger, limitBuy(t, "same-id", "intent-1"))
	if !errors.Is(err, execution.ErrDuplicateOrder) || errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("duplicate id must be reported as a duplicate and not as a reject, got %v", err)
	}
	if rep.State != execution.StateUnknown || !fresh.IsHalted() {
		t.Fatalf("duplicate id must leave the order Unknown and halt, got rep=%+v halted=%v", rep, fresh.IsHalted())
	}
	resolved, err := fresh.ResolveUnknown(context.Background(), "same-id", timeline.Date{}, true)
	if err != nil || resolved.State != execution.StateFilled || resolved.FilledQty.WholeInt() != 10 {
		t.Fatalf("resolve must return the original fill, got rep=%+v err=%v", resolved, err)
	}
}

func TestConflictReplyToSubmitLeavesOrderUnknownAndHalts(t *testing.T) {
	srv := newStubAlpacaServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":40910000,"message":"conflict"}`))
	})
	g, local := newUSDExecutor(t, srv, execution.ModePaper)
	rep, err := g.Dispatch(context.Background(), local, limitBuy(t, "c1", "intent-1"))
	if !errors.Is(err, execution.ErrDuplicateOrder) || errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("a 409 must be reported as a duplicate and not as a reject, got %v", err)
	}
	if rep.State != execution.StateUnknown || !g.IsHalted() {
		t.Fatalf("a 409 must leave the order Unknown and halt, got rep=%+v halted=%v", rep, g.IsHalted())
	}
}

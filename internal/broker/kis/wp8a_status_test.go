package kis

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8aTransientStatusQueryFailureKeepsAckedOrderWithoutHalt(t *testing.T) {
	b := newWP8aBroker(t)
	g, wal, _ := wp8aGuard(t, b)
	defer func() { _ = wal.Close() }()
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aOrder(g, "wp8a-ack-1", instrument.MarketKRXKOSPI, "005930", execution.TIFDay))
	if err != nil || rep.State != execution.StateAcked {
		t.Fatalf("dispatch failed: %+v err=%v", rep, err)
	}
	before := len(wal.Records())
	b.mu.Lock()
	b.ccldStatus = http.StatusInternalServerError
	b.mu.Unlock()
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	if _, err := g.SyncWorkingOrders(context.Background(), today); err == nil {
		t.Fatalf("expected sync error on HTTP 500")
	}
	e, _ := g.Order("wp8a-ack-1")
	if g.IsHalted() || e.State != execution.StateAcked || len(wal.Records()) != before {
		t.Fatalf("transient status query failure must not change an Acked order or halt: state=%s halted=%v wal=%v", e.State, g.IsHalted(), wp8aKinds(wal))
	}
	b.mu.Lock()
	b.ccldStatus = http.StatusOK
	b.mu.Unlock()
	if _, err := g.SyncWorkingOrders(context.Background(), today); err != nil && !errors.Is(err, execution.ErrOrderNotFound) {
		t.Fatalf("unexpected sync error after recovery: %v", err)
	}
}

func TestWP8aQueryOrderStatusClassification(t *testing.T) {
	b := newWP8aBroker(t)
	c, err := NewClient(Config{Mode: execution.ModePaper, BaseURL: b.srv.URL, AppKey: "wp8a-app-key", AppSecret: "wp8a-app-secret", AccountNo: "12345678", ProdCode: "01", TokenCachePath: filepath.Join(t.TempDir(), "tok.json")})
	if err != nil {
		t.Fatal(err)
	}
	px, _ := fixed.PriceFromInt(60_000)
	q, _ := fixed.QtyFromInt(1)
	rep, err := c.SubmitOrder(context.Background(), execution.OrderRequest{ClientOrderID: "wp8a-query-1", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: q, ExpectedPrice: px})
	if err != nil || rep.State != execution.StateAcked {
		t.Fatalf("valid submit failed: %+v err=%v", rep, err)
	}
	b.mu.Lock()
	b.ccldStatus = http.StatusInternalServerError
	b.mu.Unlock()
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	_, err = c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "wp8a-query-1", BrokerOrgNo: rep.BrokerOrgNo, BrokerOrderID: rep.BrokerOrderID, Date: today})
	if !errors.Is(err, execution.ErrStatusUnavailable) || !errors.Is(err, ErrAPIRejected) {
		t.Fatalf("HTTP 500 status query must be ErrStatusUnavailable, got %v", err)
	}
	if !strings.Contains(err.Error(), "tr_id=VTTC8001R") {
		t.Fatalf("status query error must name tr_id: %v", err)
	}
	b.mu.Lock()
	b.ccldStatus = http.StatusOK
	b.mu.Unlock()
	if _, err := c.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "wp8a-query-1", BrokerOrgNo: rep.BrokerOrgNo, BrokerOrderID: rep.BrokerOrderID, Date: today}); !errors.Is(err, execution.ErrOrderNotFound) || errors.Is(err, execution.ErrStatusUnavailable) {
		t.Fatalf("a definitive not-found answer must stay ErrOrderNotFound only, got %v", err)
	}
}

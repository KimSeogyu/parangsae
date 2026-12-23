package kis

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestWP8aCancelledContextBeforeSubmitLeavesNoWALAndNoHalt(t *testing.T) {
	b := newWP8aBroker(t)
	g, wal, _ := wp8aGuard(t, b)
	defer func() { _ = wal.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rep, err := g.Dispatch(ctx, wp8aLedger(), wp8aOrder(g, "wp8a-ctx-1", instrument.MarketKRXKOSPI, "005930", execution.TIFDay))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	tokens, posts := b.counts()
	if g.IsHalted() || rep.State == execution.StateUnknown || len(wal.Records()) != 0 || posts != 0 || tokens != 0 {
		t.Fatalf("cancelled ctx before HTTP must not touch WAL or halt: state=%s halted=%v wal=%v posts=%d tokens=%d", rep.State, g.IsHalted(), wp8aKinds(wal), posts, tokens)
	}
	if _, ok := g.Order("wp8a-ctx-1"); ok {
		t.Fatalf("cancelled ctx before HTTP must not register an order")
	}
}

func TestWP8aKISLocalValidationRejectsBeforePreSubmit(t *testing.T) {
	b := newWP8aBroker(t)
	g, wal, _ := wp8aGuard(t, b)
	defer func() { _ = wal.Close() }()
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aOrder(g, "wp8a-moc-1", instrument.MarketKRXETF, "069500", execution.TIFMOC))
	if !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("expected ErrInvalidOrder for KIS-unsupported MOC, got %v", err)
	}
	tokens, posts := b.counts()
	if g.IsHalted() || rep.State == execution.StateUnknown || len(wal.Records()) != 0 || posts != 0 || tokens != 0 {
		t.Fatalf("local KIS validation failure must not touch WAL or halt: state=%s halted=%v wal=%v posts=%d tokens=%d", rep.State, g.IsHalted(), wp8aKinds(wal), posts, tokens)
	}
	if _, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aOrder(g, "wp8a-day-1", instrument.MarketKRXETF, "069500", execution.TIFDay)); err != nil {
		t.Fatalf("a valid order after the local rejection must dispatch: %v", err)
	}
}

func TestWP8aTokenFailureBeforeOrderPostIsNotSentAndSurvivesRestart(t *testing.T) {
	b := newWP8aBroker(t)
	b.tokenStatus = http.StatusInternalServerError
	g, wal, walPath := wp8aGuard(t, b)
	rep, err := g.Dispatch(context.Background(), wp8aLedger(), wp8aOrder(g, "wp8a-tok-1", instrument.MarketKRXKOSPI, "005930", execution.TIFDay))
	if err == nil {
		t.Fatalf("expected token failure error")
	}
	_, posts := b.counts()
	if posts != 0 {
		t.Fatalf("token failure must not post an order, got %d posts", posts)
	}
	if g.IsHalted() || rep.State != execution.StateCanceled {
		t.Fatalf("order never sent must end Canceled without halt: state=%s halted=%v err=%v wal=%v", rep.State, g.IsHalted(), err, wp8aKinds(wal))
	}
	recs := wal.Records()
	if len(recs) != 2 || recs[0].Kind != "PRE_SUBMIT" || recs[1].Kind != "CANCEL_CONFIRMED" || recs[1].Sent || recs[1].State != execution.StateCanceled {
		t.Fatalf("unexpected WAL for not-sent order: %v", wp8aKinds(wal))
	}
	if err := wal.Close(); err != nil {
		t.Fatal(err)
	}
	wal2, err := execution.OpenWAL(walPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wal2.Close() }()
	c2, err := NewClient(Config{Mode: execution.ModePaper, BaseURL: b.srv.URL, AppKey: "wp8a-app-key", AppSecret: "wp8a-app-secret", AccountNo: "12345678", ProdCode: "01", TokenCachePath: filepath.Join(t.TempDir(), "tok.json")})
	if err != nil {
		t.Fatal(err)
	}
	g2, err := execution.NewGuardedExecutor(c2, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal2)
	if err != nil {
		t.Fatalf("WAL replay of a not-sent order must be legal: %v", err)
	}
	if g2.IsHalted() {
		t.Fatalf("restart after a not-sent order must not halt")
	}
	if e, ok := g2.Order("wp8a-tok-1"); !ok || e.State != execution.StateCanceled {
		t.Fatalf("replayed not-sent order must stay Canceled, got %+v ok=%v", e, ok)
	}
}

func TestWP8aInFlightOrderPostTimeoutStaysUnknownAndHalts(t *testing.T) {
	b := newWP8aBroker(t)
	b.orderBlock = true
	g, wal, _ := wp8aGuard(t, b)
	defer func() { _ = wal.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	rep, err := g.Dispatch(ctx, wp8aLedger(), wp8aOrder(g, "wp8a-inflight-1", instrument.MarketKRXKOSPI, "005930", execution.TIFDay))
	if err == nil {
		t.Fatalf("expected in-flight timeout error")
	}
	_, posts := b.counts()
	if posts != 1 || rep.State != execution.StateUnknown || !g.IsHalted() {
		t.Fatalf("a timeout after the order POST was issued must stay Unknown+HALT: posts=%d state=%s halted=%v", posts, rep.State, g.IsHalted())
	}
}

func TestWP8aSubmitNotSentClassification(t *testing.T) {
	b := newWP8aBroker(t)
	c, err := NewClient(Config{Mode: execution.ModePaper, BaseURL: b.srv.URL, AppKey: "wp8a-app-key", AppSecret: "wp8a-app-secret", AccountNo: "12345678", ProdCode: "01", TokenCachePath: filepath.Join(t.TempDir(), "tok.json")})
	if err != nil {
		t.Fatal(err)
	}
	px, _ := fixed.PriceFromInt(60_000)
	q, _ := fixed.QtyFromInt(1)
	req := execution.OrderRequest{ClientOrderID: "wp8a-direct-1", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: q, ExpectedPrice: px}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.SubmitOrder(ctx, req); !errors.Is(err, execution.ErrOrderNotSent) || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx submit must be ErrOrderNotSent, got %v", err)
	}
	moc := req
	moc.TIF = execution.TIFMOC
	if err := c.ValidateOrder(moc); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("ValidateOrder must reject MOC, got %v", err)
	}
	if _, err := c.SubmitOrder(context.Background(), moc); !errors.Is(err, execution.ErrOrderNotSent) || !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("locally invalid submit must be ErrOrderNotSent+ErrInvalidOrder, got %v", err)
	}
	tokens, posts := b.counts()
	if tokens != 0 || posts != 0 {
		t.Fatalf("not-sent submits must not touch the network: tokens=%d posts=%d", tokens, posts)
	}
	if rep, err := c.SubmitOrder(context.Background(), req); err != nil || rep.State != execution.StateAcked || errors.Is(err, execution.ErrOrderNotSent) {
		t.Fatalf("valid submit failed: %+v err=%v", rep, err)
	}
}

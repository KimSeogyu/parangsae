package ledger

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestShortLedgerZeroTickConservationAndCorpActions(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.April, 1)
	d2 := timeline.MakeDate(2026, time.April, 2)
	initCash, _ := fixed.CashFromInt(10_000_000)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	n := func(v int64) fixed.Notional { x, _ := fixed.NotionalFromInt(v); return x }

	led := New(initCash, AccountingFIFO)
	if err := led.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "005930", Side: SideSell, Qty: q(10), Price: p(50_000), Fee: n(100), Tax: n(1_000),
	}); !errors.Is(err, ErrInsufficientShares) {
		t.Fatalf("expected ErrInsufficientShares without AllowShort, got %v", err)
	}
	if err := led.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "005930", Side: SideSell, Qty: q(10), Price: p(50_000), Fee: n(100), Tax: n(1_000),
		AllowShort: true, MaturityDays: 90,
	}); !errors.Is(err, ErrLocateRequired) {
		t.Fatalf("expected ErrLocateRequired, got %v", err)
	}
	if err := led.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "005930", Side: SideSell, Qty: q(10), Price: p(50_000), Fee: n(100), Tax: n(1_000),
		AllowShort: true, LocateID: "NSDS-1", BorrowFeeBps: fixed.NewBps(365), MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	marks := map[string]fixed.Price{"005930": p(52_000)}
	if err := led.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after short open failed: %v", err)
	}
	coll, err := led.ShortCollateralRequired(marks, fixed.NewBps(10_500))
	if err != nil || coll.Ticks() != 546_000*fixed.Scale {
		t.Fatalf("unexpected 105%% collateral: %+v err=%v", coll, err)
	}
	if err := led.AccrueShortBorrowFees(marks, 10); err != nil {
		t.Fatal(err)
	}
	if err := led.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after borrow fee failed: %v", err)
	}
	if err := led.ApplyCorpAction(CorpAction{Date: d2, Symbol: "005930", Kind: CorpCashDividend, CashPerShare: p(500)}); err != nil {
		t.Fatal(err)
	}
	if err := led.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after short div comp failed: %v", err)
	}
	if err := led.ApplyCorpAction(CorpAction{Date: d2, Symbol: "005930", Kind: CorpSplit, Num: 2, Den: 1}); err != nil {
		t.Fatal(err)
	}
	marks["005930"] = p(26_000)
	if err := led.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after short split failed: %v", err)
	}
	if led.ShortPositions["005930"].Qty != q(20) {
		t.Fatalf("expected 20 short shares after 2:1 split, got %+v", led.ShortPositions["005930"])
	}
	if err := led.ApplyFill(FillEvent{
		Date: d2, SettleDate: d2, Symbol: "005930", Side: SideBuy, Qty: q(12), Price: p(25_000), Fee: n(50),
	}); err != nil {
		t.Fatal(err)
	}
	if err := led.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after partial cover failed: %v", err)
	}
	if exp, err := led.ExpiredShortQty("005930", d1.AddDays(90)); err != nil || exp != q(8) {
		t.Fatalf("expected 8 expired short shares at day 90, got %+v err=%v", exp, err)
	}
	if err := led.ApplyCorpAction(CorpAction{Date: d2, Symbol: "005930", Kind: CorpDelist, CashPerShare: p(20_000)}); err != nil {
		t.Fatal(err)
	}
	if err := led.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after short delist failed: %v", err)
	}
	if len(led.ShortPositions) != 0 {
		t.Fatalf("expected short position cleared on delist")
	}
}

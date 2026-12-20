package ledger

import (
	"errors"
	"testing"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

func TestLedgerConservationReverseSplitCashInLieuAndRollback(t *testing.T) {
	initCash, _ := fixed.CashFromInt(10_000_000)
	l := New(initCash, AccountingFIFO)
	d1 := timeline.MakeDate(2024, time.March, 4)
	d3 := timeline.MakeDate(2024, time.March, 6)
	pBuy, _ := fixed.PriceFromInt(10_000)
	qBuy, _ := fixed.QtyFromInt(103)
	feeBuy, _ := fixed.NotionalFromInt(206)
	zeroN, _ := fixed.NewNotional(0)

	if err := l.ApplyFill(FillEvent{
		Date: d1, SettleDate: d3, Symbol: "005930", Side: SideBuy,
		Qty: qBuy, Price: pBuy, Fee: feeBuy, Tax: zeroN,
	}); err != nil {
		t.Fatalf("buy fill: %v", err)
	}
	marks := map[string]fixed.Price{"005930": pBuy}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after buy: %v", err)
	}

	cilPrice, _ := fixed.PriceFromInt(50_000)
	if err := l.ApplyCorpAction(CorpAction{
		Date: d3, Symbol: "005930", Kind: CorpSplit, Num: 1, Den: 5, CashPerShare: cilPrice,
	}); err != nil {
		t.Fatalf("reverse split: %v", err)
	}
	if l.Positions["005930"].Qty.WholeInt() != 20 {
		t.Fatalf("expected 20 whole shares after 1:5 reverse split of 103, got %d", l.Positions["005930"].Qty.WholeInt())
	}
	marks["005930"] = cilPrice
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after reverse split cash-in-lieu: %v", err)
	}

	if err := l.AccrueIdleCashInterest(fixed.NewBps(350), 30); err != nil {
		t.Fatalf("idle interest: %v", err)
	}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after idle interest: %v", err)
	}

	beforeCash := l.Cash
	hugeQty, _ := fixed.QtyFromInt(1_000_000)
	err := l.ApplyFill(FillEvent{
		Date: d3, SettleDate: d3, Symbol: "005930", Side: SideBuy,
		Qty: hugeQty, Price: cilPrice, Fee: zeroN, Tax: zeroN,
	})
	if !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash, got %v", err)
	}
	if l.Cash != beforeCash {
		t.Fatalf("failed fill must rollback cash atomically")
	}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after rollback: %v", err)
	}
}

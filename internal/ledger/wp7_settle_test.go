package ledger

import (
	"errors"
	"math"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp7LedgerWithPositions(t *testing.T, n int) *Ledger {
	t.Helper()
	initCash, err := fixed.CashFromInt(1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	l := New(initCash, AccountingFIFO)
	acquired := timeline.MakeDate(2024, time.March, 4)
	for i := range n {
		sym := "S" + strconv.Itoa(i)
		lotQty, _ := fixed.QtyFromInt(10)
		lotPx, _ := fixed.PriceFromInt(1_000)
		lots := make([]TaxLot, 3)
		for j := range lots {
			lots[j] = TaxLot{Qty: lotQty, CostPrice: lotPx, CostBasisTicks: 10_000 * fixed.Scale, AcquiredDate: acquired}
		}
		posQty, _ := fixed.QtyFromInt(30)
		l.Positions[sym] = &Position{Symbol: sym, Qty: posQty, Lots: lots, CostBasisTicks: 30_000 * fixed.Scale}
	}
	return l
}

func TestWP7SettlePendingAllocationsDoNotScaleWithPositions(t *testing.T) {
	settle := timeline.MakeDate(2024, time.March, 6)
	later := timeline.MakeDate(2024, time.March, 8)
	oneWon, _ := fixed.CashFromInt(1)
	allocsFor := func(l *Ledger) float64 {
		buf := make([]PendingSettlement, 2)
		var settleErr error
		allocs := testing.AllocsPerRun(50, func() {
			buf[0] = PendingSettlement{SettleDate: settle, Amount: oneWon, Tag: "due"}
			buf[1] = PendingSettlement{SettleDate: later, Amount: oneWon, Tag: "later"}
			l.Pending = buf[:2]
			if err := l.SettlePending(settle); err != nil {
				settleErr = err
			}
		})
		if settleErr != nil {
			t.Fatalf("SettlePending: %v", settleErr)
		}
		return allocs
	}
	few := allocsFor(wp7LedgerWithPositions(t, 1))
	many := allocsFor(wp7LedgerWithPositions(t, 256))
	if many > few {
		t.Fatalf("SettlePending allocations grow with open positions: 1 position=%.0f allocs, 256 positions=%.0f allocs", few, many)
	}
}

func TestWP7SettlePendingOverflowLeavesLedgerUnchanged(t *testing.T) {
	l := wp7LedgerWithPositions(t, 3)
	l.Cash = fixed.NewCash(math.MaxInt64 - 10*fixed.Scale)
	settle := timeline.MakeDate(2024, time.March, 6)
	later := timeline.MakeDate(2024, time.March, 8)
	fiveWon, _ := fixed.CashFromInt(5)
	hundredWon, _ := fixed.CashFromInt(100)
	l.Pending = []PendingSettlement{
		{SettleDate: settle, Amount: fiveWon, Tag: "fits"},
		{SettleDate: settle, Amount: hundredWon, Tag: "overflows"},
		{SettleDate: later, Amount: fiveWon, Tag: "not_due"},
	}
	before := l.Clone()

	err := l.SettlePending(settle)
	if !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected fixed.ErrOverflow from settling past MaxInt64 cash, got %v", err)
	}
	if l.Cash != before.Cash {
		t.Fatalf("cash changed after failed settlement: got %d want %d", l.Cash.Ticks(), before.Cash.Ticks())
	}
	if !reflect.DeepEqual(l.Pending, before.Pending) {
		t.Fatalf("pending changed after failed settlement:\ngot  %+v\nwant %+v", l.Pending, before.Pending)
	}
	if !reflect.DeepEqual(l.Positions, before.Positions) {
		t.Fatalf("positions changed after failed settlement")
	}

	if err := l.SettlePending(later); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected the same overflow on retry, got %v", err)
	}
	l.Pending = l.Pending[2:]
	if err := l.SettlePending(later); err != nil {
		t.Fatalf("settling only the fitting item: %v", err)
	}
	if want := before.Cash.Ticks() + 5*fixed.Scale; l.Cash.Ticks() != want || len(l.Pending) != 0 {
		t.Fatalf("after settling remaining item: cash=%d want %d pending=%+v", l.Cash.Ticks(), want, l.Pending)
	}
}

package ledger

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func rollbackPrice(t *testing.T, ticks int64) fixed.Price {
	t.Helper()
	p, err := fixed.NewPrice(ticks)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func rollbackQty(t *testing.T, ticks int64) fixed.Qty {
	t.Helper()
	q, err := fixed.NewQty(ticks)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func rollbackNotional(t *testing.T, ticks int64) fixed.Notional {
	t.Helper()
	n, err := fixed.NewNotional(ticks)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func randomFill(t *testing.T, rng *rand.Rand, day timeline.Date) FillEvent {
	ev := FillEvent{
		Date:       day,
		SettleDate: day.AddDays(rng.IntN(3)),
		Symbol:     fmt.Sprintf("S%d", rng.IntN(3)),
		Side:       SideBuy + Side(rng.IntN(2)),
		Qty:        rollbackQty(t, fixed.Scale*int64(1+rng.IntN(40))),
		Price:      rollbackPrice(t, fixed.Scale*int64(1+rng.IntN(200))),
		Fee:        rollbackNotional(t, int64(rng.IntN(1_000_000))),
		AllowShort: rng.IntN(2) == 0,
	}
	switch rng.IntN(8) {
	case 0:
		ev.Tax = rollbackNotional(t, math.MaxInt64-int64(rng.IntN(1_000_000)))
	case 1:
		ev.Fee = rollbackNotional(t, fixed.Scale*1_000_000)
	case 2:
		ev.Price, ev.Qty = rollbackPrice(t, 1), rollbackQty(t, 1)
	}
	if ev.AllowShort && rng.IntN(4) != 0 {
		ev.LocateID, ev.MaturityDays, ev.BorrowFeeBps = "NSDS", 30, fixed.NewBps(200)
	}
	return ev
}

func TestRejectedFillLeavesTheLedgerUnchanged(t *testing.T) {
	rng := rand.New(rand.NewPCG(13, 17))
	rejected := map[string]int{}
	for round := range 400 {
		l := New(fixed.NewCash(fixed.Scale*20_000), AccountingFIFO+LotAccounting(round%2))
		day := timeline.MakeDate(2024, time.January, 2)
		for step := range 60 {
			day = day.AddDays(rng.IntN(2))
			before := l.Clone()
			ev := randomFill(t, rng, day)
			err := l.ApplyFill(ev)
			if err == nil {
				if err := l.SettlePending(day); err != nil {
					t.Fatal(err)
				}
				continue
			}
			rejected[err.Error()]++
			if after := l.Clone(); !reflect.DeepEqual(after, before) {
				t.Fatalf("round %d step %d: fill %+v rejected with %v changed the ledger\nbefore %+v\nafter  %+v", round, step, ev, err, before, after)
			}
		}
	}
	for _, want := range []error{ErrInsufficientCash, ErrInsufficientShares, ErrZeroNotional, ErrLocateRequired, fixed.ErrOverflow} {
		if rejected[want.Error()] == 0 {
			t.Errorf("no generated fill was rejected with %v: %v", want, rejected)
		}
	}
}

func ledgerHolding(t *testing.T, symbols int) (*Ledger, map[string]fixed.Price) {
	t.Helper()
	l := New(fixed.NewCash(fixed.Scale*1_000_000), AccountingFIFO)
	marks := make(map[string]fixed.Price)
	day := timeline.MakeDate(2024, time.January, 2)
	for i := range symbols {
		sym := fmt.Sprintf("S%02d", i)
		marks[sym] = rollbackPrice(t, fixed.Scale*100)
		if err := l.ApplyFill(FillEvent{Date: day, SettleDate: day, Symbol: sym, Side: SideBuy, Qty: rollbackQty(t, fixed.Scale*10), Price: marks[sym]}); err != nil {
			t.Fatal(err)
		}
	}
	return l, marks
}

func TestFillAndConservationCostDoesNotGrowWithHeldPositions(t *testing.T) {
	allocsOf := func(symbols int) (float64, float64) {
		l, marks := ledgerHolding(t, symbols)
		day := timeline.MakeDate(2024, time.January, 3)
		buy := FillEvent{Date: day, SettleDate: day, Symbol: "S00", Side: SideBuy, Qty: rollbackQty(t, fixed.Scale), Price: marks["S00"]}
		sell := buy
		sell.Side = SideSell
		fills := testing.AllocsPerRun(50, func() {
			if err := l.ApplyFill(buy); err != nil {
				t.Fatal(err)
			}
			if err := l.ApplyFill(sell); err != nil {
				t.Fatal(err)
			}
		})
		checks := testing.AllocsPerRun(50, func() {
			if err := l.VerifyConservation(marks); err != nil {
				t.Fatal(err)
			}
		})
		return fills, checks
	}
	oneFill, oneCheck := allocsOf(1)
	manyFill, manyCheck := allocsOf(12)
	if manyFill != oneFill {
		t.Errorf("a fill touches one symbol but allocates %.0f times with 12 positions and %.0f with 1", manyFill, oneFill)
	}
	if manyCheck != oneCheck {
		t.Errorf("a conservation check allocates %.0f times with 12 positions and %.0f with 1", manyCheck, oneCheck)
	}
}

func TestConservationIsExactBeyondInt64(t *testing.T) {
	huge := fixed.NewCash(math.MaxInt64)
	l := New(huge, AccountingFIFO)
	day := timeline.MakeDate(2024, time.January, 2)
	l.Pending = []PendingSettlement{{SettleDate: day, Amount: huge}, {SettleDate: day, Amount: huge}}
	l.RealizedPnL, l.InterestEarned = huge, huge
	if err := l.VerifyConservation(nil); err != nil {
		t.Fatalf("3 x MaxInt64 on both sides is conserved, got %v", err)
	}
	l.InterestEarned = fixed.NewCash(math.MaxInt64 - 1)
	err := l.VerifyConservation(nil)
	if err == nil || !strings.Contains(err.Error(), "lhs=27670116110564327421 rhs=27670116110564327420 diff=1 ticks") {
		t.Fatalf("a one-tick drift above int64 must be reported exactly, got %v", err)
	}
}

func TestLotSumsAreExactBeyondInt64(t *testing.T) {
	lot := func(ticks int64) TaxLot { return TaxLot{Qty: rollbackQty(t, ticks), CostBasisTicks: ticks} }
	mark := rollbackPrice(t, 1)
	cases := []struct {
		name string
		pos  Position
		want string
	}{
		{"sum equals the position", Position{Qty: rollbackQty(t, math.MaxInt64), CostBasisTicks: math.MaxInt64, Lots: []TaxLot{lot(math.MaxInt64 - 5), lot(5)}}, ""},
		{"one tick short", Position{Qty: rollbackQty(t, 10), CostBasisTicks: 10, Lots: []TaxLot{lot(4), lot(5)}}, "FIFO lot sum mismatch"},
		{"sum wraps around int64", Position{Qty: rollbackQty(t, 10), CostBasisTicks: 10, Lots: []TaxLot{lot(math.MaxInt64), lot(math.MaxInt64), lot(12)}}, "FIFO lot sum mismatch"},
		{"invalid lot after an exceeded sum", Position{Qty: rollbackQty(t, 10), CostBasisTicks: 10, Lots: []TaxLot{lot(11), {Qty: rollbackQty(t, 1), CostBasisTicks: -1}}}, "invalid FIFO lot"},
	}
	for _, tc := range cases {
		l := New(fixed.NewCash(0), AccountingFIFO)
		l.Positions["X"] = &tc.pos
		l.RealizedPnL = fixed.NewCash(tc.pos.CostBasisTicks)
		err := l.VerifyConservation(map[string]fixed.Price{"X": mark})
		if tc.want == "" && err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

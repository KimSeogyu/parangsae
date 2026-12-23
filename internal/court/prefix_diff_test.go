package court

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func visibleUpTo[T any](items []T, at func(int) timeline.DecisionTime, cutoff timeline.DecisionTime) []int {
	var out []int
	for i := range items {
		if at(i).Micros() <= cutoff.Micros() {
			out = append(out, i)
		}
	}
	return out
}

func prefixDiffOracle(a, b *engine.RunResult, cutoff timeline.DecisionTime) string {
	c := cutoff.Micros()
	ea := visibleUpTo(a.EquityCurve, func(i int) timeline.DecisionTime { return a.EquityCurve[i].DecisionTime }, cutoff)
	eb := visibleUpTo(b.EquityCurve, func(i int) timeline.DecisionTime { return b.EquityCurve[i].DecisionTime }, cutoff)
	if len(ea) != len(eb) {
		return fmt.Sprintf("cutoff=%d equity count %d != %d", c, len(ea), len(eb))
	}
	for k := range ea {
		if x := a.EquityCurve[ea[k]]; x != b.EquityCurve[eb[k]] {
			return fmt.Sprintf("cutoff=%d date=%s equity point[%d] differs", c, x.Date.ISO(), k)
		}
	}
	da := visibleUpTo(a.Decisions, func(i int) timeline.DecisionTime { return a.Decisions[i].DecisionTime }, cutoff)
	db := visibleUpTo(b.Decisions, func(i int) timeline.DecisionTime { return b.Decisions[i].DecisionTime }, cutoff)
	if len(da) != len(db) {
		return fmt.Sprintf("cutoff=%d decision count %d != %d", c, len(da), len(db))
	}
	for k := range da {
		if diff := decisionDiffOracle(a.Decisions[da[k]], b.Decisions[db[k]], k, c); diff != "" {
			return diff
		}
	}
	fa := visibleUpTo(a.Fills, func(i int) timeline.DecisionTime { return a.FillDecisionTimes[i] }, cutoff)
	fb := visibleUpTo(b.Fills, func(i int) timeline.DecisionTime { return b.FillDecisionTimes[i] }, cutoff)
	if len(fa) != len(fb) {
		return fmt.Sprintf("cutoff=%d fill count %d != %d", c, len(fa), len(fb))
	}
	for k := range fa {
		at := a.FillDecisionTimes[fa[k]]
		if a.Fills[fa[k]] != b.Fills[fb[k]] || at != b.FillDecisionTimes[fb[k]] {
			return fmt.Sprintf("cutoff=%d fill[%d] differs at %d", c, k, at.Micros())
		}
	}
	ra := visibleUpTo(a.RejectedOrders, func(i int) timeline.DecisionTime { return a.RejectedOrders[i].DecisionTime }, cutoff)
	rb := visibleUpTo(b.RejectedOrders, func(i int) timeline.DecisionTime { return b.RejectedOrders[i].DecisionTime }, cutoff)
	if len(ra) != len(rb) {
		return fmt.Sprintf("cutoff=%d rejected order count %d != %d", c, len(ra), len(rb))
	}
	for k := range ra {
		if x := a.RejectedOrders[ra[k]]; x != b.RejectedOrders[rb[k]] {
			return fmt.Sprintf("cutoff=%d rejected_order[%d] differs at %d", c, k, x.DecisionTime.Micros())
		}
	}
	return ""
}

func decisionDiffOracle(a, b engine.DecisionRecord, k int, c timeline.UtcMicros) string {
	at := a.DecisionTime.Micros()
	if a.DecisionTime != b.DecisionTime {
		return fmt.Sprintf("cutoff=%d decision[%d] time %d != %d", c, k, at, b.DecisionTime.Micros())
	}
	if len(a.Orders) != len(b.Orders) {
		return fmt.Sprintf("cutoff=%d orders count at %d: %d != %d", c, at, len(a.Orders), len(b.Orders))
	}
	oa, ob := slices.Clone(a.Orders), slices.Clone(b.Orders)
	slices.SortStableFunc(oa, compareFullOrderRequests)
	slices.SortStableFunc(ob, compareFullOrderRequests)
	for j := range oa {
		if oa[j] != ob[j] {
			return fmt.Sprintf("cutoff=%d order[%d] differs at %d", c, j, at)
		}
	}
	return ""
}

func prefixTestResult(rng *rand.Rand) *engine.RunResult {
	at := func() timeline.DecisionTime { return timeline.NewDecisionTime(timeline.UtcMicros(1 + rng.IntN(12))) }
	date := timeline.MakeDate(2024, time.March, 4)
	res := &engine.RunResult{}
	for i := range 4 + rng.IntN(8) {
		res.EquityCurve = append(res.EquityCurve, engine.EquityPoint{Date: date.AddDays(i), DecisionTime: at(), Equity: fixed.NewCash(int64(i))})
		res.Fills = append(res.Fills, ledger.FillEvent{Date: date, Symbol: fmt.Sprintf("S%d", i), Side: ledger.SideBuy})
		res.FillDecisionTimes = append(res.FillDecisionTimes, at())
		res.RejectedOrders = append(res.RejectedOrders, engine.RejectedOrder{DecisionTime: at(), Date: date, ClientOrderID: fmt.Sprintf("r%d", i)})
		dec := engine.DecisionRecord{DecisionTime: at()}
		for j := range rng.IntN(4) {
			dec.Orders = append(dec.Orders, execution.OrderRequest{ClientOrderID: fmt.Sprintf("o%d-%d", i, j), Symbol: fmt.Sprintf("S%d", rng.IntN(3)), Side: ledger.SideBuy, Date: date})
		}
		res.Decisions = append(res.Decisions, dec)
	}
	return res
}

func cloneRunRecords(res *engine.RunResult) *engine.RunResult {
	cp := &engine.RunResult{
		EquityCurve:       slices.Clone(res.EquityCurve),
		Fills:             slices.Clone(res.Fills),
		FillDecisionTimes: slices.Clone(res.FillDecisionTimes),
		RejectedOrders:    slices.Clone(res.RejectedOrders),
		Decisions:         slices.Clone(res.Decisions),
	}
	for i := range cp.Decisions {
		cp.Decisions[i].Orders = slices.Clone(cp.Decisions[i].Orders)
	}
	return cp
}

func perturbRunRecords(rng *rand.Rand, res *engine.RunResult) {
	i := rng.IntN(min(len(res.EquityCurve), len(res.RejectedOrders)))
	late := timeline.NewDecisionTime(timeline.UtcMicros(1 + rng.IntN(12)))
	switch rng.IntN(9) {
	case 0:
		res.EquityCurve[i].PendingCash = fixed.NewCash(1)
	case 1:
		res.EquityCurve = slices.Delete(res.EquityCurve, i, i+1)
	case 2:
		res.Decisions[i].DecisionTime = late
	case 3:
		rng.Shuffle(len(res.Decisions[i].Orders), func(x, y int) {
			o := res.Decisions[i].Orders
			o[x], o[y] = o[y], o[x]
		})
	case 4:
		if o := res.Decisions[i].Orders; len(o) > 0 {
			o[len(o)-1].ReduceOnly = true
		}
	case 5:
		res.Fills[i].LocateID = "changed"
	case 6:
		res.FillDecisionTimes[i] = late
	case 7:
		res.RejectedOrders[i].Reason = "changed"
	case 8:
		res.RejectedOrders = slices.Delete(res.RejectedOrders, i, i+1)
	}
}

func TestPrefixDiffReportsTheFirstVisibleDifferenceOfFilteredRecords(t *testing.T) {
	rng := rand.New(rand.NewPCG(21, 34))
	differing := 0
	for round := range 3000 {
		a := prefixTestResult(rng)
		b := cloneRunRecords(a)
		for range rng.IntN(3) {
			perturbRunRecords(rng, b)
		}
		for us := range timeline.UtcMicros(14) {
			cutoff := timeline.NewDecisionTime(us)
			got, want := firstPrefixDiff(a, b, cutoff), prefixDiffOracle(a, b, cutoff)
			if got != want {
				t.Fatalf("round %d cutoff %d: got %q, want %q", round, us, got, want)
			}
			if want != "" {
				differing++
			}
		}
	}
	if differing < 1000 {
		t.Fatalf("only %d differing prefixes generated, the comparison is vacuous", differing)
	}
}

func TestPrefixDiffDoesNotCopyTheComparedRecords(t *testing.T) {
	short := prefixTestResult(rand.New(rand.NewPCG(5, 8)))
	for i := range short.Decisions {
		slices.SortStableFunc(short.Decisions[i].Orders, compareFullOrderRequests)
	}
	long := cloneRunRecords(short)
	for range 6 {
		long.EquityCurve = append(long.EquityCurve, long.EquityCurve...)
		long.Decisions = append(long.Decisions, long.Decisions...)
		long.Fills = append(long.Fills, long.Fills...)
		long.FillDecisionTimes = append(long.FillDecisionTimes, long.FillDecisionTimes...)
		long.RejectedOrders = append(long.RejectedOrders, long.RejectedOrders...)
	}
	cutoff := timeline.NewDecisionTime(12)
	allocsOf := func(res *engine.RunResult) float64 {
		other := cloneRunRecords(res)
		if diff := firstPrefixDiff(res, other, cutoff); diff != "" {
			t.Fatalf("equal runs differ: %s", diff)
		}
		return testing.AllocsPerRun(20, func() { _ = firstPrefixDiff(res, other, cutoff) })
	}
	if a, b := allocsOf(short), allocsOf(long); a != b {
		t.Fatalf("P1 compares two equal prefixes per cutoff and must not copy them: %.0f allocs for %d records, %.0f for %d", a, len(short.Fills), b, len(long.Fills))
	}
}

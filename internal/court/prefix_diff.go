package court

import (
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func compareInt64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func compareFullOrderRequests(a, b execution.OrderRequest) int {
	if c := engine.CompareOrderRequests(a, b); c != 0 {
		return c
	}
	if c := compareInt64(int64(a.Market), int64(b.Market)); c != 0 {
		return c
	}
	if c := compareInt64(a.ExpectedPrice.Ticks(), b.ExpectedPrice.Ticks()); c != 0 {
		return c
	}
	if c := compareInt64(a.ExpectedCost.Ticks(), b.ExpectedCost.Ticks()); c != 0 {
		return c
	}
	if c := a.Date.Compare(b.Date); c != 0 {
		return c
	}
	if a.ReduceOnly != b.ReduceOnly {
		if !a.ReduceOnly {
			return -1
		}
		return 1
	}
	return 0
}

func canonicalizeOrders(orders []execution.OrderRequest) []execution.OrderRequest {
	if slices.IsSortedFunc(orders, compareFullOrderRequests) {
		return orders
	}
	cp := slices.Clone(orders)
	slices.SortStableFunc(cp, compareFullOrderRequests)
	return cp
}

func sameOrderRequestFields(a, b execution.OrderRequest) bool {
	return a.ClientOrderID == b.ClientOrderID &&
		a.Symbol == b.Symbol &&
		a.Market == b.Market &&
		a.Side == b.Side &&
		a.Type == b.Type &&
		a.TIF == b.TIF &&
		a.Qty.Ticks() == b.Qty.Ticks() &&
		a.LimitPrice.Ticks() == b.LimitPrice.Ticks() &&
		a.StopPrice.Ticks() == b.StopPrice.Ticks() &&
		a.ExpectedPrice.Ticks() == b.ExpectedPrice.Ticks() &&
		a.ExpectedCost.Ticks() == b.ExpectedCost.Ticks() &&
		a.Date == b.Date &&
		a.ReduceOnly == b.ReduceOnly &&
		a.LocateID == b.LocateID
}

type prefixLog struct {
	n      int
	timeAt func(int) timeline.DecisionTime
}

func (l prefixLog) next(i int, cutoff timeline.DecisionTime) int {
	for i < l.n && l.timeAt(i).Micros() > cutoff.Micros() {
		i++
	}
	return i
}

func (l prefixLog) count(cutoff timeline.DecisionTime) int {
	n := 0
	for i := l.next(0, cutoff); i < l.n; i = l.next(i+1, cutoff) {
		n++
	}
	return n
}

type prefixCheck struct {
	what string
	a, b prefixLog
	diff func(pos, i, j int) string
}

func (c prefixCheck) firstDiff(cutoff timeline.DecisionTime) string {
	if na, nb := c.a.count(cutoff), c.b.count(cutoff); na != nb {
		return fmt.Sprintf("cutoff=%d %s count %d != %d", cutoff.Micros(), c.what, na, nb)
	}
	j := c.b.next(0, cutoff)
	for pos, i := 0, c.a.next(0, cutoff); i < c.a.n; pos, i = pos+1, c.a.next(i+1, cutoff) {
		if diff := c.diff(pos, i, j); diff != "" {
			return diff
		}
		j = c.b.next(j+1, cutoff)
	}
	return ""
}

func firstPrefixDiff(a, b *engine.RunResult, cutoff timeline.DecisionTime) string {
	if diff := firstEquityPrefixDiff(a.EquityCurve, b.EquityCurve, cutoff); diff != "" {
		return diff
	}
	if diff := firstDecisionPrefixDiff(a.Decisions, b.Decisions, cutoff); diff != "" {
		return diff
	}
	if diff := firstFillPrefixDiff(a, b, cutoff); diff != "" {
		return diff
	}
	return firstRejectedPrefixDiff(a.RejectedOrders, b.RejectedOrders, cutoff)
}

func firstEquityPrefixDiff(a, b []engine.EquityPoint, cutoff timeline.DecisionTime) string {
	return prefixCheck{
		what: "equity",
		a:    prefixLog{n: len(a), timeAt: func(i int) timeline.DecisionTime { return a[i].DecisionTime }},
		b:    prefixLog{n: len(b), timeAt: func(i int) timeline.DecisionTime { return b[i].DecisionTime }},
		diff: func(pos, i, j int) string {
			if sameEquityPoint(a[i], b[j]) {
				return ""
			}
			return fmt.Sprintf("cutoff=%d date=%s equity point[%d] differs", cutoff.Micros(), a[i].Date.ISO(), pos)
		},
	}.firstDiff(cutoff)
}

func sameEquityPoint(a, b engine.EquityPoint) bool {
	return a.Date == b.Date &&
		a.DecisionTime.Micros() == b.DecisionTime.Micros() &&
		a.Equity.Ticks() == b.Equity.Ticks() &&
		a.Cash.Ticks() == b.Cash.Ticks() &&
		a.PendingCash.Ticks() == b.PendingCash.Ticks()
}

func firstDecisionPrefixDiff(a, b []engine.DecisionRecord, cutoff timeline.DecisionTime) string {
	return prefixCheck{
		what: "decision",
		a:    prefixLog{n: len(a), timeAt: func(i int) timeline.DecisionTime { return a[i].DecisionTime }},
		b:    prefixLog{n: len(b), timeAt: func(i int) timeline.DecisionTime { return b[i].DecisionTime }},
		diff: func(pos, i, j int) string { return firstSingleDecisionDiff(a[i], b[j], pos, cutoff) },
	}.firstDiff(cutoff)
}

func firstSingleDecisionDiff(da, db engine.DecisionRecord, idx int, cutoff timeline.DecisionTime) string {
	if da.DecisionTime.Micros() != db.DecisionTime.Micros() {
		return fmt.Sprintf("cutoff=%d decision[%d] time %d != %d", cutoff.Micros(), idx, da.DecisionTime.Micros(), db.DecisionTime.Micros())
	}
	if len(da.Orders) != len(db.Orders) {
		return fmt.Sprintf("cutoff=%d orders count at %d: %d != %d", cutoff.Micros(), da.DecisionTime.Micros(), len(da.Orders), len(db.Orders))
	}
	oa := canonicalizeOrders(da.Orders)
	ob := canonicalizeOrders(db.Orders)
	for j := range oa {
		if !sameOrderRequestFields(oa[j], ob[j]) {
			return fmt.Sprintf("cutoff=%d order[%d] differs at %d", cutoff.Micros(), j, da.DecisionTime.Micros())
		}
	}
	return ""
}

func firstFillPrefixDiff(a, b *engine.RunResult, cutoff timeline.DecisionTime) string {
	if len(a.Fills) != len(a.FillDecisionTimes) || len(b.Fills) != len(b.FillDecisionTimes) {
		return fmt.Sprintf("cutoff=%d fill decision timestamp length mismatch", cutoff.Micros())
	}
	return prefixCheck{
		what: "fill",
		a:    prefixLog{n: len(a.Fills), timeAt: func(i int) timeline.DecisionTime { return a.FillDecisionTimes[i] }},
		b:    prefixLog{n: len(b.Fills), timeAt: func(i int) timeline.DecisionTime { return b.FillDecisionTimes[i] }},
		diff: func(pos, i, j int) string {
			at := a.FillDecisionTimes[i]
			if at.Micros() == b.FillDecisionTimes[j].Micros() && sameFill(a.Fills[i], b.Fills[j]) {
				return ""
			}
			return fmt.Sprintf("cutoff=%d fill[%d] differs at %d", cutoff.Micros(), pos, at.Micros())
		},
	}.firstDiff(cutoff)
}

func sameFill(a, b ledger.FillEvent) bool {
	return a.Date == b.Date &&
		a.SettleDate == b.SettleDate &&
		a.Symbol == b.Symbol &&
		a.Side == b.Side &&
		a.Qty.Ticks() == b.Qty.Ticks() &&
		a.Price.Ticks() == b.Price.Ticks() &&
		a.Fee.Ticks() == b.Fee.Ticks() &&
		a.Tax.Ticks() == b.Tax.Ticks() &&
		a.LocateID == b.LocateID
}

func firstRejectedPrefixDiff(a, b []engine.RejectedOrder, cutoff timeline.DecisionTime) string {
	return prefixCheck{
		what: "rejected order",
		a:    prefixLog{n: len(a), timeAt: func(i int) timeline.DecisionTime { return a[i].DecisionTime }},
		b:    prefixLog{n: len(b), timeAt: func(i int) timeline.DecisionTime { return b[i].DecisionTime }},
		diff: func(pos, i, j int) string {
			if sameRejectedOrder(a[i], b[j]) {
				return ""
			}
			return fmt.Sprintf("cutoff=%d rejected_order[%d] differs at %d", cutoff.Micros(), pos, a[i].DecisionTime.Micros())
		},
	}.firstDiff(cutoff)
}

func sameRejectedOrder(a, b engine.RejectedOrder) bool {
	return a.DecisionTime.Micros() == b.DecisionTime.Micros() &&
		a.Date == b.Date &&
		a.ClientOrderID == b.ClientOrderID &&
		a.Symbol == b.Symbol &&
		a.Side == b.Side &&
		a.Reason == b.Reason
}

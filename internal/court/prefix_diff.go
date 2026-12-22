package court

import (
	"fmt"
	"sort"

	"parangsae/internal/engine"
	"parangsae/internal/execution"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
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
	cp := make([]execution.OrderRequest, len(orders))
	copy(cp, orders)
	sort.SliceStable(cp, func(i, j int) bool {
		return compareFullOrderRequests(cp[i], cp[j]) < 0
	})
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

func filterEquityUpTo(pts []engine.EquityPoint, cutoff timeline.DecisionTime) []engine.EquityPoint {
	var out []engine.EquityPoint
	for _, pt := range pts {
		if pt.DecisionTime.Micros() <= cutoff.Micros() {
			out = append(out, pt)
		}
	}
	return out
}

func firstEquityPrefixDiff(a, b []engine.EquityPoint, cutoff timeline.DecisionTime) string {
	aEq := filterEquityUpTo(a, cutoff)
	bEq := filterEquityUpTo(b, cutoff)
	if len(aEq) != len(bEq) {
		return fmt.Sprintf("cutoff=%d equity count %d != %d", cutoff.Micros(), len(aEq), len(bEq))
	}
	for i := range aEq {
		if !sameEquityPoint(aEq[i], bEq[i]) {
			return fmt.Sprintf("cutoff=%d date=%s equity point[%d] differs", cutoff.Micros(), aEq[i].Date.ISO(), i)
		}
	}
	return ""
}

func sameEquityPoint(a, b engine.EquityPoint) bool {
	return a.Date == b.Date &&
		a.DecisionTime.Micros() == b.DecisionTime.Micros() &&
		a.Equity.Ticks() == b.Equity.Ticks() &&
		a.Cash.Ticks() == b.Cash.Ticks() &&
		a.PendingCash.Ticks() == b.PendingCash.Ticks()
}

func filterDecisionsUpTo(decs []engine.DecisionRecord, cutoff timeline.DecisionTime) []engine.DecisionRecord {
	var out []engine.DecisionRecord
	for _, d := range decs {
		if d.DecisionTime.Micros() <= cutoff.Micros() {
			out = append(out, d)
		}
	}
	return out
}

func firstDecisionPrefixDiff(a, b []engine.DecisionRecord, cutoff timeline.DecisionTime) string {
	aDec := filterDecisionsUpTo(a, cutoff)
	bDec := filterDecisionsUpTo(b, cutoff)
	if len(aDec) != len(bDec) {
		return fmt.Sprintf("cutoff=%d decision count %d != %d", cutoff.Micros(), len(aDec), len(bDec))
	}
	for i := range aDec {
		if diff := firstSingleDecisionDiff(aDec[i], bDec[i], i, cutoff); diff != "" {
			return diff
		}
	}
	return ""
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

type timedFill struct {
	dt timeline.DecisionTime
	ev ledger.FillEvent
}

func filterFillsUpTo(res *engine.RunResult, cutoff timeline.DecisionTime) []timedFill {
	var out []timedFill
	for i, ev := range res.Fills {
		if res.FillDecisionTimes[i].Micros() <= cutoff.Micros() {
			out = append(out, timedFill{dt: res.FillDecisionTimes[i], ev: ev})
		}
	}
	return out
}

func firstFillPrefixDiff(a, b *engine.RunResult, cutoff timeline.DecisionTime) string {
	if len(a.Fills) != len(a.FillDecisionTimes) || len(b.Fills) != len(b.FillDecisionTimes) {
		return fmt.Sprintf("cutoff=%d fill decision timestamp length mismatch", cutoff.Micros())
	}
	aFills := filterFillsUpTo(a, cutoff)
	bFills := filterFillsUpTo(b, cutoff)
	if len(aFills) != len(bFills) {
		return fmt.Sprintf("cutoff=%d fill count %d != %d", cutoff.Micros(), len(aFills), len(bFills))
	}
	for i := range aFills {
		if !sameTimedFill(aFills[i], bFills[i]) {
			return fmt.Sprintf("cutoff=%d fill[%d] differs at %d", cutoff.Micros(), i, aFills[i].dt.Micros())
		}
	}
	return ""
}

func sameTimedFill(a, b timedFill) bool {
	fa, fb := a.ev, b.ev
	return a.dt.Micros() == b.dt.Micros() &&
		fa.Date == fb.Date &&
		fa.SettleDate == fb.SettleDate &&
		fa.Symbol == fb.Symbol &&
		fa.Side == fb.Side &&
		fa.Qty.Ticks() == fb.Qty.Ticks() &&
		fa.Price.Ticks() == fb.Price.Ticks() &&
		fa.Fee.Ticks() == fb.Fee.Ticks() &&
		fa.Tax.Ticks() == fb.Tax.Ticks() &&
		fa.LocateID == fb.LocateID
}

func filterRejectedUpTo(rej []engine.RejectedOrder, cutoff timeline.DecisionTime) []engine.RejectedOrder {
	var out []engine.RejectedOrder
	for _, r := range rej {
		if r.DecisionTime.Micros() <= cutoff.Micros() {
			out = append(out, r)
		}
	}
	return out
}

func firstRejectedPrefixDiff(a, b []engine.RejectedOrder, cutoff timeline.DecisionTime) string {
	aRej := filterRejectedUpTo(a, cutoff)
	bRej := filterRejectedUpTo(b, cutoff)
	if len(aRej) != len(bRej) {
		return fmt.Sprintf("cutoff=%d rejected order count %d != %d", cutoff.Micros(), len(aRej), len(bRej))
	}
	for i := range aRej {
		if !sameRejectedOrder(aRej[i], bRej[i]) {
			return fmt.Sprintf("cutoff=%d rejected_order[%d] differs at %d", cutoff.Micros(), i, aRej[i].DecisionTime.Micros())
		}
	}
	return ""
}

func sameRejectedOrder(a, b engine.RejectedOrder) bool {
	return a.DecisionTime.Micros() == b.DecisionTime.Micros() &&
		a.Date == b.Date &&
		a.ClientOrderID == b.ClientOrderID &&
		a.Symbol == b.Symbol &&
		a.Side == b.Side &&
		a.Reason == b.Reason
}

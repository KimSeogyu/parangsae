package court

import (
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func judgeAccountingAndFills(res *engine.RunResult) Proposition {
	prop := Proposition{
		Index: 2,
		Name:  "Real Fills & Exact Conservation",
	}
	if summary, ce, failed := checkCoreAccounting(res); failed {
		prop.Summary = summary
		prop.Counterexample = ce
		return prop
	}
	if summary, ce, failed := checkOpenLongMarks(res); failed {
		prop.Summary = summary
		prop.Counterexample = ce
		return prop
	}
	if summary, ce, failed := checkOpenShortMarks(res); failed {
		prop.Summary = summary
		prop.Counterexample = ce
		return prop
	}
	prop.Passed = true
	prop.Summary = fmt.Sprintf("0-tick conservation & verified raw marks across %d fills (%d unfillable orders rejected)", len(res.Fills), len(res.RejectedOrders))
	return prop
}

func checkCoreAccounting(res *engine.RunResult) (string, string, bool) {
	if res == nil || res.FinalLedger == nil {
		return "nil run result or final ledger", "missing FinalLedger", true
	}
	if res.ConservationErr != nil {
		return "ledger conservation violated", res.ConservationErr.Error(), true
	}
	if err := res.FinalLedger.VerifyConservation(res.Marks); err != nil {
		return "final big.Rat conservation check failed", err.Error(), true
	}
	if len(res.Fills) != len(res.FillDecisionTimes) {
		return "fill decision timestamp count mismatch", fmt.Sprintf("fills=%d != fill_decision_times=%d", len(res.Fills), len(res.FillDecisionTimes)), true
	}
	if !res.AllFillsVerifiedRaw {
		return "unverified raw price used in fill", "AllFillsVerifiedRaw is false", true
	}
	return "", "", false
}

func checkOpenLongMarks(res *engine.RunResult) (string, string, bool) {
	if len(res.FinalLedger.Positions) == 0 {
		return "", "", false
	}
	syms := make([]string, 0, len(res.FinalLedger.Positions))
	for sym, pos := range res.FinalLedger.Positions {
		if pos != nil && !pos.Qty.IsZero() {
			syms = append(syms, sym)
		}
	}
	sort.Strings(syms)
	for _, sym := range syms {
		pos := res.FinalLedger.Positions[sym]
		mark, hasMark := res.Marks[sym]
		verified := hasMark && res.VerifiedMarks[sym]
		zeroBasisEnt := hasMark && res.ZeroBasisEntitlements[sym] && pos.CostBasisTicks == 0 && mark.IsZero()
		if !verified && !zeroBasisEnt {
			return "unverified terminal mark on open position", fmt.Sprintf("symbol=%s qty=%s lacks verified raw mark", sym, fixed.FormatDecimal(pos.Qty.Ticks())), true
		}
	}
	return "", "", false
}

func checkOpenShortMarks(res *engine.RunResult) (string, string, bool) {
	if len(res.FinalLedger.ShortPositions) == 0 {
		return "", "", false
	}
	shortSyms := make([]string, 0, len(res.FinalLedger.ShortPositions))
	for sym, sp := range res.FinalLedger.ShortPositions {
		if sp != nil && !sp.Qty.IsZero() {
			shortSyms = append(shortSyms, sym)
		}
	}
	sort.Strings(shortSyms)
	for _, sym := range shortSyms {
		sp := res.FinalLedger.ShortPositions[sym]
		_, hasMark := res.Marks[sym]
		if !hasMark || !res.VerifiedMarks[sym] {
			return "unverified terminal mark on open short position", fmt.Sprintf("symbol=%s short_qty=%s lacks verified raw mark", sym, fixed.FormatDecimal(sp.Qty.Ticks())), true
		}
	}
	return "", "", false
}

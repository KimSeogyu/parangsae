package pitguard

import (
	"fmt"
	"math"
)

type PeriodKey struct {
	Start string
	End   string
}

type Fact struct {
	Start string
	End   string
	Filed string
	Form  string
	Val   float64
}

type SplitEvent struct {
	Date  string
	Ratio float64
}

func isPeriodicForm(form string) bool {
	return form == "10-K" || form == "10-Q" || form == "10-K/A" || form == "10-Q/A"
}

func SelectLatestPIT(facts []Fact, asOfDate string) map[PeriodKey]Fact {
	out := make(map[PeriodKey]Fact)
	for _, f := range facts {
		if !isPeriodicForm(f.Form) {
			continue
		}
		if f.Filed == "" || f.Filed > asOfDate {
			continue
		}
		key := PeriodKey{Start: f.Start, End: f.End}
		prev, exists := out[key]
		if !exists || f.Filed > prev.Filed {
			out[key] = f
		}
	}
	return out
}

func AdjustSharesForSplits(shares float64, sharesEnd, asOfDate string, splits []SplitEvent) (float64, float64) {
	factor := 1.0
	for _, sp := range splits {
		if sp.Ratio <= 0 {
			continue
		}
		if sp.Date > sharesEnd && sp.Date <= asOfDate {
			factor *= sp.Ratio
		}
	}
	return shares * factor, factor
}

func CheckYieldSanity(symbol string, ebitYield, maxAbsYield float64) error {
	if math.IsNaN(ebitYield) || math.IsInf(ebitYield, 0) {
		return fmt.Errorf("pitguard: %s non-finite ebit_yield=%v", symbol, ebitYield)
	}
	if math.Abs(ebitYield) > maxAbsYield {
		return fmt.Errorf("pitguard: %s ebit_yield=%.4f exceeds bound %.4f (check post-filing stock splits or predecessor CIK)", symbol, ebitYield, maxAbsYield)
	}
	return nil
}

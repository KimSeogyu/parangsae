package court

import (
	"fmt"
	"sort"

	"parangsae/internal/engine"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type terminalBar struct {
	date   timeline.Date
	market instrument.Market
}

func marketBarOf(f timeline.Fact) (string, pit.MarketBar, bool) {
	if f.Kind != timeline.FactBar {
		return "", pit.MarketBar{}, false
	}
	var bar pit.MarketBar
	switch p := f.Payload.(type) {
	case pit.MarketBar:
		bar = p
	case *pit.MarketBar:
		if p == nil {
			return "", pit.MarketBar{}, false
		}
		bar = *p
	default:
		return "", pit.MarketBar{}, false
	}
	if bar.Symbol == "" {
		return f.Symbol, bar, true
	}
	return bar.Symbol, bar, true
}

func lastBarBySymbol(stream *timeline.Stream) map[string]terminalBar {
	out := make(map[string]terminalBar)
	if stream == nil || stream.Len() == 0 {
		return out
	}
	lastAv, ok := stream.LastAvailable()
	if !ok {
		return out
	}
	cur := stream.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			return out
		}
		sym, bar, isBar := marketBarOf(cf.Value())
		if !isBar {
			continue
		}
		if prev, seen := out[sym]; !seen || !bar.Date.Before(prev.date) {
			out[sym] = terminalBar{date: bar.Date, market: bar.Market}
		}
	}
}

func isMarketSession(d timeline.Date, market instrument.Market) bool {
	if market == instrument.MarketUS {
		return instrument.IsNYSETradingDay(d)
	}
	return instrument.IsKRXTradingDay(d)
}

func sessionsAfterUpTo(last terminalBar, to timeline.Date, limit int) int {
	n := 0
	for d := last.date.AddDays(1); !d.After(to) && n <= limit; d = d.AddDays(1) {
		if isMarketSession(d, last.market) {
			n++
		}
	}
	return n
}

func heldTerminalSymbols(res *engine.RunResult) []string {
	held := make([]string, 0, len(res.FinalLedger.Positions)+len(res.FinalLedger.ShortPositions))
	for sym, pos := range res.FinalLedger.Positions {
		if pos == nil || pos.Qty.IsZero() {
			continue
		}
		mark, hasMark := res.Marks[sym]
		if hasMark && res.ZeroBasisEntitlements[sym] && pos.CostBasisTicks == 0 && mark.IsZero() {
			continue
		}
		held = append(held, sym)
	}
	for sym, sp := range res.FinalLedger.ShortPositions {
		if sp != nil && !sp.Qty.IsZero() {
			held = append(held, sym)
		}
	}
	sort.Strings(held)
	return held
}

func firstStaleTerminalMark(res *engine.RunResult, lastBars map[string]terminalBar) string {
	if res == nil || res.FinalLedger == nil || len(res.EquityCurve) == 0 {
		return ""
	}
	runEnd := res.EquityCurve[len(res.EquityCurve)-1].Date
	limit := engine.MaxMissingBarSessions
	for _, sym := range heldTerminalSymbols(res) {
		last, ok := lastBars[sym]
		if !ok {
			return fmt.Sprintf("symbol=%s has no bar in the judged window (run_end=%s)", sym, runEnd.ISO())
		}
		if n := sessionsAfterUpTo(last, runEnd, limit); n > limit {
			return fmt.Sprintf("symbol=%s last_bar=%s run_end=%s sessions_since_last_bar>%d", sym, last.date.ISO(), runEnd.ISO(), limit)
		}
	}
	return ""
}

func judgeRealFillsAndFreshMarks(res *engine.RunResult, lastBars map[string]terminalBar) Proposition {
	prop := judgeAccountingAndFills(res)
	if !prop.Passed {
		return prop
	}
	if stale := firstStaleTerminalMark(res, lastBars); stale != "" {
		prop.Passed = false
		prop.Summary = "stale terminal mark on open position"
		prop.Counterexample = stale
	}
	return prop
}

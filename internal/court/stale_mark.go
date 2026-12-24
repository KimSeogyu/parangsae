package court

import (
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const staleTerminalMarkSummary = "stale terminal mark on open position"

type terminalBar struct {
	date   timeline.Date
	market instrument.Market
}

type rightsGrant struct {
	underlying string
	date       timeline.Date
}

type terminalWindow struct {
	bars   map[string]terminalBar
	grants map[string]rightsGrant
}

func (w terminalWindow) observeBar(sym string, bar pit.MarketBar) {
	w.observeMarketDate(sym, bar.Date, bar.Market)
}

func (w terminalWindow) observeMarketDate(sym string, date timeline.Date, market instrument.Market) {
	if sym == "" || date.IsZero() {
		return
	}
	if prev, seen := w.bars[sym]; !seen || !date.Before(prev.date) {
		w.bars[sym] = terminalBar{date: date, market: market}
	}
}

type bookWindowSample struct {
	sym    string
	date   timeline.Date
	market instrument.Market
	ok     bool
}

func bookWindowSampleOf(f timeline.Fact) bookWindowSample {
	if f.Kind != timeline.FactTradeTick && f.Kind != timeline.FactQuoteL1 && f.Kind != timeline.FactOrderBookL2 {
		return bookWindowSample{}
	}
	d, ok, _ := engine.FactPayloadDateAndMarket(f)
	if !ok {
		return bookWindowSample{}
	}
	sym, mkt := bookSymbolAndMarket(f)
	return bookWindowSample{sym: sym, date: d, market: mkt, ok: sym != ""}
}

func bookSymbolAndMarket(f timeline.Fact) (string, instrument.Market) {
	sym := f.Symbol
	var mkt instrument.Market
	switch p := f.Payload.(type) {
	case pit.TradeTick:
		sym, mkt = firstNonEmptyStr(p.Symbol, sym), p.Market
	case *pit.TradeTick:
		if p != nil {
			sym, mkt = firstNonEmptyStr(p.Symbol, sym), p.Market
		}
	case pit.QuoteL1:
		sym, mkt = firstNonEmptyStr(p.Symbol, sym), p.Market
	case *pit.QuoteL1:
		if p != nil {
			sym, mkt = firstNonEmptyStr(p.Symbol, sym), p.Market
		}
	case pit.OrderBookL2:
		sym, mkt = firstNonEmptyStr(p.Symbol, sym), p.Market
	case *pit.OrderBookL2:
		if p != nil {
			sym, mkt = firstNonEmptyStr(p.Symbol, sym), p.Market
		}
	}
	return sym, mkt
}

func firstNonEmptyStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (w terminalWindow) observeCorpAction(act ledger.CorpAction) {
	switch act.Kind {
	case ledger.CorpRightsEntitlement:
		if _, open := w.grants[act.EntitlementSymbol]; !open {
			w.grants[act.EntitlementSymbol] = rightsGrant{underlying: act.Symbol, date: act.Date}
		}
	case ledger.CorpRightsExercise:
		delete(w.grants, act.EntitlementSymbol)
	}
}

func corpActionOf(f timeline.Fact) (ledger.CorpAction, bool) {
	switch p := f.Payload.(type) {
	case ledger.CorpAction:
		return p, true
	case *ledger.CorpAction:
		if p != nil {
			return *p, true
		}
	}
	return ledger.CorpAction{}, false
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

func terminalWindowOf(stream *timeline.Stream) terminalWindow {
	out := terminalWindow{bars: make(map[string]terminalBar), grants: make(map[string]rightsGrant)}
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
		f := cf.Value()
		if sym, bar, isBar := marketBarOf(f); isBar {
			out.observeBar(sym, bar)
			continue
		}
		if b := bookWindowSampleOf(f); b.ok {
			out.observeMarketDate(b.sym, b.date, b.market)
			continue
		}
		if act, isAction := corpActionOf(f); isAction {
			out.observeCorpAction(act)
		}
	}
}

func isMarketSession(d timeline.Date, market instrument.Market) bool {
	switch market {
	case instrument.MarketUS:
		return instrument.IsNYSETradingDay(d)
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return true
	default:
		return instrument.IsKRXTradingDay(d)
	}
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

func olderThanMarkLimit(from terminalBar, runEnd timeline.Date) bool {
	return sessionsAfterUpTo(from, runEnd, engine.MaxMissingBarSessions) > engine.MaxMissingBarSessions
}

func oldestLotDate(pos *ledger.Position, untracked timeline.Date) timeline.Date {
	if pos == nil || len(pos.Lots) == 0 {
		return untracked
	}
	oldest := pos.Lots[0].AcquiredDate
	for _, lot := range pos.Lots[1:] {
		if lot.AcquiredDate.Before(oldest) {
			oldest = lot.AcquiredDate
		}
	}
	return oldest
}

func (w terminalWindow) lastMark(res *engine.RunResult, sym string) (terminalBar, bool) {
	last, seen := w.bars[sym]
	date, marked := res.MarkDates[sym]
	return terminalBar{date: date, market: last.market}, seen && marked
}

func (w terminalWindow) staleMark(res *engine.RunResult, sym string, runEnd timeline.Date) (string, string) {
	limit := engine.MaxMissingBarSessions
	last, hasMark := w.lastMark(res, sym)
	if hasMark {
		if olderThanMarkLimit(last, runEnd) {
			return staleTerminalMarkSummary, fmt.Sprintf("symbol=%s last_bar=%s run_end=%s sessions_since_last_bar>%d", sym, last.date.ISO(), runEnd.ISO(), limit)
		}
		return "", ""
	}
	grant, isRight := w.grants[sym]
	under, hasUnder := w.lastMark(res, grant.underlying)
	if !isRight || !hasUnder {
		return staleTerminalMarkSummary, fmt.Sprintf("symbol=%s has no bar in the judged window (run_end=%s)", sym, runEnd.ISO())
	}
	if olderThanMarkLimit(under, runEnd) {
		return staleTerminalMarkSummary, fmt.Sprintf("symbol=%s underlying=%s last_bar=%s run_end=%s sessions_since_last_bar>%d", sym, grant.underlying, under.date.ISO(), runEnd.ISO(), limit)
	}
	granted := oldestLotDate(res.FinalLedger.Positions[sym], grant.date)
	if olderThanMarkLimit(terminalBar{date: granted, market: under.market}, runEnd) {
		return "entitlement held without an expiry or exercise record", fmt.Sprintf("symbol=%s underlying=%s granted=%s run_end=%s sessions_since_grant>%d", sym, grant.underlying, granted.ISO(), runEnd.ISO(), limit)
	}
	return "", ""
}

func firstStaleTerminalMark(res *engine.RunResult, win terminalWindow) (string, string) {
	if res == nil || res.FinalLedger == nil || len(res.EquityCurve) == 0 {
		return "", ""
	}
	runEnd := res.EquityCurve[len(res.EquityCurve)-1].Date
	for _, sym := range heldTerminalSymbols(res) {
		if summary, ce := win.staleMark(res, sym, runEnd); summary != "" {
			return summary, ce
		}
	}
	return "", ""
}

func judgeRealFillsAndFreshMarks(res *engine.RunResult, win terminalWindow) Proposition {
	prop := judgeAccountingAndFills(res)
	if !prop.Passed {
		return prop
	}
	if summary, ce := firstStaleTerminalMark(res, win); summary != "" {
		prop.Passed = false
		prop.Summary = summary
		prop.Counterexample = ce
	}
	return prop
}

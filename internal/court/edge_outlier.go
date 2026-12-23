package court

import (
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type tradeAgg struct {
	totalTradePnL int64
	top1Ticks     int64
	top1Date      timeline.Date
	symbolCount   int
}

func isEarlierDate(cand, cur timeline.Date) bool {
	return !cand.IsZero() && (cur.IsZero() || cand.Before(cur))
}

func aggregateTradePnLs(trades []engine.TradePnL) (tradeAgg, holdoutPrecheck) {
	var maxEp int64
	var maxEpDate timeline.Date
	var total int64
	bySymbol := make(map[string]int64, len(trades))
	symFirstDate := make(map[string]timeline.Date, len(trades))
	for _, ep := range trades {
		var err error
		total, err = fixed.CheckedAdd(total, ep.NetPnL.Ticks())
		if err != nil {
			return tradeAgg{}, holdoutPrecheck{
				summary:        "trade PnL aggregation overflow",
				counterexample: fmt.Sprintf("trade PnL sum overflow: %v", err),
			}
		}
		if ep.NetPnL.Ticks() > maxEp || (ep.NetPnL.Ticks() == maxEp && isEarlierDate(ep.EntryDate, maxEpDate)) {
			maxEp = ep.NetPnL.Ticks()
			maxEpDate = ep.EntryDate
		}
		sum, err := fixed.CheckedAdd(bySymbol[ep.Symbol], ep.NetPnL.Ticks())
		if err != nil {
			return tradeAgg{}, holdoutPrecheck{
				summary:        "symbol PnL aggregation overflow",
				counterexample: fmt.Sprintf("symbol=%s overflow: %v", ep.Symbol, err),
			}
		}
		bySymbol[ep.Symbol] = sum
		if prevD, ok := symFirstDate[ep.Symbol]; !ok || isEarlierDate(ep.EntryDate, prevD) {
			symFirstDate[ep.Symbol] = ep.EntryDate
		}
	}
	maxSym, maxSymDate := maxSymbolPnL(bySymbol, symFirstDate)
	top1Ticks, top1Date := pickTop1(maxEp, maxEpDate, maxSym, maxSymDate)
	return tradeAgg{totalTradePnL: total, top1Ticks: top1Ticks, top1Date: top1Date, symbolCount: len(bySymbol)}, holdoutPrecheck{}
}

func maxSymbolPnL(bySymbol map[string]int64, symFirstDate map[string]timeline.Date) (int64, timeline.Date) {
	syms := make([]string, 0, len(bySymbol))
	for sym := range bySymbol {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	var maxSum int64
	var maxDate timeline.Date
	for _, sym := range syms {
		sum := bySymbol[sym]
		d := symFirstDate[sym]
		if sum > maxSum || (sum == maxSum && isEarlierDate(d, maxDate)) {
			maxSum = sum
			maxDate = d
		}
	}
	return maxSum, maxDate
}

func pickTop1(epTicks int64, epDate timeline.Date, symTicks int64, symDate timeline.Date) (int64, timeline.Date) {
	if symTicks > epTicks {
		return symTicks, symDate
	}
	if symTicks == epTicks && isEarlierDate(symDate, epDate) {
		return epTicks, symDate
	}
	return epTicks, epDate
}

func checkDropTop1Outlier(cfg engine.RunConfig, baseRes *engine.RunResult, netExcess int64) (int64, holdoutPrecheck) {
	agg, fail := aggregateTradePnLs(baseRes.TradePnLs)
	if fail.summary != "" {
		return 0, fail
	}
	remainingTradePnL, err := fixed.CheckedSub(agg.totalTradePnL, agg.top1Ticks)
	if err != nil {
		return 0, holdoutPrecheck{
			summary:        "drop-top-1 trade PnL overflow",
			counterexample: fmt.Sprintf("drop-top-1 trade PnL overflow: %v", err),
		}
	}
	top1MaxInterest := computeWindfallMaxInterest(agg.top1Ticks, cfg.IdleCashRateBps, agg.top1Date, baseRes.EquityCurve)
	top1WithInterest, err := fixed.CheckedAdd(agg.top1Ticks, top1MaxInterest)
	if err != nil {
		return 0, holdoutPrecheck{
			summary:        "drop-top-1 interest aggregation overflow",
			counterexample: fmt.Sprintf("drop-top-1 interest overflow: %v", err),
		}
	}
	remainingExcess, err := fixed.CheckedSub(netExcess, top1WithInterest)
	if err != nil {
		return 0, holdoutPrecheck{
			summary:        "drop-top-1 excess overflow",
			counterexample: fmt.Sprintf("drop-top-1 excess overflow: %v", err),
		}
	}
	if len(baseRes.TradePnLs) < 2 || remainingTradePnL <= 0 || remainingExcess <= 0 {
		return 0, holdoutPrecheck{
			summary: "edge depends on single top-1 outlier episode",
			counterexample: fmt.Sprintf("episodes=%d symbols=%d excess=%s top1=%s top1_int=%s rem_trade_pnl=%s remaining=%s",
				len(baseRes.TradePnLs), agg.symbolCount, fixed.FormatDecimal(netExcess), fixed.FormatDecimal(agg.top1Ticks),
				fixed.FormatDecimal(top1MaxInterest), fixed.FormatDecimal(remainingTradePnL), fixed.FormatDecimal(remainingExcess)),
		}
	}
	return remainingExcess, holdoutPrecheck{}
}

package report

import (
	"fmt"
	"math"
	"sort"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/fixed"
	intengine "github.com/KimSeogyu/parangsae/internal/engine"
)

type top1Attribution struct {
	EpisodeSymbol string
	EpisodeDates  string
	EpisodePnL    string
	BestSymbol    string
	BestSymbolPnL string
	TotalTradePnL string
	Top1SharePct  string
	ExTop1PnL     string
}

type propositionView struct {
	Index          int
	Name           string
	Passed         bool
	Summary        string
	Counterexample string
}

func computeTop1Attribution(res *intengine.RunResult) (top1Attribution, bool) {
	if res == nil || len(res.TradePnLs) == 0 {
		return top1Attribution{}, false
	}
	var totalTicks int64
	bestEp := res.TradePnLs[0]
	bySymbol := make(map[string]int64)
	for _, ep := range res.TradePnLs {
		totalTicks += ep.NetPnL.Ticks()
		bySymbol[ep.Symbol] += ep.NetPnL.Ticks()
		if ep.NetPnL.Ticks() > bestEp.NetPnL.Ticks() {
			bestEp = ep
		}
	}
	bestSym, bestSymTicks := maxSymbolAttribution(bySymbol)
	top1Ticks := max(bestEp.NetPnL.Ticks(), bestSymTicks)
	share := 0.0
	if totalTicks != 0 {
		share = (ticksToFloat(top1Ticks) / math.Abs(ticksToFloat(totalTicks))) * 100.0
	}
	return top1Attribution{
		EpisodeSymbol: bestEp.Symbol,
		EpisodeDates:  bestEp.EntryDate.ISO() + " -> " + bestEp.ExitDate.ISO(),
		EpisodePnL:    formatSignedCurrency(bestEp.NetPnL.Ticks()),
		BestSymbol:    bestSym,
		BestSymbolPnL: formatSignedCurrency(bestSymTicks),
		TotalTradePnL: formatSignedCurrency(totalTicks),
		Top1SharePct:  fmt.Sprintf("%.1f%%", share),
		ExTop1PnL:     formatSignedCurrency(totalTicks - top1Ticks),
	}, true
}

func maxSymbolAttribution(bySymbol map[string]int64) (string, int64) {
	syms := make([]string, 0, len(bySymbol))
	for s := range bySymbol {
		syms = append(syms, s)
	}
	sort.Strings(syms)
	bestSym := ""
	var bestVal int64
	for i, s := range syms {
		if i == 0 || bySymbol[s] > bestVal {
			bestSym = s
			bestVal = bySymbol[s]
		}
	}
	return bestSym, bestVal
}

func buildPropositionViews(props [4]court.Proposition) []propositionView {
	out := make([]propositionView, 4)
	for i, p := range props {
		out[i] = propositionView{
			Index:          p.Index,
			Name:           p.Name,
			Passed:         p.Passed,
			Summary:        p.Summary,
			Counterexample: p.Counterexample,
		}
	}
	return out
}

func ticksToFloat(ticks int64) float64 {
	return float64(ticks) / float64(fixed.Scale)
}

func formatCurrency(ticks int64) string {
	return fmt.Sprintf("%.2f", ticksToFloat(ticks))
}

func formatSignedCurrency(ticks int64) string {
	return fmt.Sprintf("%+.2f", ticksToFloat(ticks))
}

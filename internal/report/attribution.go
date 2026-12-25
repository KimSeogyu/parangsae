package report

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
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
	ID             string
	Passed         bool
	Summary        string
	Counterexample string
}

type attrAgg struct {
	totalEx   fixed.Int128
	bestSym   string
	bestSymEx fixed.Int128
	bestEpSym string
	bestEpEx  fixed.Int128
}

func sumFour128(a, b, c, d fixed.Int128) fixed.Int128 {
	s1, _ := a.Add(b)
	s2, _ := s1.Add(c)
	s3, _ := s2.Add(d)
	return s3
}

func computeTop1Attribution(byCode map[string]runtime.UnderlyingPnL) (top1Attribution, bool) {
	codes := nonFXCodes(byCode)
	if len(codes) == 0 {
		return top1Attribution{}, false
	}
	agg := aggregateAttr(codes, byCode)
	top1 := agg.bestEpEx
	if agg.bestSymEx.Cmp(top1) > 0 {
		top1 = agg.bestSymEx
	}
	exTop1, _ := agg.totalEx.Sub(top1)
	totalF := int128ToFloat(agg.totalEx)
	share := 0.0
	if totalF != 0 {
		share = (int128ToFloat(top1) / math.Abs(totalF)) * 100.0
	}
	return top1Attribution{
		EpisodeSymbol: agg.bestEpSym,
		EpisodeDates:  "max episode",
		EpisodePnL:    formatSignedFloat(int128ToFloat(agg.bestEpEx)),
		BestSymbol:    agg.bestSym,
		BestSymbolPnL: formatSignedFloat(int128ToFloat(agg.bestSymEx)),
		TotalTradePnL: formatSignedFloat(totalF),
		Top1SharePct:  fmt.Sprintf("%.1f%%", share),
		ExTop1PnL:     formatSignedFloat(int128ToFloat(exTop1)),
	}, true
}

func nonFXCodes(byCode map[string]runtime.UnderlyingPnL) []string {
	if len(byCode) == 0 {
		return nil
	}
	codes := make([]string, 0, len(byCode))
	for c := range byCode {
		if !strings.HasPrefix(c, "FX:") {
			codes = append(codes, c)
		}
	}
	sort.Strings(codes)
	return codes
}

func aggregateAttr(codes []string, byCode map[string]runtime.UnderlyingPnL) attrAgg {
	var agg attrAgg
	for i, code := range codes {
		u := byCode[code]
		underEx := sumFour128(u.RealizedNetPnL, u.FundingAndDiv, u.EndOpenMTMPnL, u.NetCashFlowRFInt)
		epEx, _ := u.MaxEpisodePnL.Add(u.MaxEpisodeNetCashFlowRFInt)
		agg.totalEx, _ = agg.totalEx.Add(underEx)
		if i == 0 || underEx.Cmp(agg.bestSymEx) > 0 {
			agg.bestSym = code
			agg.bestSymEx = underEx
		}
		if i == 0 || epEx.Cmp(agg.bestEpEx) > 0 {
			agg.bestEpSym = code
			agg.bestEpEx = epEx
		}
	}
	return agg
}

func buildPropositionViews(props []forward.PropositionSummary) []propositionView {
	out := make([]propositionView, len(props))
	for i, p := range props {
		out[i] = propositionView{
			ID:             p.ID,
			Passed:         p.Passed,
			Summary:        p.Summary,
			Counterexample: p.Counterexample,
		}
	}
	return out
}

func int128ToFloat(v fixed.Int128) float64 {
	if v.IsZero() {
		return 0
	}
	f, _ := v.BigInt().Float64()
	return f / float64(fixed.Scale)
}

func parseInt128Float(raw string) float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	if v, err := fixed.ParseInt128(s); err == nil {
		return int128ToFloat(v)
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func parseStatFloat(raw string) float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func formatCurrencyFloat(v float64) string {
	return fmt.Sprintf("%.2f", v)
}

func formatSignedFloat(v float64) string {
	return fmt.Sprintf("%+.2f", v)
}

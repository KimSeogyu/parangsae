package court

import (
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
)

type outlierSummary struct {
	nonFXCount       int
	totalExcess      fixed.Int128
	top1             fixed.Int128
	remainingUnder   fixed.Int128
	remainingExcess  fixed.Int128
	top1Code         string
	hasOverflow      bool
	overflowDescribe string
}

func sumFour(a, b, c, d fixed.Int128) (fixed.Int128, error) {
	s1, err := a.Add(b)
	if err != nil {
		return fixed.Int128{}, err
	}
	s2, err := s1.Add(c)
	if err != nil {
		return fixed.Int128{}, err
	}
	return s2.Add(d)
}

func accumulateUnderlyingCode(out *outlierSummary, code string, u runtime.UnderlyingPnL) bool {
	if !strings.HasPrefix(code, "FX:") {
		out.nonFXCount++
	}
	underEx, err := sumFour(u.RealizedNetPnL, u.FundingAndDiv, u.EndOpenMTMPnL, u.NetCashFlowRFInt)
	if err != nil {
		out.hasOverflow = true
		out.overflowDescribe = fmt.Sprintf("underlying=%s excess overflow: %v", code, err)
		return false
	}
	epEx, err := u.MaxEpisodePnL.Add(u.MaxEpisodeNetCashFlowRFInt)
	if err != nil {
		out.hasOverflow = true
		out.overflowDescribe = fmt.Sprintf("underlying=%s episode overflow: %v", code, err)
		return false
	}
	out.totalExcess, err = out.totalExcess.Add(underEx)
	if err != nil {
		out.hasOverflow = true
		out.overflowDescribe = fmt.Sprintf("total underlying excess overflow: %v", err)
		return false
	}
	cand := underEx
	if epEx.Cmp(cand) > 0 {
		cand = epEx
	}
	if cand.Cmp(out.top1) > 0 {
		out.top1 = cand
		out.top1Code = code
	}
	return true
}

func aggregateUnderlyingOutliers(byCode map[string]runtime.UnderlyingPnL, netExcess fixed.Int128) outlierSummary {
	codes := make([]string, 0, len(byCode))
	for c := range byCode {
		codes = append(codes, c)
	}
	sort.Strings(codes)

	var out outlierSummary
	for _, code := range codes {
		if !accumulateUnderlyingCode(&out, code, byCode[code]) {
			return out
		}
	}
	var err error
	out.remainingUnder, err = out.totalExcess.Sub(out.top1)
	if err != nil {
		out.hasOverflow = true
		out.overflowDescribe = fmt.Sprintf("remaining underlying excess overflow: %v", err)
		return out
	}
	out.remainingExcess, err = netExcess.Sub(out.top1)
	if err != nil {
		out.hasOverflow = true
		out.overflowDescribe = fmt.Sprintf("remaining net excess overflow: %v", err)
		return out
	}
	return out
}

func checkDropTop1Outlier(res runtime.RunResult, netExcess fixed.Int128) (fixed.Int128, holdoutPrecheck) {
	agg := aggregateUnderlyingOutliers(res.UnderlyingPnL, netExcess)
	if agg.hasOverflow {
		return fixed.Int128{}, holdoutPrecheck{
			summary:        "drop-top-1 PnL aggregation overflow",
			counterexample: agg.overflowDescribe,
		}
	}
	if agg.nonFXCount < 2 || agg.remainingUnder.Sign() <= 0 || agg.remainingExcess.Sign() <= 0 {
		return fixed.Int128{}, holdoutPrecheck{
			summary: "edge depends on single top-1 outlier underlying",
			counterexample: fmt.Sprintf("non_fx_underlyings=%d excess=%s top1=%s(%s) rem_underlying=%s remaining=%s",
				agg.nonFXCount, netExcess.String(), agg.top1.String(), agg.top1Code,
				agg.remainingUnder.String(), agg.remainingExcess.String()),
		}
	}
	return agg.remainingExcess, holdoutPrecheck{}
}

package court

import (
	"encoding/json"
	"fmt"
	"math"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const tradingDaysPerYear = 252

type dailyEquity struct {
	Date        string `json:"date"`
	EquityTicks int64  `json:"equity_ticks"`
}

type realizedRisk struct {
	FirstFillDate    string  `json:"first_fill_date"`
	AnnualVolatility float64 `json:"annual_volatility"`
	MaxDrawdown      float64 `json:"max_drawdown"`
}

type devReport struct {
	Status            Status        `json:"status"`
	StrategyName      string        `json:"strategy_name"`
	HypothesisID      string        `json:"hypothesis_id"`
	PreregSHA256      string        `json:"prereg_sha256"`
	Provenance        Provenance    `json:"provenance"`
	CumulativeTrialsM int           `json:"cumulative_trials_m"`
	FamilyTrials      int           `json:"family_trials"`
	FamilyDSR         float64       `json:"family_dsr"`
	RealizedRisk      *realizedRisk `json:"realized_risk"`
	DailyEquity       []dailyEquity `json:"daily_equity"`
}

func sessionCloseEquity(curve []engine.EquityPoint) []engine.EquityPoint {
	out := make([]engine.EquityPoint, 0, len(curve))
	for _, pt := range curve {
		if n := len(out); n > 0 && out[n-1].Date == pt.Date {
			out[n-1] = pt
			continue
		}
		out = append(out, pt)
	}
	return out
}

func realizedRiskOf(fills []ledger.FillEvent, closes []engine.EquityPoint) (*realizedRisk, error) {
	if len(fills) == 0 {
		return nil, nil
	}
	firstFill := fills[0].Date
	start := 0
	for start+1 < len(closes) && closes[start+1].Date.Before(firstFill) {
		start++
	}
	window := closes[start:]
	dates := make([]timeline.Date, len(window))
	ticks := make([]int64, len(window))
	equity := make([]float64, len(window))
	for i, pt := range window {
		dates[i], ticks[i] = pt.Date, pt.Equity.Ticks()
		equity[i] = float64(pt.Equity.Ticks()) / float64(fixed.Scale)
	}
	returns, _ := eval.DailyExcessReturns(dates, ticks, fixed.NewBps(0))
	if len(returns) < 2 {
		return nil, nil
	}
	mdd, err := eval.MaxDrawdown(equity)
	if err != nil {
		return nil, err
	}
	return &realizedRisk{
		FirstFillDate:    firstFill.ISO(),
		AnnualVolatility: eval.SampleStd(returns) * math.Sqrt(tradingDaysPerYear),
		MaxDrawdown:      mdd,
	}, nil
}

func MarshalDevReportJSON(v Verdict, familyTrials int) ([]byte, error) {
	if v.devRun == nil {
		return nil, ErrMissingDevRun
	}
	if familyTrials < 1 {
		return nil, fmt.Errorf("%w: %d", ErrInvalidFamilyTrials, familyTrials)
	}
	trials := max(familyTrials, v.CumulativeTrialsM)
	closes := sessionCloseEquity(v.devRun.EquityCurve)
	risk, err := realizedRiskOf(v.devRun.Fills, closes)
	if err != nil {
		return nil, err
	}
	report := devReport{
		Status:            v.Status,
		StrategyName:      v.StrategyName,
		HypothesisID:      v.HypothesisID,
		PreregSHA256:      v.PreregSHA256,
		Provenance:        v.Provenance,
		CumulativeTrialsM: v.CumulativeTrialsM,
		FamilyTrials:      trials,
		FamilyDSR:         buildAppendix(*v.devRun, fixed.NewBps(v.Provenance.Config.IdleCashRateBps), trials).DSR,
		RealizedRisk:      risk,
		DailyEquity:       make([]dailyEquity, len(closes)),
	}
	for i, pt := range closes {
		report.DailyEquity[i] = dailyEquity{Date: pt.Date.ISO(), EquityTicks: pt.Equity.Ticks()}
	}
	return json.MarshalIndent(report, "", "  ")
}

package court

import (
	"encoding/json"
	"fmt"
	"math"

	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type DevReportRisk struct {
	FirstFillDate    string `json:"first_fill_date"`
	AnnualVolatility string `json:"annual_volatility"`
	MaxDrawdown      string `json:"max_drawdown"`
}

type DevReportPoint struct {
	AvailUs     int64  `json:"avail_us"`
	Equity      string `json:"equity"`
	RFBenchmark string `json:"rf_benchmark"`
}

type DevReportV2 struct {
	SchemaVersion       int              `json:"schema_version"`
	Status              string           `json:"status"`
	StrategyID          string           `json:"strategy_id"`
	HypothesisID        string           `json:"hypothesis_id"`
	AssetClass          spec.AssetClass  `json:"asset_class"`
	ReportingCurrency   spec.AssetID     `json:"reporting_currency"`
	FinalEquity         string           `json:"final_equity"`
	NetExcess           string           `json:"net_excess"`
	RFEnd               string           `json:"rf_end"`
	FamilyTrials        int              `json:"family_trials"`
	FamilyDSR           string           `json:"family_dsr"`
	RealizedRisk        *DevReportRisk   `json:"realized_risk"`
	EquityCurve         []DevReportPoint `json:"equity_curve"`
	CourtCodeVersion    string           `json:"court_code_version"`
	StrategyCodeSHA256  string           `json:"strategy_code_sha256"`
	AssetSpecCodeSHA256 string           `json:"asset_spec_code_sha256"`
	DevManifestSHA256   string           `json:"dev_manifest_sha256"`
}

func firstFillStartIdx(curve []timeline.EquityPoint, cal spec.Calendar, interval spec.ReturnInterval, firstFillUs int64) (int, timeline.Date) {
	firstDate := cal.TradingDateAt(firstFillUs)
	start := 0
	for start+1 < len(curve) {
		nextPt := curve[start+1]
		if interval == spec.ReturnInterval1H && cal.Is24x7() {
			if nextPt.AvailUs/3_600_000_000 >= firstFillUs/3_600_000_000 {
				break
			}
		} else if !cal.TradingDateAt(nextPt.AvailUs).Before(firstDate) {
			break
		}
		start++
	}
	return start, firstDate
}

func realizedRiskV2(v Verdict, cal spec.Calendar, interval spec.ReturnInterval) (*DevReportRisk, error) {
	if v.FirstFillUs <= 0 || len(v.DevEquityCurve) < 2 {
		return nil, nil
	}
	start, firstDate := firstFillStartIdx(v.DevEquityCurve, cal, interval, v.FirstFillUs)
	window := v.DevEquityCurve[start:]
	ret, err := eval.ReturnsFromCurve(window, interval, cal)
	if err != nil || ret.EffectivePeriods < 2 {
		return nil, nil
	}
	eqF := make([]float64, len(window))
	for i, pt := range window {
		eqF[i] = int128ToFloat(pt.Equity)
	}
	mdd, err := eval.MaxDrawdown(eqF)
	if err != nil {
		return nil, err
	}
	annVol := eval.SampleStd(ret.RawValues) * math.Sqrt(ret.PeriodsPerYear)
	volStr, err := eval.FormatStatFloat(annVol)
	if err != nil {
		return nil, err
	}
	mddStr, err := eval.FormatStatFloat(mdd)
	if err != nil {
		return nil, err
	}
	return &DevReportRisk{
		FirstFillDate:    firstDate.ISO(),
		AnnualVolatility: volStr,
		MaxDrawdown:      mddStr,
	}, nil
}

func computeFamilyDSRString(v Verdict, cal spec.Calendar, trials int) (string, error) {
	if v.Receipt.Payload.Metrics.FillCount == 0 {
		return "0", nil
	}
	ret, err := eval.ReturnsFromCurve(v.DevEquityCurve, v.Receipt.Payload.EvalReturnInterval, cal)
	if err != nil {
		return "0", nil
	}
	res, err := eval.ComputeHACDSR(ret, trials, v.AssetClassAnnualSRVar, v.AssetClassSRSampleCount)
	if err != nil {
		return "0", nil
	}
	return eval.FormatStatFloat(res.DSR)
}

func MarshalDevReportJSON(v Verdict, familyTrials int) ([]byte, error) {
	if v.Receipt == nil {
		return nil, ErrMissingReceipt
	}
	if familyTrials < 1 {
		return nil, fmt.Errorf("%w: %d", ErrInvalidFamilyTrials, familyTrials)
	}
	p := v.Receipt.Payload
	cal, err := assetClassCalendar(p.AssetClass)
	if err != nil {
		return nil, err
	}
	trials := max(familyTrials, p.CumulativeTrialsM)
	famDSR, err := computeFamilyDSRString(v, cal, trials)
	if err != nil {
		return nil, err
	}
	risk, err := realizedRiskV2(v, cal, p.EvalReturnInterval)
	if err != nil {
		return nil, err
	}
	pts := make([]DevReportPoint, len(v.DevEquityCurve))
	for i, pt := range v.DevEquityCurve {
		pts[i] = DevReportPoint{
			AvailUs:     pt.AvailUs,
			Equity:      pt.Equity.String(),
			RFBenchmark: pt.RFBenchmark.String(),
		}
	}
	rep := DevReportV2{
		SchemaVersion:       2,
		Status:              v.Status,
		StrategyID:          p.StrategyID,
		HypothesisID:        p.HypothesisID,
		AssetClass:          p.AssetClass,
		ReportingCurrency:   p.ReportingCurrency,
		FinalEquity:         p.Metrics.FinalEquity,
		NetExcess:           p.Metrics.NetExcess,
		RFEnd:               p.Metrics.RFEnd,
		FamilyTrials:        trials,
		FamilyDSR:           famDSR,
		RealizedRisk:        risk,
		EquityCurve:         pts,
		CourtCodeVersion:    p.CourtCodeVersion,
		StrategyCodeSHA256:  p.StrategyCodeSHA256,
		AssetSpecCodeSHA256: p.AssetSpecCodeSHA256,
		DevManifestSHA256:   p.DevManifestSHA256,
	}
	return json.MarshalIndent(rep, "", "  ")
}

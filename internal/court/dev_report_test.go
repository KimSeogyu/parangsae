package court

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func devReportOf(t *testing.T, v Verdict, familyTrials int) DevReportV2 {
	t.Helper()
	raw, err := MarshalDevReportJSON(v, familyTrials)
	if err != nil {
		t.Fatal(err)
	}
	var r DevReportV2
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func devReportVerdict(t *testing.T, fac *testSplitFactFactory, factory func() runtime.Strategy) Verdict {
	t.Helper()
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.HypothesisID = "H_DEV_REPORT"
	req.StrategyFactory = factory
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDevReportMeasuresRiskOnSessionClosesFromTheFirstFillDate(t *testing.T) {
	cal, _ := spec.CalendarByName("KRX")
	us := func(n int) int64 { return cal.SessionCloseMicros(timeline.MakeDate(2024, time.March, n)) }
	curve := []timeline.EquityPoint{
		{AvailUs: us(4), Equity: mustInt128(50), RFBenchmark: mustInt128(50)},
		{AvailUs: us(5), Equity: mustInt128(100), RFBenchmark: mustInt128(50)},
		{AvailUs: us(6), Equity: mustInt128(99), RFBenchmark: mustInt128(50)},
		{AvailUs: us(7), Equity: mustInt128(110), RFBenchmark: mustInt128(50)},
		{AvailUs: us(8), Equity: mustInt128(88), RFBenchmark: mustInt128(50)},
		{AvailUs: us(11), Equity: mustInt128(99), RFBenchmark: mustInt128(50)},
	}
	v := Verdict{
		Status:         StatusRefuted,
		FirstFillUs:    us(6),
		DevEquityCurve: curve,
		Receipt: &forward.SignedReceiptV2{
			SchemaVersion: 2,
			Payload: forward.ReceiptPayloadV2{
				AssetClass:         spec.AssetKRXEquity,
				ReportingCurrency:  spec.AssetKRW,
				EvalReturnInterval: spec.ReturnInterval1D,
				CumulativeTrialsM:  2,
				Metrics: forward.ReceiptMetrics{
					FinalEquity: "99", NetExcess: "49", RFEnd: "50", FillCount: 2,
				},
			},
		},
	}
	got := devReportOf(t, v, 11)
	if got.SchemaVersion != 2 || len(got.EquityCurve) != len(curve) {
		t.Fatalf("unexpected dev report header/curve: %+v", got)
	}
	if got.RealizedRisk == nil || got.RealizedRisk.FirstFillDate != "2024-03-06" {
		t.Fatalf("realized risk %+v, want first fill date 2024-03-06", got.RealizedRisk)
	}
	mdd, _ := strconv.ParseFloat(got.RealizedRisk.MaxDrawdown, 64)
	if math.Abs(mdd-0.2) > 1e-6 {
		t.Fatalf("max drawdown %.6f, want 0.2", mdd)
	}
	ret, err := eval.ReturnsFromCurve(curve, spec.ReturnInterval1D, cal)
	if err != nil {
		t.Fatal(err)
	}
	dsrRes, err := eval.ComputeHACDSR(ret, 11, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantDSR, _ := eval.FormatStatFloat(dsrRes.DSR)
	if got.FamilyTrials != 11 || got.FamilyDSR != wantDSR {
		t.Fatalf("family DSR %s at %d trials, want %s at 11", got.FamilyDSR, got.FamilyTrials, wantDSR)
	}
}

func TestDevReportFamilyDSRDoesNotDependOnTrialCountOrder(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)

	v := devReportVerdict(t, fac, func() runtime.Strategy { return &multiTradeStrat{} })
	a := devReportOf(t, v, 11)
	if a.FamilyTrials != 11 || a.HypothesisID != "H_DEV_REPORT" || a.DevManifestSHA256 == "" {
		t.Fatalf("unexpected dev report: %+v", a)
	}
	b := devReportOf(t, v, 20)
	fa, _ := strconv.ParseFloat(a.FamilyDSR, 64)
	fb, _ := strconv.ParseFloat(b.FamilyDSR, 64)
	if fb >= fa {
		t.Fatalf("higher family trials should deflate DSR more: 11->%s 20->%s", a.FamilyDSR, b.FamilyDSR)
	}
}

func TestDevReportKeepsMissingRiskAndMissingReceiptApart(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)

	idle := devReportVerdict(t, fac, func() runtime.Strategy { return idleStrategy{} })
	if got := devReportOf(t, idle, 11); got.Status != StatusRefuted || got.RealizedRisk != nil || len(got.EquityCurve) == 0 {
		t.Fatalf("run without fills must have equity curve and nil realized_risk, got %+v", got)
	}
	cal, _ := spec.CalendarByName("KRX")
	first := cal.SessionCloseMicros(timeline.MakeDate(2024, time.March, 28))
	last := cal.SessionCloseMicros(timeline.MakeDate(2024, time.March, 29))
	oneReturn := Verdict{
		Status:         StatusRefuted,
		FirstFillUs:    last,
		DevEquityCurve: []timeline.EquityPoint{{AvailUs: first, Equity: mustInt128(100)}, {AvailUs: last, Equity: mustInt128(90)}},
		Receipt: &forward.SignedReceiptV2{
			SchemaVersion: 2,
			Payload: forward.ReceiptPayloadV2{
				AssetClass: spec.AssetKRXEquity, EvalReturnInterval: spec.ReturnInterval1D,
			},
		},
	}
	if got := devReportOf(t, oneReturn, 11); got.RealizedRisk != nil {
		t.Fatalf("one return has no volatility: %+v", got.RealizedRisk)
	}
	if _, err := MarshalDevReportJSON(Verdict{Status: StatusRefuted}, 11); !errors.Is(err, ErrMissingReceipt) {
		t.Fatalf("verdict without Receipt must return ErrMissingReceipt, got %v", err)
	}
	if _, err := MarshalDevReportJSON(idle, 0); !errors.Is(err, ErrInvalidFamilyTrials) {
		t.Fatalf("familyTrials=0 must return ErrInvalidFamilyTrials, got %v", err)
	}
	_ = strings.TrimSpace("")
}

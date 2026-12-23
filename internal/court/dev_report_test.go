package court

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func devReportOf(t *testing.T, v Verdict, familyTrials int) devReport {
	t.Helper()
	raw, err := MarshalDevReportJSON(v, familyTrials)
	if err != nil {
		t.Fatal(err)
	}
	var r devReport
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func devReportVerdict(t *testing.T, m int, factory func() engine.Strategy) Verdict {
	t.Helper()
	v, err := Judge(TrialRequest{
		HypothesisID:      "H_DEV_REPORT",
		PreregSHA256:      strings.Repeat("a", 64),
		CumulativeTrialsM: m,
		Stream:            buildSyntheticEdgeStream(2024),
		StrategyFactory:   factory,
		Config:            defaultCourtTestConfig(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDevReportMeasuresRiskOnSessionClosesFromTheFirstFillDate(t *testing.T) {
	day := func(n int) timeline.Date { return timeline.MakeDate(2024, time.March, n) }
	run := &engine.RunResult{Fills: []ledger.FillEvent{{Date: day(6), Symbol: "069500"}, {Date: day(8), Symbol: "069500"}}}
	var dates []timeline.Date
	var closes []int64
	for _, pt := range []struct {
		day   int
		won   int64
		close bool
	}{
		{4, 50, true}, {5, 100, true}, {6, 130, false}, {6, 99, true}, {7, 110, true}, {8, 60, false}, {8, 88, true}, {11, 99, true},
	} {
		run.EquityCurve = append(run.EquityCurve, engine.EquityPoint{Date: day(pt.day), Equity: fixed.NewCash(pt.won * fixed.Scale)})
		if pt.close {
			dates, closes = append(dates, day(pt.day)), append(closes, pt.won*fixed.Scale)
		}
	}
	v := Verdict{Status: StatusRefuted, CumulativeTrialsM: 2, devRun: run}
	v.Provenance.Config.IdleCashRateBps = 300
	got := devReportOf(t, v, 11)
	if len(got.DailyEquity) != len(closes) {
		t.Fatalf("daily equity %+v, want one session-close row per date", got.DailyEquity)
	}
	for i, row := range got.DailyEquity {
		if row.Date != dates[i].ISO() || row.EquityTicks != closes[i] {
			t.Fatalf("row %d = %+v, want %s %d", i, row, dates[i].ISO(), closes[i])
		}
	}
	if got.RealizedRisk == nil || got.RealizedRisk.FirstFillDate != "2024-03-06" {
		t.Fatalf("realized risk %+v, want a window opened by the 2024-03-06 fill", got.RealizedRisk)
	}
	if want := 2.3882251661944363; math.Abs(got.RealizedRisk.AnnualVolatility-want) > 1e-9 {
		t.Fatalf("annual volatility %.12f, want %.12f", got.RealizedRisk.AnnualVolatility, want)
	}
	if math.Abs(got.RealizedRisk.MaxDrawdown-0.2) > 1e-12 {
		t.Fatalf("max drawdown %.12f, want 0.2 from the 110 close to the 88 close", got.RealizedRisk.MaxDrawdown)
	}
	excess, _ := eval.DailyExcessReturns(dates, closes, fixed.NewBps(300))
	if want := eval.DSR(excess, 11, 0); got.FamilyTrials != 11 || got.FamilyDSR != want {
		t.Fatalf("family DSR %v at %d trials, want %v at 11", got.FamilyDSR, got.FamilyTrials, want)
	}
}

func TestDevReportFamilyDSRDoesNotDependOnTheRunOrder(t *testing.T) {
	factory := func() engine.Strategy { return &multiTradeStrat{} }
	first, eighth, eleventh := devReportVerdict(t, 1, factory), devReportVerdict(t, 8, factory), devReportVerdict(t, 11, factory)
	if first.Appendix.DSR <= eighth.Appendix.DSR {
		t.Fatalf("scenario too weak: court DSR %.6f at M=1 must exceed %.6f at M=8", first.Appendix.DSR, eighth.Appendix.DSR)
	}
	a, b := devReportOf(t, first, 11), devReportOf(t, eighth, 11)
	if a.FamilyDSR != b.FamilyDSR || a.FamilyDSR != eleventh.Appendix.DSR {
		t.Fatalf("family DSR %.12f as the first run and %.12f as the eighth, want %.12f for both", a.FamilyDSR, b.FamilyDSR, eleventh.Appendix.DSR)
	}
	if a.CumulativeTrialsM != 1 || b.CumulativeTrialsM != 8 || a.Status != StatusUncountedPass || a.HypothesisID != "H_DEV_REPORT" || a.Provenance.StreamSHA256 != first.Provenance.StreamSHA256 {
		t.Fatalf("a report must identify its run: %+v / %+v", a, b)
	}
	late := devReportOf(t, devReportVerdict(t, 12, factory), 11)
	if late.FamilyTrials != 12 || late.FamilyDSR >= a.FamilyDSR {
		t.Fatalf("a log with more trials than the declared family must deflate by the log count, got %d trials DSR %.6f", late.FamilyTrials, late.FamilyDSR)
	}
}

func TestDevReportKeepsMissingRiskAndMissingRunApart(t *testing.T) {
	idle := devReportVerdict(t, 1, func() engine.Strategy {
		return &funcTestStrat{name: "idle", fn: func(*engine.CausalContext) ([]execution.OrderRequest, error) { return nil, nil }}
	})
	if got := devReportOf(t, idle, 11); got.Status != StatusRefuted || got.RealizedRisk != nil || len(got.DailyEquity) == 0 {
		t.Fatalf("a run without fills has an equity curve and no realized risk, got %+v", got)
	}
	first, last := timeline.MakeDate(2024, time.March, 28), timeline.MakeDate(2024, time.March, 29)
	oneReturn := Verdict{Status: StatusRefuted, devRun: &engine.RunResult{
		Fills:       []ledger.FillEvent{{Date: last, Symbol: "069500"}},
		EquityCurve: []engine.EquityPoint{{Date: first, Equity: fixed.NewCash(100)}, {Date: last, Equity: fixed.NewCash(90)}},
	}}
	if got := devReportOf(t, oneReturn, 11); got.RealizedRisk != nil {
		t.Fatalf("one return has no volatility, which must not read as zero risk: %+v", got.RealizedRisk)
	}
	if _, err := MarshalDevReportJSON(Verdict{Status: StatusRefuted}, 11); !errors.Is(err, ErrMissingDevRun) {
		t.Fatalf("a verdict without a dev run must be refused, got %v", err)
	}
	if _, err := MarshalDevReportJSON(idle, 0); !errors.Is(err, ErrInvalidFamilyTrials) {
		t.Fatalf("a family of zero trials must be refused, got %v", err)
	}
}

package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/report"
)

func etfEqualWeightAuditRequest(t *testing.T, stream *timeline.Stream, dataSHA string) court.TrialRequest {
	t.Helper()
	newStrategy, err := resolveStrategyFactory("etf_equal_weight")
	if err != nil {
		t.Fatal(err)
	}
	initCash, err := fixed.CashFromInt(100_000_000)
	if err != nil {
		t.Fatal(err)
	}
	return court.TrialRequest{
		HypothesisID: "compare_etf_equal_weight", DataSHA256: dataSHA, CumulativeTrialsM: 1,
		Stream: stream, StrategyFactory: newStrategy, Track: court.TrackBetaAudit,
		Config: engine.RunConfig{
			Mode: execution.ModeBacktest, InitialCash: initCash, Costs: defaultCostScheduleForMarket(instrument.MarketKRXETF),
			IdleCashRateBps: fixed.NewBps(300), LiquidityPolicy: instrument.DefaultLiquidityPolicy(instrument.MarketKRXETF),
			FillDelayBars: 1, MaxParticipationBps: fixed.NewBps(1000), HoldoutStart: timeline.MakeDate(2025, time.January, 1),
		},
	}
}

func TestCompareRunsEachStrategyOnlyAsOftenAsItsVerdictNeeds(t *testing.T) {
	t.Parallel()
	stream, dataSHA, err := LoadStreamJSONL(buildWave1CETFStreamFile(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	req := etfEqualWeightAuditRequest(t, stream, dataSHA)
	newStrategy := req.StrategyFactory
	strategiesBuilt := 0
	req.StrategyFactory = func() engine.Strategy {
		strategiesBuilt++
		return newStrategy()
	}
	if _, err := court.Judge(req); err != nil {
		t.Fatal(err)
	}
	neededByVerdict := strategiesBuilt
	strategiesBuilt = 0
	cand := makeCompareCandidate("etf_equal_weight", req.StrategyFactory, compareCandidateSpec{stream: stream, dataSHA: dataSHA, runCfg: req.Config})
	out, err := cand.Evaluate(report.CompareContext{Stream: stream, Track: court.TrackBetaAudit})
	if err != nil {
		t.Fatal(err)
	}
	if strategiesBuilt != neededByVerdict {
		t.Errorf("compare ran the strategy %d times, its verdict needs %d", strategiesBuilt, neededByVerdict)
	}
	curve := out.RawResult.EquityCurve
	if len(curve) == 0 || curve[len(curve)-1].Equity.Ticks() != out.Verdict.FinalEquityTicks {
		t.Errorf("the compared curve must end at the judged final equity %d", out.Verdict.FinalEquityTicks)
	}
}

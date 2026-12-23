package main

import (
	"log/slog"
	"os"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/report"
)

func runCourtCLI(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	judged, code := runCourt(args, logger)
	if judged == nil || judged.flags.reportHTMLOut == "" {
		return code
	}
	if err := writeCourtTearsheetHTML(judged.request, judged.verdict, judged.flags.reportHTMLOut); err != nil {
		logger.Error("write report html failed", "err", err)
		return 1
	}
	return code
}

func writeCourtTearsheetHTML(req court.TrialRequest, verdict court.Verdict, reportHTMLPath string) error {
	devStream := engine.FilterDevStream(req.Stream, req.Config.HoldoutStart)
	devCfg := req.Config
	devCfg.SealHoldout()
	devCfg.StopAfterDecision = timeline.DecisionTime{}
	devRes, err := engine.Run(devStream, req.StrategyFactory(), devCfg)
	if err != nil {
		return err
	}
	bench := report.ExtractBenchmarkCurve(devStream, req.BenchmarkSymbol)
	return report.WriteInternalHTMLFile(reportHTMLPath, verdict, devRes, bench)
}

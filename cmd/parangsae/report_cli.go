package main

import (
	"log/slog"
	"os"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/report"
)

func runCourtCLI(args []string) int {
	return runCourtCLIWithEnv(args, courtEnv{})
}

func runCourtCLIWithEnv(args []string, env courtEnv) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if env.registry == nil {
		if reg, err := loadCLIRegistry("spec/markets", false); err == nil {
			env.registry = reg
		}
	}
	judged, code := runCourtWithEnv(args, env, logger)
	if judged == nil {
		return code
	}
	defer judged.close()
	if judged.flags.reportHTMLOut == "" {
		return code
	}
	if err := writeCourtTearsheetHTML(judged.request, judged.verdict, judged.flags.reportHTMLOut); err != nil {
		logger.Error("write report html failed", "err", err)
		return 1
	}
	return code
}

func writeCourtTearsheetHTML(req court.TrialRequest, verdict court.Verdict, reportHTMLPath string) error {
	bench, err := report.ExtractBenchmarkCurve(report.BenchmarkCurveRequest{
		Factory:      req.FactFactory,
		ManifestPath: req.DevManifestPath,
		BenchmarkID:  req.BenchmarkID,
		Interval:     req.EvalReturnInterval,
	})
	if err != nil {
		return err
	}
	return report.WriteInternalHTMLFile(reportHTMLPath, verdict, verdict.DevEquityCurve, bench)
}

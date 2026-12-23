package main

import (
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/report"
)

type reportHTMLParsed struct {
	cleanArgs  []string
	reportPath string
	hasFlag    bool
}

func runCourtCLI(args []string) int {
	parsed, err := extractReportHTMLFlag(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 2
	}
	if !parsed.hasFlag {
		return runCourt(args)
	}
	return runCourtWithReport(parsed.cleanArgs, parsed.reportPath)
}

func extractReportHTMLFlag(args []string) (reportHTMLParsed, error) {
	var clean []string
	var reportPath string
	hasFlag := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			clean = append(clean, args[i:]...)
			break
		}
		if val, ok := trimFlagValue(arg, "--report-html=", "-report-html="); ok {
			reportPath = val
			hasFlag = true
			continue
		}
		if arg == "--report-html" || arg == "-report-html" {
			if i+1 >= len(args) {
				return reportHTMLParsed{}, fmt.Errorf("flag needs an argument: %s", arg)
			}
			i++
			reportPath = args[i]
			hasFlag = true
			continue
		}
		clean = append(clean, arg)
	}
	if hasFlag && strings.TrimSpace(reportPath) == "" {
		return reportHTMLParsed{}, fmt.Errorf("--report-html path must be non-empty")
	}
	return reportHTMLParsed{cleanArgs: clean, reportPath: strings.TrimSpace(reportPath), hasFlag: hasFlag}, nil
}

func trimFlagValue(arg string, prefixes ...string) (string, bool) {
	for _, p := range prefixes {
		if strings.HasPrefix(arg, p) {
			return strings.TrimPrefix(arg, p), true
		}
	}
	return "", false
}

func runCourtWithReport(args []string, reportHTMLPath string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cf, err := parseCourtFlags(args)
	if err != nil {
		return 2
	}
	if !validateCourtFlags(cf, logger) {
		return 2
	}
	trialLog, ok := resolveCourtTrialLog(cf, logger)
	if !ok {
		return 2
	}
	req, code := buildCourtRequest(cf, trialLog, logger)
	if code != 0 {
		return code
	}
	verdict, err := court.Judge(req)
	if err != nil {
		logger.Error("court judge failed", "err", err)
		return 1
	}
	fmt.Print(court.FormatVerdict(verdict))
	if err := writeCourtOutputs(cf, verdict); err != nil {
		logger.Error("write court outputs failed", "err", err)
		return 1
	}
	if err := writeCourtTearsheetHTML(req, verdict, reportHTMLPath); err != nil {
		logger.Error("write report html failed", "err", err)
		return 1
	}
	return courtExitCode(verdict.Status)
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

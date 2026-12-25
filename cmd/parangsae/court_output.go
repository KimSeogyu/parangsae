package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/report"
)

func validDevReportFlags(cf courtFlags) bool {
	if cf.devReportOut == "" {
		return cf.familyTrials == 0
	}
	return cf.familyTrials >= 1
}

var errHoldoutNeedsReceipt = errors.New("--unlock-holdout spends the holdout once, so it needs a --receipt-out that can be written")

func verifyCourtOutputPaths(cf courtFlags, trialLog court.TrialLog) error {
	outputs := []court.FlagPath{
		{Flag: "--receipt-out", Path: cf.receiptOut},
		{Flag: "--dev-report-out", Path: cf.devReportOut},
		{Flag: "--report-html", Path: cf.reportHTMLOut},
	}
	if err := court.VerifyOutputPaths(trialLog, outputs, []court.FlagPath{
		{Flag: "--dev-manifest", Path: cf.devManifest},
		{Flag: "--holdout-manifest", Path: cf.holdoutManifest},
		{Flag: "--prereg", Path: cf.preregPath},
	}); err != nil {
		return err
	}
	if cf.unlockHoldout && strings.TrimSpace(cf.receiptOut) == "" {
		return errHoldoutNeedsReceipt
	}
	for _, out := range outputs {
		if out.Path == "" {
			continue
		}
		if err := report.VerifyWritablePath(out.Path); err != nil {
			return fmt.Errorf("%s cannot be written: %w", out.Flag, err)
		}
	}
	return nil
}

func writeCourtOutputs(cf courtFlags, verdict court.Verdict) error {
	return errors.Join(
		writeCourtOutput("receipt", cf.receiptOut, func() ([]byte, error) { return court.MarshalVerdictJSON(verdict) }),
		writeCourtOutput("dev report", cf.devReportOut, func() ([]byte, error) { return court.MarshalDevReportJSON(verdict, cf.familyTrials) }),
	)
}

func writeCourtOutput(name, path string, marshal func() ([]byte, error)) error {
	if path == "" {
		return nil
	}
	b, err := marshal()
	if err != nil {
		return fmt.Errorf("marshal %s: %w", name, err)
	}
	if err := report.WriteArtifactFile(path, b); err != nil {
		fmt.Printf("%s not saved to %s, its content is:\n%s\n", name, path, b)
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}

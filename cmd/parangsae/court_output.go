package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/forward"
)

func validDevReportFlags(cf courtFlags) bool {
	if cf.devReportOut == "" {
		return cf.familyTrials == 0
	}
	return cf.familyTrials >= 1
}

var errHoldoutNeedsReceipt = errors.New("--unlock-holdout spends the holdout once, so it needs a --receipt-out that can be written")

func verifyCourtOutputPaths(cf courtFlags, trialLog court.TrialLog) error {
	if err := verifyDistinctCourtPaths(cf, trialLog); err != nil || !cf.unlockHoldout {
		return err
	}
	if strings.TrimSpace(cf.receiptOut) == "" {
		return errHoldoutNeedsReceipt
	}
	if err := forward.VerifyWritable(cf.receiptOut); err != nil {
		return fmt.Errorf("%w: %w", errHoldoutNeedsReceipt, err)
	}
	return nil
}

func verifyDistinctCourtPaths(cf courtFlags, trialLog court.TrialLog) error {
	return court.VerifyOutputPaths(trialLog, []court.FlagPath{
		{Flag: "--receipt-out", Path: cf.receiptOut},
		{Flag: "--dev-report-out", Path: cf.devReportOut},
		{Flag: "--report-html", Path: cf.reportHTMLOut},
	}, []court.FlagPath{
		{Flag: "--stream", Path: cf.streamPath},
		{Flag: "--holdout-stream", Path: cf.holdoutPath},
		{Flag: "--prereg", Path: cf.preregPath},
	})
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
	if err := forward.WriteFileAtomic(path, b, 0o600); err != nil {
		fmt.Printf("%s not saved to %s, its content is:\n%s\n", name, path, b)
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}

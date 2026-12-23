package main

import (
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/forward"
)

func validDevReportFlags(cf courtFlags) bool {
	if cf.devReportOut == "" {
		return cf.familyTrials == 0
	}
	return cf.familyTrials >= 1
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
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}

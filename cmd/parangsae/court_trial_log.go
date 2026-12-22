package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
)

const canonicalTrialLogName = "trials.jsonl"

func resolveTrialLogPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if errors.Is(err, os.ErrNotExist) {
		return abs, nil
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(abs)), nil
}

func resolveCourtTrialLog(cf courtFlags, logger *slog.Logger) (string, bool) {
	canonical, err := resolveTrialLogPath(filepath.Join(filepath.Dir(cf.preregPath), canonicalTrialLogName))
	if err != nil {
		logger.Error("resolve canonical trial log failed", "err", err)
		return "", false
	}
	if !cf.trialLogSet {
		return canonical, true
	}
	chosen, err := resolveTrialLogPath(cf.trialLogPath)
	if err != nil {
		logger.Error("resolve --trial-log failed", "err", err)
		return "", false
	}
	if chosen != canonical {
		logger.Error("--trial-log must be the canonical trial log beside --prereg; a side log would keep its trials out of M and the holdout seal", "canonical", canonical, "trial_log", chosen)
		return "", false
	}
	return canonical, true
}

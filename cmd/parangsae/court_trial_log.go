package main

import (
	"log/slog"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
)

func resolveCourtTrialLog(cf courtFlags, logger *slog.Logger) (court.TrialLog, bool) {
	track, _ := parseCourtTrack(cf.trackName)
	if !cf.scratchLogSet {
		if track == court.TrackBetaAudit || strings.TrimSpace(cf.preregPath) == "" {
			return court.TrialLog{}, true
		}
		canonical, err := court.CanonicalTrialLog(cf.preregPath)
		if err != nil {
			logger.Error("no canonical trial log for --prereg; nothing was read or recorded", "err", err)
			return court.TrialLog{}, false
		}
		return canonical, true
	}
	scratch, err := court.ScratchTrialLog(cf.scratchLogPath)
	if err != nil {
		logger.Error("invalid --scratch-trial-log", "err", err)
		return court.TrialLog{}, false
	}
	logger.Warn("scratch run: not counted in the canonical trial log, holdout stays sealed, receipt cannot support live", "scratch_trial_log", cf.scratchLogPath)
	return scratch, true
}

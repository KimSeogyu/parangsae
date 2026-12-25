package court

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type holdoutUnlockQuery struct {
	hyp                string
	prereg             string
	holdoutManifestSHA string
	assetClass         spec.AssetClass
	holdoutStart       string
	holdoutEnd         string
}

func (q holdoutUnlockQuery) normalized() holdoutUnlockQuery {
	return holdoutUnlockQuery{
		hyp:                strings.TrimSpace(q.hyp),
		prereg:             strings.ToLower(strings.TrimSpace(q.prereg)),
		holdoutManifestSHA: strings.ToLower(strings.TrimSpace(q.holdoutManifestSHA)),
		assetClass:         q.assetClass,
		holdoutStart:       strings.TrimSpace(q.holdoutStart),
		holdoutEnd:         strings.TrimSpace(q.holdoutEnd),
	}
}

func holdoutWindowBounds(ac spec.AssetClass, startRaw, endRaw string) (int64, int64, error) {
	startDate, err := timeline.ParseDate(strings.TrimSpace(startRaw))
	if err != nil {
		return 0, 0, fmt.Errorf("%w: invalid holdout_start %q", ErrMissingHoldoutWindow, startRaw)
	}
	endDate, err := timeline.ParseDate(strings.TrimSpace(endRaw))
	if err != nil {
		return 0, 0, fmt.Errorf("%w: invalid holdout_end %q", ErrMissingHoldoutWindow, endRaw)
	}
	if startDate.After(endDate) {
		return 0, 0, fmt.Errorf("%w: holdout_start %s > holdout_end %s", ErrMissingHoldoutWindow, startDate.ISO(), endDate.ISO())
	}
	cal, err := assetClassCalendar(ac)
	if err != nil {
		return 0, 0, err
	}
	return cal.DayStartMicros(startDate), cal.DayStartMicros(endDate.AddDays(1)), nil
}

func holdoutDateRangesOverlap(aStart, aEnd, bStart, bEnd string) bool {
	if aStart == "" || aEnd == "" || bStart == "" || bEnd == "" {
		return false
	}
	return aStart <= bEnd && bStart <= aEnd
}

func isHoldoutAlreadyUnlocked(existing forward.TrialLog, q holdoutUnlockQuery) bool {
	nq := q.normalized()
	for _, r := range existing.TrialsV1 {
		if v1MatchesUnlock(r, nq) {
			return true
		}
	}
	for _, r := range existing.TrialsV2 {
		if v2MatchesUnlock(r, nq) {
			return true
		}
	}
	return false
}

func v1MatchesUnlock(r forward.TrialRecordV1, q holdoutUnlockQuery) bool {
	unlocked := r.HoldoutUnlocked || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(r.Status)), "HOLDOUT")
	if !unlocked {
		return false
	}
	if q.hyp != "" && strings.EqualFold(strings.TrimSpace(r.HypothesisID), q.hyp) {
		return true
	}
	if q.prereg != "" && strings.EqualFold(strings.TrimSpace(r.PreregSHA256), q.prereg) {
		return true
	}
	if q.holdoutManifestSHA != "" {
		if strings.EqualFold(strings.TrimSpace(r.HoldoutSHA256), q.holdoutManifestSHA) ||
			strings.EqualFold(strings.TrimSpace(r.HoldoutStreamSHA256), q.holdoutManifestSHA) {
			return true
		}
	}
	if q.assetClass != spec.AssetKRXEquity {
		return false
	}
	rFirst := strings.TrimSpace(r.HoldoutFirstDate)
	rLast := strings.TrimSpace(r.HoldoutLastDate)
	if holdoutDateRangesOverlap(rFirst, rLast, q.holdoutStart, q.holdoutEnd) {
		return true
	}
	rStart := strings.TrimSpace(r.HoldoutStart)
	return rStart != "" && q.holdoutStart != "" && rStart >= q.holdoutStart && rStart <= q.holdoutEnd
}

func v2MatchesUnlock(r forward.TrialRecordV2, q holdoutUnlockQuery) bool {
	if !r.HoldoutUnlocked && strings.ToUpper(strings.TrimSpace(r.Status)) != "HOLDOUT_UNLOCKED" {
		return false
	}
	if q.hyp != "" && strings.EqualFold(strings.TrimSpace(r.HypothesisID), q.hyp) {
		return true
	}
	if q.prereg != "" && strings.EqualFold(strings.TrimSpace(r.PreregSHA256), q.prereg) {
		return true
	}
	if q.holdoutManifestSHA != "" && strings.EqualFold(strings.TrimSpace(r.HoldoutManifestSHA256), q.holdoutManifestSHA) {
		return true
	}
	return r.AssetClass == q.assetClass && holdoutDateRangesOverlap(r.HoldoutStart, r.HoldoutEnd, q.holdoutStart, q.holdoutEnd)
}

func openFactSource(req TrialRequest, hold holdoutRef) (forward.FactIterator, error) {
	if hold.active() {
		tok, err := forward.NewHoldoutUnlockToken(hold.prereg, hold.hyp, hold.assetClass, hold.manifestSHA)
		if err != nil {
			return nil, err
		}
		it, _, err := req.FactFactory.OpenHoldout(tok, hold.manifestPath, forward.RangeFilter{})
		return it, err
	}
	it, _, err := req.FactFactory.Open(req.DevManifestPath, forward.RangeFilter{})
	return it, err
}

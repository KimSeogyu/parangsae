package forward

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type TrialRecordV2 struct {
	SchemaVersion         int                                    `json:"schema_version"`
	RecordKind            string                                 `json:"record_kind"`
	TrialSeq              int                                    `json:"trial_seq"`
	PrevSHA256            string                                 `json:"prev_sha256"`
	AssetClass            spec.AssetClass                        `json:"asset_class"`
	HypothesisID          string                                 `json:"hypothesis_id"`
	StrategyID            string                                 `json:"strategy_id"`
	SelectsByFilings      bool                                   `json:"selects_by_filings"`
	CanonicalSpecSHA256   string                                 `json:"canonical_spec_sha256"`
	PreregSHA256          string                                 `json:"prereg_sha256"`
	DevManifestSHA256     string                                 `json:"dev_manifest_sha256"`
	HoldoutUnlocked       bool                                   `json:"holdout_unlocked"`
	HoldoutManifestSHA256 string                                 `json:"holdout_manifest_sha256"`
	HoldoutStart          string                                 `json:"holdout_start"`
	HoldoutEnd            string                                 `json:"holdout_end"`
	InstrumentRealms      map[spec.InstrumentID]spec.Realm       `json:"instrument_realms"`
	InitialCapital        map[spec.Realm]map[spec.AssetID]string `json:"initial_capital"`
	ReportingCurrency     spec.AssetID                           `json:"reporting_currency"`
	LiquidityPolicy       spec.LiquidityPolicy                   `json:"liquidity_policy"`
	MaxParticipationBps   fixed.Bps                              `json:"max_participation_bps"`
	UniverseSpecSHA256    string                                 `json:"universe_spec_sha256"`
	CostModel             ReceiptCostModel                       `json:"cost_model"`
	CourtCodeVersion      string                                 `json:"court_code_version"`
	StrategyCodeSHA256    string                                 `json:"strategy_code_sha256"`
	AssetSpecCodeSHA256   string                                 `json:"asset_spec_code_sha256"`
	BarInterval           string                                 `json:"bar_interval"`
	EvalReturnInterval    spec.ReturnInterval                    `json:"eval_return_interval"`
	PeriodsPerYear        string                                 `json:"periods_per_year"`
	DevSRAnnual           string                                 `json:"dev_sr_annual"`
	Status                string                                 `json:"status"`
	Date                  string                                 `json:"date"`
	RecordSHA256          string                                 `json:"-"`
}

type HoldoutResultV2 struct {
	SchemaVersion      int      `json:"schema_version"`
	RecordKind         string   `json:"record_kind"`
	ResultOfSeq        int      `json:"result_of_seq"`
	PrevSHA256         string   `json:"prev_sha256"`
	UnlockRecordSHA256 string   `json:"unlock_record_sha256"`
	VerdictStatus      string   `json:"verdict_status"`
	VerdictSHA256      string   `json:"verdict_sha256"`
	PropositionsPassed []string `json:"propositions_passed"`
	CumulativeTrialsM  int      `json:"cumulative_trials_m"`
	Date               string   `json:"date"`
}

func holdoutDateRangesOverlap(aStart, aEnd, bStart, bEnd string) bool {
	if aStart == "" || aEnd == "" || bStart == "" || bEnd == "" {
		return false
	}
	return aStart <= bEnd && bStart <= aEnd
}

func isValidTrialStatusV2(status string) bool {
	switch status {
	case "DEV_PASS", "DEV_REFUTED", "HOLDOUT_UNLOCKED", "UNCOUNTED_PASS", "AUDIT_PASS", "AUDIT_FAIL":
		return true
	default:
		return false
	}
}

func isAuditStatusV2(status string) bool {
	return status == "AUDIT_PASS" || status == "AUDIT_FAIL"
}

func normalizeTrialRecordV2(rec TrialRecordV2) TrialRecordV2 {
	rec.SchemaVersion = 2
	rec.RecordKind = "TRIAL"
	rec.HypothesisID = strings.TrimSpace(rec.HypothesisID)
	rec.StrategyID = strings.TrimSpace(rec.StrategyID)
	rec.CanonicalSpecSHA256 = strings.ToLower(strings.TrimSpace(rec.CanonicalSpecSHA256))
	rec.PreregSHA256 = strings.ToLower(strings.TrimSpace(rec.PreregSHA256))
	rec.DevManifestSHA256 = strings.ToLower(strings.TrimSpace(rec.DevManifestSHA256))
	rec.HoldoutManifestSHA256 = strings.ToLower(strings.TrimSpace(rec.HoldoutManifestSHA256))
	rec.HoldoutStart = strings.TrimSpace(rec.HoldoutStart)
	rec.HoldoutEnd = strings.TrimSpace(rec.HoldoutEnd)
	rec.UniverseSpecSHA256 = strings.ToLower(strings.TrimSpace(rec.UniverseSpecSHA256))
	rec.CourtCodeVersion = strings.ToLower(strings.TrimSpace(rec.CourtCodeVersion))
	rec.StrategyCodeSHA256 = strings.ToLower(strings.TrimSpace(rec.StrategyCodeSHA256))
	rec.AssetSpecCodeSHA256 = strings.ToLower(strings.TrimSpace(rec.AssetSpecCodeSHA256))
	rec.BarInterval = strings.TrimSpace(rec.BarInterval)
	rec.PeriodsPerYear = strings.TrimSpace(rec.PeriodsPerYear)
	rec.DevSRAnnual = strings.TrimSpace(rec.DevSRAnnual)
	rec.Status = strings.ToUpper(strings.TrimSpace(rec.Status))
	rec.Date = strings.TrimSpace(rec.Date)
	if rec.Status == "HOLDOUT_UNLOCKED" {
		rec.HoldoutUnlocked = true
	}
	return rec
}

func validateHoldoutWindow(startRaw, endRaw string) (string, string, error) {
	startDate, err := timeline.ParseDate(startRaw)
	if err != nil {
		return "", "", fmt.Errorf("%w: holdout_start %q", ErrInvalidEntry, startRaw)
	}
	endDate, err := timeline.ParseDate(endRaw)
	if err != nil {
		return "", "", fmt.Errorf("%w: holdout_end %q", ErrInvalidEntry, endRaw)
	}
	if startDate.After(endDate) {
		return "", "", fmt.Errorf("%w: holdout_start %s > holdout_end %s", ErrInvalidEntry, startDate.ISO(), endDate.ISO())
	}
	return startDate.ISO(), endDate.ISO(), nil
}

func prepareTrialRecordV2(rec TrialRecordV2) (TrialRecordV2, error) {
	rec = normalizeTrialRecordV2(rec)
	if rec.HypothesisID == "" {
		return TrialRecordV2{}, ErrEmptyHypothesis
	}
	if !rec.AssetClass.Valid() {
		return TrialRecordV2{}, fmt.Errorf("%w: invalid asset_class %q", ErrInvalidEntry, rec.AssetClass)
	}
	if !isValidTrialStatusV2(rec.Status) {
		return TrialRecordV2{}, fmt.Errorf("%w: invalid status %q", ErrInvalidEntry, rec.Status)
	}
	if !rec.HoldoutUnlocked {
		return rec, nil
	}
	return prepareUnlockedHoldoutTrialV2(rec)
}

func prepareUnlockedHoldoutTrialV2(rec TrialRecordV2) (TrialRecordV2, error) {
	if rec.Status != "HOLDOUT_UNLOCKED" {
		return TrialRecordV2{}, fmt.Errorf("%w: holdout_unlocked requires status HOLDOUT_UNLOCKED", ErrInvalidEntry)
	}
	if rec.AssetClass == spec.AssetUSEquity {
		return TrialRecordV2{}, fmt.Errorf("%w: US_EQUITY cannot unlock holdout", ErrInvalidEntry)
	}
	if rec.PreregSHA256 == "" {
		return TrialRecordV2{}, ErrMissingPrereg
	}
	if rec.HoldoutManifestSHA256 == "" {
		return TrialRecordV2{}, ErrMissingHoldoutManifest
	}
	startISO, endISO, err := validateHoldoutWindow(rec.HoldoutStart, rec.HoldoutEnd)
	if err != nil {
		return TrialRecordV2{}, err
	}
	rec.HoldoutStart = startISO
	rec.HoldoutEnd = endISO
	return rec, nil
}

func checkHoldoutReuseV2(existing TrialLog, rec TrialRecordV2) error {
	if err := checkHoldoutReuseAgainstV1(existing.TrialsV1, rec); err != nil {
		return err
	}
	return checkHoldoutReuseAgainstV2(existing.TrialsV2, rec)
}

func checkHoldoutReuseAgainstV1(v1Rows []TrialRecordV1, rec TrialRecordV2) error {
	for _, r := range v1Rows {
		if !isV1HoldoutUnlocked(r) {
			continue
		}
		if v1ConflictsWithV2(r, rec) {
			return ErrHoldoutAlreadyUsed
		}
	}
	return nil
}

func v1ConflictsWithV2(r TrialRecordV1, rec TrialRecordV2) bool {
	sameHyp := strings.EqualFold(strings.TrimSpace(r.HypothesisID), rec.HypothesisID)
	samePrereg := rec.PreregSHA256 != "" && strings.EqualFold(strings.TrimSpace(r.PreregSHA256), rec.PreregSHA256)
	if sameHyp || samePrereg || v1HoldoutDigestsMatch(r, rec.HoldoutManifestSHA256) {
		return true
	}
	return rec.AssetClass == spec.AssetKRXEquity && v1HoldoutWindowOverlaps(r, rec)
}

func checkHoldoutReuseAgainstV2(v2Rows []TrialRecordV2, rec TrialRecordV2) error {
	for _, raw := range v2Rows {
		r := normalizeTrialRecordV2(raw)
		if !r.HoldoutUnlocked {
			continue
		}
		if v2ConflictsWithV2(r, rec) {
			return ErrHoldoutAlreadyUsed
		}
	}
	return nil
}

func v2ConflictsWithV2(r, rec TrialRecordV2) bool {
	sameHyp := strings.EqualFold(r.HypothesisID, rec.HypothesisID)
	samePrereg := rec.PreregSHA256 != "" && strings.EqualFold(r.PreregSHA256, rec.PreregSHA256)
	sameManifest := r.HoldoutManifestSHA256 != "" && r.HoldoutManifestSHA256 == rec.HoldoutManifestSHA256
	if sameHyp || samePrereg || sameManifest {
		return true
	}
	return r.AssetClass == rec.AssetClass && holdoutDateRangesOverlap(r.HoldoutStart, r.HoldoutEnd, rec.HoldoutStart, rec.HoldoutEnd)
}

func RecordTrialV2(path string, rec TrialRecordV2, canonical bool) (TrialLogAnchor, error) {
	prepared, err := prepareTrialRecordV2(rec)
	if err != nil {
		return TrialLogAnchor{}, err
	}
	var assignedSeq int
	recSHA, err := appendTrialLogLine(path, func(existing TrialLog) (any, error) {
		if prepared.HoldoutUnlocked {
			if err := checkHoldoutReuseV2(existing, prepared); err != nil {
				return nil, err
			}
		}
		prepared.TrialSeq = existing.totalTrials() + 1
		prepared.PrevSHA256 = existing.tip
		assignedSeq = prepared.TrialSeq
		return prepared, nil
	})
	if err != nil {
		return TrialLogAnchor{}, err
	}
	return TrialLogAnchor{
		TrialSeq:     assignedSeq,
		RecordSHA256: recSHA,
		Canonical:    canonical,
	}, nil
}

func RecordHoldoutResultV2(path string, res HoldoutResultV2) (string, error) {
	res.SchemaVersion = 2
	res.RecordKind = "HOLDOUT_RESULT"
	res.UnlockRecordSHA256 = strings.ToLower(strings.TrimSpace(res.UnlockRecordSHA256))
	res.VerdictStatus = strings.ToUpper(strings.TrimSpace(res.VerdictStatus))
	res.VerdictSHA256 = strings.ToLower(strings.TrimSpace(res.VerdictSHA256))
	res.Date = strings.TrimSpace(res.Date)
	if res.PropositionsPassed == nil {
		res.PropositionsPassed = []string{}
	}
	return appendTrialLogLine(path, func(existing TrialLog) (any, error) {
		if err := existing.checkHoldoutResultV2(res); err != nil {
			return nil, err
		}
		res.PrevSHA256 = existing.tip
		return res, nil
	})
}

func CountByAssetClass(log TrialLog, ac spec.AssetClass, maxSeq int) int {
	count := 0
	if ac == spec.AssetKRXEquity {
		for _, r := range log.TrialsV1 {
			if r.TrialSeq <= maxSeq && !isAuditStatusV2(strings.ToUpper(strings.TrimSpace(r.Status))) {
				count++
			}
		}
	}
	for _, r := range log.TrialsV2 {
		if r.TrialSeq <= maxSeq && r.AssetClass == ac && !isAuditStatusV2(r.Status) {
			count++
		}
	}
	return count
}

func ValidDevSRStrings(log TrialLog, ac spec.AssetClass, maxSeq int) []string {
	var out []string
	for _, r := range log.TrialsV2 {
		if r.TrialSeq <= maxSeq && r.AssetClass == ac && !isAuditStatusV2(r.Status) && r.DevSRAnnual != "" {
			out = append(out, r.DevSRAnnual)
		}
	}
	return out
}

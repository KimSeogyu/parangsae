package forward

import (
	"encoding/json"
	"fmt"
	"strings"
)

type LedgerEntry struct {
	Date         string          `json:"date"`
	Strategy     string          `json:"strategy"`
	PreregSHA256 string          `json:"prereg_sha256"`
	EquityTicks  int64           `json:"equity_ticks"`
	CashTicks    int64           `json:"cash_ticks"`
	Payload      json.RawMessage `json:"payload,omitempty"`
}

func ReadLedger(path string) ([]LedgerEntry, error) {
	return readSharedLocked(path, readJSONLLocked[LedgerEntry])
}

func normalizeLedgerEntry(entry LedgerEntry) (LedgerEntry, error) {
	entry.Date = strings.TrimSpace(entry.Date)
	entry.Strategy = strings.TrimSpace(entry.Strategy)
	if entry.Date == "" || entry.Strategy == "" {
		return LedgerEntry{}, ErrInvalidEntry
	}
	if len(entry.Payload) == 0 {
		entry.Payload = nil
		return entry, nil
	}
	canon, ok := canonicalJSONBytes(entry.Payload)
	if !ok {
		return LedgerEntry{}, ErrInvalidEntry
	}
	entry.Payload = json.RawMessage(canon)
	return entry, nil
}

func sameLedgerEntryContent(a, b LedgerEntry) bool {
	return a.PreregSHA256 == b.PreregSHA256 &&
		a.EquityTicks == b.EquityTicks &&
		a.CashTicks == b.CashTicks &&
		canonicalJSONEqual(a.Payload, b.Payload)
}

func findExistingLedgerMatch(existing []LedgerEntry, entry LedgerEntry) (bool, error) {
	for _, e := range existing {
		if strings.TrimSpace(e.Strategy) != entry.Strategy || strings.TrimSpace(e.Date) != entry.Date {
			continue
		}
		if sameLedgerEntryContent(e, entry) {
			return true, nil
		}
		return false, fmt.Errorf("%w: strategy=%s date=%s", ErrDuplicateDate, entry.Strategy, entry.Date)
	}
	return false, nil
}

func AppendIdempotent(path string, entry LedgerEntry) (bool, error) {
	entry, err := normalizeLedgerEntry(entry)
	if err != nil {
		return false, err
	}
	lf, err := openLockedAppendFile(path)
	if err != nil {
		return false, err
	}
	existing, size, err := readJSONLLocked[LedgerEntry](lf.file)
	if err != nil {
		_ = lf.unlock()
		return false, err
	}
	dup, err := findExistingLedgerMatch(existing, entry)
	if err != nil || dup {
		closeErr := lf.unlock()
		if err != nil {
			return false, err
		}
		return false, closeErr
	}
	b, err := marshalJSONLLine(entry)
	if err != nil {
		_ = lf.unlock()
		return false, err
	}
	if err := appendLineLocked(lf.file, lf.dir, size, b); err != nil {
		_ = lf.unlock()
		return false, err
	}
	if err := lf.unlock(); err != nil {
		return false, err
	}
	return true, nil
}

func WriteSnapshotIfAppended(snapshotPath string, data []byte, appended bool) error {
	if !appended {
		return nil
	}
	return WriteFileAtomic(snapshotPath, data, 0o600)
}

type TrialRecord struct {
	TrialSeq            int          `json:"trial_seq"`
	PrevSHA256          string       `json:"prev_sha256"`
	HypothesisID        string       `json:"hypothesis_id"`
	StrategyName        string       `json:"strategy_name,omitempty"`
	PreregSHA256        string       `json:"prereg_sha256"`
	DataSHA256          string       `json:"data_sha256"`
	StreamSHA256        string       `json:"stream_sha256,omitempty"`
	CodeVersion         string       `json:"code_version,omitempty"`
	Config              *TrialConfig `json:"config,omitempty"`
	HoldoutSHA256       string       `json:"holdout_sha256,omitempty"`
	HoldoutStreamSHA256 string       `json:"holdout_stream_sha256,omitempty"`
	HoldoutStart        string       `json:"holdout_start,omitempty"`
	HoldoutFirstDate    string       `json:"holdout_first_date,omitempty"`
	HoldoutLastDate     string       `json:"holdout_last_date,omitempty"`
	HoldoutUnlocked     bool         `json:"holdout_unlocked,omitempty"`
	Status              string       `json:"status"`
	Date                string       `json:"date"`
	Notes               string       `json:"notes,omitempty"`
	RecordSHA256        string       `json:"-"`
}

const streamDigestNotePrefix = "stream_sha256="

func extractStreamDigestFromNotes(notes string) string {
	for _, tok := range strings.Fields(notes) {
		if len(tok) < len(streamDigestNotePrefix) || !strings.EqualFold(tok[:len(streamDigestNotePrefix)], streamDigestNotePrefix) {
			continue
		}
		if v := strings.ToLower(strings.TrimSpace(tok[len(streamDigestNotePrefix):])); v != "" {
			return v
		}
	}
	return ""
}

func holdoutDateRangesOverlap(aStart, aEnd, bStart, bEnd string) bool {
	if aStart == "" || aEnd == "" || bStart == "" || bEnd == "" {
		return false
	}
	return aStart <= bEnd && bStart <= aEnd
}

func normalizeTrialRecord(rec TrialRecord) TrialRecord {
	rec.HypothesisID = strings.TrimSpace(rec.HypothesisID)
	rec.StrategyName = strings.TrimSpace(rec.StrategyName)
	rec.Date = strings.TrimSpace(rec.Date)
	rec.Notes = strings.TrimSpace(rec.Notes)
	rec.PreregSHA256 = strings.ToLower(strings.TrimSpace(rec.PreregSHA256))
	rec.DataSHA256 = strings.ToLower(strings.TrimSpace(rec.DataSHA256))
	rec.StreamSHA256 = strings.ToLower(strings.TrimSpace(rec.StreamSHA256))
	rec.HoldoutSHA256 = strings.ToLower(strings.TrimSpace(rec.HoldoutSHA256))
	rec.HoldoutStreamSHA256 = strings.ToLower(strings.TrimSpace(rec.HoldoutStreamSHA256))
	rec.HoldoutStart = strings.TrimSpace(rec.HoldoutStart)
	rec.HoldoutFirstDate = strings.TrimSpace(rec.HoldoutFirstDate)
	rec.HoldoutLastDate = strings.TrimSpace(rec.HoldoutLastDate)
	if rec.HoldoutStreamSHA256 == "" {
		rec.HoldoutStreamSHA256 = extractStreamDigestFromNotes(rec.Notes)
	}
	rec.Status = strings.ToUpper(strings.TrimSpace(rec.Status))
	if rec.HoldoutUnlocked || strings.HasPrefix(rec.Status, "HOLDOUT") {
		rec.HoldoutUnlocked = true
	}
	return rec
}

func prepareTrialRecord(rec TrialRecord) (TrialRecord, error) {
	rec = normalizeTrialRecord(rec)
	if rec.HypothesisID == "" {
		return TrialRecord{}, ErrEmptyHypothesis
	}
	if !rec.HoldoutUnlocked {
		return rec, nil
	}
	if rec.PreregSHA256 == "" {
		return TrialRecord{}, ErrMissingPrereg
	}
	if rec.HoldoutSHA256 == "" {
		return TrialRecord{}, ErrMissingHoldoutSHA
	}
	return rec, nil
}

func holdoutDigestsMatch(a, b TrialRecord) bool {
	aNote := extractStreamDigestFromNotes(a.Notes)
	bNote := extractStreamDigestFromNotes(b.Notes)
	bSet := [3]string{b.HoldoutSHA256, b.HoldoutStreamSHA256, bNote}
	for _, av := range [3]string{a.HoldoutSHA256, a.HoldoutStreamSHA256, aNote} {
		if av == "" {
			continue
		}
		for _, bv := range bSet {
			if av == bv {
				return true
			}
		}
	}
	return false
}

func holdoutWindowsOverlap(a, b TrialRecord) bool {
	if holdoutDateRangesOverlap(a.HoldoutFirstDate, a.HoldoutLastDate, b.HoldoutFirstDate, b.HoldoutLastDate) {
		return true
	}
	return a.HoldoutStart != "" &&
		b.HoldoutStart != "" &&
		a.HoldoutStart == b.HoldoutStart &&
		(a.HoldoutFirstDate == "" || b.HoldoutFirstDate == "")
}

func checkHoldoutReuse(existing []TrialRecord, rec TrialRecord) error {
	for _, rawRow := range existing {
		r := normalizeTrialRecord(rawRow)
		if !r.HoldoutUnlocked {
			continue
		}
		sameHyp := strings.EqualFold(r.HypothesisID, rec.HypothesisID)
		samePrereg := rec.PreregSHA256 != "" && strings.EqualFold(r.PreregSHA256, rec.PreregSHA256)
		if sameHyp || samePrereg || holdoutDigestsMatch(rec, r) || holdoutWindowsOverlap(r, rec) {
			return ErrHoldoutAlreadyUsed
		}
	}
	return nil
}

func RecordTrial(path string, rec TrialRecord) (int, error) {
	rec, err := prepareTrialRecord(rec)
	if err != nil {
		return 0, err
	}
	lf, err := openLockedAppendFile(path)
	if err != nil {
		return 0, err
	}
	existing, size, err := readTrialChainLocked(lf.file)
	if err != nil {
		_ = lf.unlock()
		return 0, err
	}
	if rec.HoldoutUnlocked {
		if err := checkHoldoutReuse(existing, rec); err != nil {
			_ = lf.unlock()
			return 0, err
		}
	}
	rec.TrialSeq = len(existing) + 1
	rec.PrevSHA256 = trialChainTip(existing)
	b, err := marshalJSONLLine(rec)
	if err != nil {
		_ = lf.unlock()
		return 0, err
	}
	if err := appendLineLocked(lf.file, lf.dir, size, b); err != nil {
		_ = lf.unlock()
		return 0, err
	}
	if err := lf.unlock(); err != nil {
		return 0, err
	}
	return rec.TrialSeq, nil
}

func ReadTrials(path string) ([]TrialRecord, error) {
	return readSharedLocked(path, readTrialChainLocked)
}

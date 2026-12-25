package forward

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

const trialChainGenesis = "parangsae:trial_log:v1"

type TrialLog struct {
	TrialsV1  []TrialRecordV1
	TrialsV2  []TrialRecordV2
	ResultsV2 []HoldoutResultV2
	tip       string
}

func newTrialLog() TrialLog {
	return TrialLog{tip: SHA256Bytes([]byte(trialChainGenesis))}
}

func (l TrialLog) totalTrials() int {
	return len(l.TrialsV1) + len(l.TrialsV2)
}

func (l TrialLog) ResultOf(trialSeq int) (HoldoutResultV2, bool) {
	for _, r := range l.ResultsV2 {
		if r.ResultOfSeq == trialSeq {
			return r, true
		}
	}
	return HoldoutResultV2{}, false
}

func (l TrialLog) checkHoldoutResultV2(r HoldoutResultV2) error {
	idx := r.ResultOfSeq - len(l.TrialsV1) - 1
	if idx < 0 || idx >= len(l.TrialsV2) {
		return fmt.Errorf("%w: result_of_seq=%d outside %d trials", ErrInvalidHoldoutResult, r.ResultOfSeq, l.totalTrials())
	}
	unlock := l.TrialsV2[idx]
	if !unlock.HoldoutUnlocked || unlock.RecordSHA256 != r.UnlockRecordSHA256 {
		return fmt.Errorf("%w: trial_seq=%d holdout_unlocked=%v record_sha256=%s, result names %s", ErrInvalidHoldoutResult, r.ResultOfSeq, unlock.HoldoutUnlocked, unlock.RecordSHA256, r.UnlockRecordSHA256)
	}
	if _, closed := l.ResultOf(r.ResultOfSeq); closed {
		return fmt.Errorf("%w: trial_seq=%d already has a result", ErrInvalidHoldoutResult, r.ResultOfSeq)
	}
	return validateHoldoutResultFields(r)
}

func validateHoldoutResultFields(r HoldoutResultV2) error {
	switch r.VerdictStatus {
	case "PROVEN_VALID", "REFUTED":
		sum, err := hex.DecodeString(r.VerdictSHA256)
		if err != nil || len(sum) != 32 || r.VerdictSHA256 != strings.ToLower(r.VerdictSHA256) {
			return fmt.Errorf("%w: invalid verdict_sha256 %q", ErrInvalidHoldoutResult, r.VerdictSHA256)
		}
		if r.CumulativeTrialsM < 1 {
			return fmt.Errorf("%w: cumulative_trials_m=%d < 1", ErrInvalidHoldoutResult, r.CumulativeTrialsM)
		}
		return nil
	case "HOLDOUT_NOT_EVALUATED":
		if r.VerdictSHA256 != "" || len(r.PropositionsPassed) != 0 {
			return fmt.Errorf("%w: HOLDOUT_NOT_EVALUATED must have empty verdict_sha256 and propositions_passed", ErrInvalidHoldoutResult)
		}
		return nil
	default:
		return fmt.Errorf("%w: invalid verdict_status %q", ErrInvalidHoldoutResult, r.VerdictStatus)
	}
}

func brokenChain(line int, format string, args ...any) error {
	return fmt.Errorf("%w: %w: line %d %s", ErrCorruptLedger, ErrTrialChainBroken, line, fmt.Sprintf(format, args...))
}

func ensureDecoderEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("unexpected trailing token")
	}
	return nil
}

func (l *TrialLog) appendTrialV2Line(line []byte, lineNo int) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var row TrialRecordV2
	if err := dec.Decode(&row); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	if err := ensureDecoderEOF(dec); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	seq := l.totalTrials() + 1
	if row.PrevSHA256 == "" {
		return brokenChain(lineNo, "lacks prev_sha256 (unchained trial log)")
	}
	if row.TrialSeq != seq || row.PrevSHA256 != l.tip {
		return brokenChain(lineNo, "has trial_seq=%d prev_sha256=%s, want trial_seq=%d prev_sha256=%s", row.TrialSeq, row.PrevSHA256, seq, l.tip)
	}
	if _, err := prepareTrialRecordV2(row); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	row.RecordSHA256 = SHA256Bytes(line)
	l.TrialsV2 = append(l.TrialsV2, row)
	l.tip = row.RecordSHA256
	return nil
}

func (l *TrialLog) appendResultV2Line(line []byte, lineNo int) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var row HoldoutResultV2
	if err := dec.Decode(&row); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	if err := ensureDecoderEOF(dec); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	if row.PrevSHA256 != l.tip {
		return brokenChain(lineNo, "has prev_sha256=%s, want %s", row.PrevSHA256, l.tip)
	}
	if err := l.checkHoldoutResultV2(row); err != nil {
		return brokenChain(lineNo, "%v", err)
	}
	l.ResultsV2 = append(l.ResultsV2, row)
	l.tip = SHA256Bytes(line)
	return nil
}

func (l *TrialLog) appendLine(line []byte, lineNo int) error {
	if len(bytes.TrimSpace(line)) == 0 {
		return fmt.Errorf("%w: line %d blank line", ErrCorruptLedger, lineNo)
	}
	var head struct {
		SchemaVersion int    `json:"schema_version"`
		RecordKind    string `json:"record_kind"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	switch head.SchemaVersion {
	case 0, 1:
		if head.RecordKind != "" {
			return fmt.Errorf("%w: line %d unexpected record_kind %q for v1", ErrCorruptLedger, lineNo, head.RecordKind)
		}
		return l.appendTrialV1Line(line, lineNo)
	case 2:
		return l.appendV2Line(line, lineNo, head.RecordKind)
	default:
		return fmt.Errorf("%w: line %d unsupported schema_version %d", ErrCorruptLedger, lineNo, head.SchemaVersion)
	}
}

func (l *TrialLog) appendV2Line(line []byte, lineNo int, kind string) error {
	switch kind {
	case "TRIAL":
		return l.appendTrialV2Line(line, lineNo)
	case "HOLDOUT_RESULT":
		return l.appendResultV2Line(line, lineNo)
	default:
		return fmt.Errorf("%w: line %d invalid record_kind %q", ErrCorruptLedger, lineNo, kind)
	}
}

func readTrialLogLocked(f *os.File) (TrialLog, int64, error) {
	size, err := checkTailAndRewind(f)
	if err != nil {
		return TrialLog{}, 0, err
	}
	out := newTrialLog()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxJSONLLineBytes)
	for lineNo := 1; sc.Scan(); lineNo++ {
		if err := out.appendLine(sc.Bytes(), lineNo); err != nil {
			return TrialLog{}, 0, err
		}
	}
	if err := sc.Err(); err != nil {
		return TrialLog{}, 0, fmt.Errorf("%w: %w", ErrCorruptLedger, err)
	}
	return out, size, nil
}

func appendTrialLogLine(path string, build func(TrialLog) (any, error)) (string, error) {
	lf, err := openLockedAppendFile(path, 0o755)
	if err != nil {
		return "", err
	}
	recSHA, err := appendTrialLogLineLocked(lf, build)
	if err != nil {
		_ = lf.unlock()
		return "", err
	}
	if err := lf.unlock(); err != nil {
		return "", err
	}
	return recSHA, nil
}

func appendTrialLogLineLocked(lf lockedAppendFile, build func(TrialLog) (any, error)) (string, error) {
	existing, size, err := readTrialLogLocked(lf.file)
	if err != nil {
		return "", err
	}
	row, err := build(existing)
	if err != nil {
		return "", err
	}
	b, err := marshalJSONLLine(row)
	if err != nil {
		return "", err
	}
	if err := appendLineLocked(lf.file, lf.dir, size, b); err != nil {
		return "", err
	}
	return SHA256Bytes(bytes.TrimSuffix(b, []byte("\n"))), nil
}

func ReadTrialLog(path string) (TrialLog, error) {
	return readSharedLocked(path, readTrialLogLocked)
}

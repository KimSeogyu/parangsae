package forward

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

const trialChainGenesis = "parangsae:trial_log:v1"

type TrialLog struct {
	Trials  []TrialRecord
	Results []HoldoutResult
	tip     string
}

func newTrialLog() TrialLog {
	return TrialLog{tip: SHA256Bytes([]byte(trialChainGenesis))}
}

func brokenChain(line int, format string, args ...any) error {
	return fmt.Errorf("%w: %w: line %d %s", ErrCorruptLedger, ErrTrialChainBroken, line, fmt.Sprintf(format, args...))
}

func (l *TrialLog) appendTrialLine(line []byte, lineNo int) error {
	var row TrialRecord
	if err := json.Unmarshal(line, &row); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	seq := len(l.Trials) + 1
	if row.PrevSHA256 == "" {
		return brokenChain(lineNo, "lacks prev_sha256 (unchained trial log)")
	}
	if row.TrialSeq != seq || row.PrevSHA256 != l.tip {
		return brokenChain(lineNo, "has trial_seq=%d prev_sha256=%s, want trial_seq=%d prev_sha256=%s", row.TrialSeq, row.PrevSHA256, seq, l.tip)
	}
	row.RecordSHA256 = SHA256Bytes(line)
	l.Trials = append(l.Trials, row)
	l.tip = row.RecordSHA256
	return nil
}

func (l *TrialLog) appendLine(line []byte, lineNo int) error {
	var kind struct {
		ResultOfSeq *int `json:"result_of_seq"`
	}
	if err := json.Unmarshal(line, &kind); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	if kind.ResultOfSeq != nil {
		return l.appendResultLine(line, lineNo)
	}
	return l.appendTrialLine(line, lineNo)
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

func appendTrialLogLine(path string, build func(TrialLog) (any, error)) error {
	lf, err := openLockedAppendFile(path)
	if err != nil {
		return err
	}
	if err := appendTrialLogLineLocked(lf, build); err != nil {
		_ = lf.unlock()
		return err
	}
	return lf.unlock()
}

func appendTrialLogLineLocked(lf lockedAppendFile, build func(TrialLog) (any, error)) error {
	existing, size, err := readTrialLogLocked(lf.file)
	if err != nil {
		return err
	}
	row, err := build(existing)
	if err != nil {
		return err
	}
	b, err := marshalJSONLLine(row)
	if err != nil {
		return err
	}
	return appendLineLocked(lf.file, lf.dir, size, b)
}

func RecordTrial(path string, rec TrialRecord) (int, error) {
	rec, err := prepareTrialRecord(rec)
	if err != nil {
		return 0, err
	}
	err = appendTrialLogLine(path, func(existing TrialLog) (any, error) {
		if rec.HoldoutUnlocked {
			if err := checkHoldoutReuse(existing.Trials, rec); err != nil {
				return nil, err
			}
		}
		rec.TrialSeq = len(existing.Trials) + 1
		rec.PrevSHA256 = existing.tip
		return rec, nil
	})
	if err != nil {
		return 0, err
	}
	return rec.TrialSeq, nil
}

func ReadTrialLog(path string) (TrialLog, error) {
	return readSharedLocked(path, readTrialLogLocked)
}

func ReadTrials(path string) ([]TrialRecord, error) {
	l, err := ReadTrialLog(path)
	return l.Trials, err
}

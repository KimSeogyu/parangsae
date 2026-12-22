package forward

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

const trialChainGenesis = "parangsae:trial_log:v1"

func trialChainTip(rows []TrialRecord) string {
	if len(rows) == 0 {
		return SHA256Bytes([]byte(trialChainGenesis))
	}
	return rows[len(rows)-1].RecordSHA256
}

func decodeChainedTrial(line []byte, seq int, prev string) (TrialRecord, error) {
	var row TrialRecord
	if err := json.Unmarshal(line, &row); err != nil {
		return TrialRecord{}, fmt.Errorf("%w: row %d: %w", ErrCorruptLedger, seq, err)
	}
	if row.PrevSHA256 == "" {
		return TrialRecord{}, fmt.Errorf("%w: %w: row %d lacks prev_sha256 (unchained trial log)", ErrCorruptLedger, ErrTrialChainBroken, seq)
	}
	if row.TrialSeq != seq || row.PrevSHA256 != prev {
		return TrialRecord{}, fmt.Errorf("%w: %w: row %d has trial_seq=%d prev_sha256=%s, want trial_seq=%d prev_sha256=%s", ErrCorruptLedger, ErrTrialChainBroken, seq, row.TrialSeq, row.PrevSHA256, seq, prev)
	}
	row.RecordSHA256 = SHA256Bytes(line)
	return row, nil
}

func readTrialChainLocked(f *os.File) ([]TrialRecord, int64, error) {
	size, err := checkTailAndRewind(f)
	if err != nil {
		return nil, 0, err
	}
	if size == 0 {
		return nil, 0, nil
	}
	var out []TrialRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxJSONLLineBytes)
	for sc.Scan() {
		row, err := decodeChainedTrial(sc.Bytes(), len(out)+1, trialChainTip(out))
		if err != nil {
			return nil, 0, err
		}
		out = append(out, row)
	}
	if err := sc.Err(); err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrCorruptLedger, err)
	}
	return out, size, nil
}

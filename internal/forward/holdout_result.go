package forward

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

type HoldoutResult struct {
	ResultOfSeq        int    `json:"result_of_seq"`
	PrevSHA256         string `json:"prev_sha256"`
	UnlockRecordSHA256 string `json:"unlock_record_sha256"`
	VerdictStatus      string `json:"verdict_status"`
	VerdictSHA256      string `json:"verdict_sha256"`
	Date               string `json:"date"`
}

func (l TrialLog) ResultOf(trialSeq int) (HoldoutResult, bool) {
	for _, r := range l.Results {
		if r.ResultOfSeq == trialSeq {
			return r, true
		}
	}
	return HoldoutResult{}, false
}

func (l TrialLog) checkHoldoutResult(r HoldoutResult) error {
	if r.ResultOfSeq < 1 || r.ResultOfSeq > len(l.Trials) {
		return fmt.Errorf("%w: result_of_seq=%d outside %d trials", ErrInvalidHoldoutResult, r.ResultOfSeq, len(l.Trials))
	}
	unlock := l.Trials[r.ResultOfSeq-1]
	if !unlock.HoldoutUnlocked || unlock.RecordSHA256 != r.UnlockRecordSHA256 {
		return fmt.Errorf("%w: trial_seq=%d holdout_unlocked=%v record_sha256=%s, result names %s", ErrInvalidHoldoutResult, r.ResultOfSeq, unlock.HoldoutUnlocked, unlock.RecordSHA256, r.UnlockRecordSHA256)
	}
	if _, closed := l.ResultOf(r.ResultOfSeq); closed {
		return fmt.Errorf("%w: trial_seq=%d already has a result", ErrInvalidHoldoutResult, r.ResultOfSeq)
	}
	if sum, err := hex.DecodeString(r.VerdictSHA256); err != nil || len(sum) != 32 || strings.TrimSpace(r.VerdictStatus) == "" {
		return fmt.Errorf("%w: verdict_status=%q verdict_sha256=%q", ErrInvalidHoldoutResult, r.VerdictStatus, r.VerdictSHA256)
	}
	return nil
}

func (l *TrialLog) appendResultLine(line []byte, lineNo int) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var row HoldoutResult
	if err := dec.Decode(&row); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	if row.PrevSHA256 != l.tip {
		return brokenChain(lineNo, "has prev_sha256=%s, want %s", row.PrevSHA256, l.tip)
	}
	if err := l.checkHoldoutResult(row); err != nil {
		return brokenChain(lineNo, "%v", err)
	}
	l.Results = append(l.Results, row)
	l.tip = SHA256Bytes(line)
	return nil
}

func RecordHoldoutResult(path string, res HoldoutResult) error {
	return appendTrialLogLine(path, func(existing TrialLog) (any, error) {
		if err := existing.checkHoldoutResult(res); err != nil {
			return nil, err
		}
		res.PrevSHA256 = existing.tip
		return res, nil
	})
}

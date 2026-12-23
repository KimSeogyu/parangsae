package court

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/forward"
)

func VerifyProvenReceipt(receiptPath, trialLogPath, expectedStrategyName string) (execution.VerifiedReceipt, error) {
	raw, err := readReceiptBytes(receiptPath)
	if err != nil {
		return execution.VerifiedReceipt{}, err
	}
	rec, err := execution.VerifyProvenReceiptBytes(raw, expectedStrategyName)
	if err != nil {
		return execution.VerifiedReceipt{}, err
	}
	var v Verdict
	if err := json.Unmarshal(raw, &v); err != nil {
		return execution.VerifiedReceipt{}, fmt.Errorf("%w: %w", execution.ErrInvalidReceipt, err)
	}
	if err := verifyReceiptTrialAnchor(v, trialLogPath); err != nil {
		return execution.VerifiedReceipt{}, err
	}
	return rec, nil
}

func readReceiptBytes(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", execution.ErrInvalidReceipt, err)
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, execution.MaxReceiptBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", execution.ErrInvalidReceipt, err)
	}
	return raw, nil
}

func verifyReceiptTrialAnchor(v Verdict, trialLogPath string) error {
	p := v.Provenance
	if p.CodeVersion != execution.CourtCodeVersion {
		return fmt.Errorf("%w: code_version=%q want %q", ErrReceiptTrialLog, p.CodeVersion, execution.CourtCodeVersion)
	}
	if p.TrialLog == nil {
		return fmt.Errorf("%w: receipt has no trial_log anchor", ErrReceiptTrialLog)
	}
	log, err := readReceiptTrialLog(trialLogPath)
	if err != nil {
		return err
	}
	row, err := anchoredTrialRow(*p.TrialLog, log.Trials)
	if err != nil {
		return err
	}
	if v.CumulativeTrialsM != row.TrialSeq {
		return fmt.Errorf("%w: cumulative_trials_m=%d != anchored trial_seq=%d", ErrReceiptTrialLog, v.CumulativeTrialsM, row.TrialSeq)
	}
	if err := firstReceiptRowMismatch(v, row); err != nil {
		return err
	}
	if err := checkProvenHoldoutRow(v, row); err != nil {
		return err
	}
	return checkRecordedHoldoutResult(v, log)
}

func readReceiptTrialLog(path string) (forward.TrialLog, error) {
	if strings.TrimSpace(path) == "" {
		return forward.TrialLog{}, fmt.Errorf("%w: trial log path required", ErrReceiptTrialLog)
	}
	canonical, err := existingCanonicalTrialLog(path)
	if err != nil {
		return forward.TrialLog{}, fmt.Errorf("%w: %w", ErrReceiptTrialLog, err)
	}
	log, err := forward.ReadTrialLog(canonical.path)
	if err != nil {
		return forward.TrialLog{}, fmt.Errorf("%w: %s: %w", ErrReceiptTrialLog, canonical.path, err)
	}
	return log, nil
}

func anchoredTrialRow(anchor TrialLogAnchor, rows []forward.TrialRecord) (forward.TrialRecord, error) {
	seq := anchor.Seq
	if seq < 1 || seq > len(rows) {
		return forward.TrialRecord{}, fmt.Errorf("%w: anchored trial_seq=%d absent from %d trials (log truncated or replaced)", ErrReceiptTrialLog, seq, len(rows))
	}
	row := rows[seq-1]
	if row.RecordSHA256 != anchor.RecordSHA256 {
		return forward.TrialRecord{}, fmt.Errorf("%w: trial_seq=%d record_sha256=%s, receipt anchors %s", ErrReceiptTrialLog, seq, row.RecordSHA256, anchor.RecordSHA256)
	}
	return row, nil
}

func receiptRowMismatch(field string, got, want any) error {
	return fmt.Errorf("%w: %s receipt=%v trial_log=%v", ErrReceiptTrialLog, field, got, want)
}

func firstReceiptRowMismatch(v Verdict, row forward.TrialRecord) error {
	p := v.Provenance
	switch {
	case row.HypothesisID != strings.TrimSpace(v.HypothesisID):
		return receiptRowMismatch("hypothesis_id", v.HypothesisID, row.HypothesisID)
	case row.StrategyName != v.StrategyName:
		return receiptRowMismatch("strategy_name", v.StrategyName, row.StrategyName)
	case row.PreregSHA256 != strings.ToLower(strings.TrimSpace(v.PreregSHA256)):
		return receiptRowMismatch("prereg_sha256", v.PreregSHA256, row.PreregSHA256)
	case row.DataSHA256 != p.DataSHA256:
		return receiptRowMismatch("data_sha256", p.DataSHA256, row.DataSHA256)
	case row.StreamSHA256 != p.StreamSHA256:
		return receiptRowMismatch("stream_sha256", p.StreamSHA256, row.StreamSHA256)
	case row.CodeVersion != p.CodeVersion:
		return receiptRowMismatch("code_version", p.CodeVersion, row.CodeVersion)
	case row.Config == nil || *row.Config != p.Config:
		return receiptRowMismatch("config", p.Config, row.Config)
	}
	return nil
}

func checkProvenHoldoutRow(v Verdict, row forward.TrialRecord) error {
	if !row.HoldoutUnlocked || row.Status != "HOLDOUT_UNLOCKED" {
		return receiptRowMismatch("status", v.Status, row.Status)
	}
	if row.HoldoutStreamSHA256 != v.Provenance.HoldoutStreamSHA256 {
		return receiptRowMismatch("holdout_stream_sha256", v.Provenance.HoldoutStreamSHA256, row.HoldoutStreamSHA256)
	}
	return nil
}

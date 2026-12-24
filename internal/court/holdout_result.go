package court

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

func verdictSHA256(v Verdict) (string, error) {
	raw, err := MarshalVerdictJSON(v)
	if err != nil {
		return "", err
	}
	return forward.SHA256Bytes(raw), nil
}

const holdoutNotEvaluated = "HOLDOUT_NOT_EVALUATED"

func recordedHoldoutStatus(v Verdict) string {
	if v.Holdout == nil || !v.Holdout.Evaluated {
		return holdoutNotEvaluated
	}
	return string(v.Status)
}

func endedByRunError(p Proposition) bool {
	switch p.Summary {
	case "future mutation construction failed", "mutated future simulation failed",
		"+1 bar entry delay run failed", "2x friction stress run failed":
		return true
	}
	return false
}

func recordHoldoutResult(ctx judgeContext, v Verdict) error {
	sum, err := verdictSHA256(v)
	if err != nil {
		return err
	}
	return forward.RecordHoldoutResult(ctx.trialLog.path, forward.HoldoutResult{
		ResultOfSeq:        v.Provenance.TrialLog.Seq,
		UnlockRecordSHA256: v.Provenance.TrialLog.RecordSHA256,
		VerdictStatus:      recordedHoldoutStatus(v),
		VerdictSHA256:      sum,
		Date:               ctx.trialDate,
	})
}

func checkRecordedHoldoutResult(v Verdict, log forward.TrialLog) error {
	seq := v.Provenance.TrialLog.Seq
	res, ok := log.ResultOf(seq)
	if !ok {
		return fmt.Errorf("%w: trial_seq=%d has no holdout result record (interrupted run or truncated log)", ErrReceiptTrialLog, seq)
	}
	if status := recordedHoldoutStatus(v); res.VerdictStatus != status {
		return receiptRowMismatch("status", status, res.VerdictStatus)
	}
	sum, err := verdictSHA256(v)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrReceiptTrialLog, err)
	}
	if res.VerdictSHA256 != sum {
		return receiptRowMismatch("verdict_sha256", sum, res.VerdictSHA256)
	}
	return nil
}

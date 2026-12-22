package execution

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

type ReceiptProposition struct {
	Index  int  `json:"index"`
	Passed bool `json:"passed"`
}

type ReceiptHoldout struct {
	Evaluated      bool  `json:"evaluated"`
	NetExcessTicks int64 `json:"net_excess_ticks"`
}

type VerifiedReceipt struct {
	SHA256            string               `json:"-"`
	Status            string               `json:"status"`
	StrategyName      string               `json:"strategy_name"`
	HypothesisID      string               `json:"hypothesis_id"`
	PreregSHA256      string               `json:"prereg_sha256"`
	CumulativeTrialsM int                  `json:"cumulative_trials_m"`
	Propositions      []ReceiptProposition `json:"propositions"`
	NetExcessTicks    int64                `json:"net_excess_ticks"`
	Holdout           *ReceiptHoldout      `json:"holdout"`
	verified          bool
}

func (r VerifiedReceipt) IsVerified() bool {
	return r.verified
}

func isLowerHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isNonZeroLowerHex64(s string) bool {
	if !isLowerHex64(s) {
		return false
	}
	for i := 0; i < 64; i++ {
		if s[i] != '0' {
			return true
		}
	}
	return false
}

type strictReceiptAppendix struct {
	TotalTrades   int             `json:"total_trades"`
	WinningTrades int             `json:"winning_trades"`
	WinRate       json.RawMessage `json:"win_rate"`
	AnnualSharpe  json.RawMessage `json:"annual_sharpe"`
	MaxDrawdown   json.RawMessage `json:"max_drawdown"`
	DSR           json.RawMessage `json:"dsr"`
	PnLHHI        json.RawMessage `json:"pnl_hhi"`
	RejectedCount int             `json:"rejected_count"`
}

type strictReceiptProposition struct {
	Index          int    `json:"index"`
	Name           string `json:"name"`
	Passed         bool   `json:"passed"`
	Summary        string `json:"summary"`
	Counterexample string `json:"counterexample"`
}

type strictReceiptHoldout struct {
	Evaluated        bool                   `json:"evaluated"`
	NetExcessTicks   int64                  `json:"net_excess_ticks"`
	RiskFreeEndTicks int64                  `json:"risk_free_end_ticks"`
	FinalEquityTicks int64                  `json:"final_equity_ticks"`
	Appendix         *strictReceiptAppendix `json:"appendix"`
}

type strictReceiptPayload struct {
	Status            string                     `json:"status"`
	StrategyName      string                     `json:"strategy_name"`
	HypothesisID      string                     `json:"hypothesis_id"`
	PreregSHA256      string                     `json:"prereg_sha256"`
	CumulativeTrialsM int                        `json:"cumulative_trials_m"`
	Propositions      []strictReceiptProposition `json:"propositions"`
	NetExcessTicks    int64                      `json:"net_excess_ticks"`
	RiskFreeEndTicks  int64                      `json:"risk_free_end_ticks"`
	FinalEquityTicks  int64                      `json:"final_equity_ticks"`
	Appendix          *strictReceiptAppendix     `json:"appendix"`
	Holdout           *strictReceiptHoldout      `json:"holdout"`
	Provenance        *strictReceiptProvenance   `json:"provenance"`
}

func checkVerifiedReceiptFields(rec VerifiedReceipt, expectedStrategyName string) error {
	expected := strings.TrimSpace(expectedStrategyName)
	if expected == "" {
		return fmt.Errorf("%w: expected strategy name required", ErrInvalidReceipt)
	}
	if rec.Status != "PROVEN_VALID" {
		return fmt.Errorf("%w: status=%q", ErrInvalidReceipt, rec.Status)
	}
	if rec.StrategyName != expected {
		return fmt.Errorf("%w: strategy_name=%q want %q", ErrInvalidReceipt, rec.StrategyName, expected)
	}
	hyp := strings.TrimSpace(rec.HypothesisID)
	if hyp == "" || rec.HypothesisID != hyp {
		return fmt.Errorf("%w: hypothesis_id required", ErrInvalidReceipt)
	}
	if !isNonZeroLowerHex64(rec.PreregSHA256) {
		return fmt.Errorf("%w: prereg_sha256 must be non-zero 64-char lowercase hex", ErrInvalidReceipt)
	}
	if rec.CumulativeTrialsM < 1 {
		return fmt.Errorf("%w: cumulative_trials_m=%d < 1", ErrInvalidReceipt, rec.CumulativeTrialsM)
	}
	if err := checkReceiptPropositions(rec.Propositions); err != nil {
		return err
	}
	if rec.NetExcessTicks <= 0 {
		return fmt.Errorf("%w: net_excess_ticks=%d <= 0", ErrInvalidReceipt, rec.NetExcessTicks)
	}
	if rec.Holdout == nil || !rec.Holdout.Evaluated || rec.Holdout.NetExcessTicks <= 0 {
		return fmt.Errorf("%w: positive evaluated holdout required", ErrInvalidReceipt)
	}
	return nil
}

func checkReceiptPropositions(props []ReceiptProposition) error {
	if len(props) != 4 {
		return fmt.Errorf("%w: propositions count=%d want 4", ErrInvalidReceipt, len(props))
	}
	for i := 0; i < 4; i++ {
		if props[i].Index != i+1 || !props[i].Passed {
			return fmt.Errorf("%w: proposition %d failed or out of sequence", ErrInvalidReceipt, i+1)
		}
	}
	return nil
}

func VerifyProvenReceiptBytes(raw []byte, expectedStrategyName string) (VerifiedReceipt, error) {
	if len(raw) == 0 || len(raw) > MaxReceiptBytes {
		return VerifiedReceipt{}, fmt.Errorf("%w: invalid receipt size %d", ErrInvalidReceipt, len(raw))
	}
	if err := validateStrictReceiptJSON(raw); err != nil {
		return VerifiedReceipt{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	strict, err := decodeStrictReceiptPayload(raw)
	if err != nil {
		return VerifiedReceipt{}, err
	}
	rec, err := buildVerifiedReceipt(strict)
	if err != nil {
		return VerifiedReceipt{}, err
	}
	if err := checkVerifiedReceiptFields(rec, expectedStrategyName); err != nil {
		return VerifiedReceipt{}, err
	}
	if err := checkReceiptProvenance(strict.Provenance, strict.CumulativeTrialsM); err != nil {
		return VerifiedReceipt{}, err
	}
	sum := sha256.Sum256(raw)
	rec.SHA256 = hex.EncodeToString(sum[:])
	rec.verified = true
	return rec, nil
}

func decodeStrictReceiptPayload(raw []byte) (strictReceiptPayload, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var strict strictReceiptPayload
	if err := dec.Decode(&strict); err != nil {
		return strictReceiptPayload{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return strictReceiptPayload{}, fmt.Errorf("%w: unexpected trailing data", ErrInvalidReceipt)
	}
	return strict, nil
}

func buildVerifiedReceipt(strict strictReceiptPayload) (VerifiedReceipt, error) {
	props := make([]ReceiptProposition, len(strict.Propositions))
	for i, p := range strict.Propositions {
		if strings.TrimSpace(p.Counterexample) != "" {
			return VerifiedReceipt{}, fmt.Errorf("%w: proposition %d has non-empty counterexample", ErrInvalidReceipt, i+1)
		}
		props[i] = ReceiptProposition{Index: p.Index, Passed: p.Passed}
	}
	var holdout *ReceiptHoldout
	if strict.Holdout != nil {
		holdout = &ReceiptHoldout{
			Evaluated:      strict.Holdout.Evaluated,
			NetExcessTicks: strict.Holdout.NetExcessTicks,
		}
	}
	return VerifiedReceipt{
		Status:            strict.Status,
		StrategyName:      strict.StrategyName,
		HypothesisID:      strict.HypothesisID,
		PreregSHA256:      strict.PreregSHA256,
		CumulativeTrialsM: strict.CumulativeTrialsM,
		Propositions:      props,
		NetExcessTicks:    strict.NetExcessTicks,
		Holdout:           holdout,
	}, nil
}

func VerifyProvenReceiptFile(path string, expectedStrategyName string) (VerifiedReceipt, error) {
	if strings.TrimSpace(path) == "" {
		return VerifiedReceipt{}, fmt.Errorf("%w: empty receipt path", ErrInvalidReceipt)
	}
	f, err := os.Open(path)
	if err != nil {
		return VerifiedReceipt{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, MaxReceiptBytes+1))
	if err != nil {
		return VerifiedReceipt{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	return VerifyProvenReceiptBytes(raw, expectedStrategyName)
}

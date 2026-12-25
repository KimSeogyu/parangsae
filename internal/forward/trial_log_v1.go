package forward

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

type TrialConfigV1 struct {
	StrategyParams      string `json:"strategy_params"`
	BarSymbols          string `json:"bar_symbols"`
	CostMarket          string `json:"cost_market"`
	BuyFeeBps           int64  `json:"buy_fee_bps"`
	SellFeeBps          int64  `json:"sell_fee_bps"`
	SlippageBps         int64  `json:"slippage_bps"`
	NXTSlippageExtraBps int64  `json:"nxt_slippage_extra_bps"`
	HasSellTaxOverride  bool   `json:"has_sell_tax_override"`
	SellTaxOverrideBps  int64  `json:"sell_tax_override_bps"`
	InitialCashTicks    int64  `json:"initial_cash_ticks"`
	IdleCashRateBps     int64  `json:"idle_cash_rate_bps"`
	LiquidityPolicy     string `json:"liquidity_policy,omitempty"`
	MaxParticipationBps int64  `json:"max_participation_bps"`
	FillDelayBars       int    `json:"fill_delay_bars"`
	AllowShort          bool   `json:"allow_short"`
	ShortCollateralBps  int64  `json:"short_collateral_bps"`
	DefaultBorrowFeeBps int64  `json:"default_borrow_fee_bps"`
	ShortMaturityDays   int    `json:"short_maturity_days"`
	LotAccounting       int    `json:"lot_accounting"`
	HoldoutStart        string `json:"holdout_start"`
}

type TrialRecordV1 struct {
	SchemaVersion       int            `json:"schema_version,omitempty"`
	TrialSeq            int            `json:"trial_seq"`
	PrevSHA256          string         `json:"prev_sha256"`
	HypothesisID        string         `json:"hypothesis_id"`
	StrategyName        string         `json:"strategy_name,omitempty"`
	PreregSHA256        string         `json:"prereg_sha256"`
	DataSHA256          string         `json:"data_sha256"`
	StreamSHA256        string         `json:"stream_sha256,omitempty"`
	CodeVersion         string         `json:"code_version,omitempty"`
	Config              *TrialConfigV1 `json:"config,omitempty"`
	HoldoutSHA256       string         `json:"holdout_sha256,omitempty"`
	HoldoutStreamSHA256 string         `json:"holdout_stream_sha256,omitempty"`
	HoldoutStart        string         `json:"holdout_start,omitempty"`
	HoldoutFirstDate    string         `json:"holdout_first_date,omitempty"`
	HoldoutLastDate     string         `json:"holdout_last_date,omitempty"`
	HoldoutUnlocked     bool           `json:"holdout_unlocked,omitempty"`
	Status              string         `json:"status"`
	Date                string         `json:"date"`
	Notes               string         `json:"notes,omitempty"`
	RecordSHA256        string         `json:"-"`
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

func (l *TrialLog) appendTrialV1Line(line []byte, lineNo int) error {
	if len(l.TrialsV2) > 0 || len(l.ResultsV2) > 0 {
		return fmt.Errorf("%w: line %d v1 record after v2 record", ErrCorruptLedger, lineNo)
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var row TrialRecordV1
	if err := dec.Decode(&row); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	if err := ensureDecoderEOF(dec); err != nil {
		return fmt.Errorf("%w: line %d: %w", ErrCorruptLedger, lineNo, err)
	}
	seq := len(l.TrialsV1) + 1
	if row.PrevSHA256 == "" {
		return brokenChain(lineNo, "lacks prev_sha256 (unchained trial log)")
	}
	if row.TrialSeq != seq || row.PrevSHA256 != l.tip {
		return brokenChain(lineNo, "has trial_seq=%d prev_sha256=%s, want trial_seq=%d prev_sha256=%s", row.TrialSeq, row.PrevSHA256, seq, l.tip)
	}
	row.RecordSHA256 = SHA256Bytes(line)
	l.TrialsV1 = append(l.TrialsV1, row)
	l.tip = row.RecordSHA256
	return nil
}

func isV1HoldoutUnlocked(r TrialRecordV1) bool {
	return r.HoldoutUnlocked || strings.HasPrefix(strings.ToUpper(strings.TrimSpace(r.Status)), "HOLDOUT")
}

func v1HoldoutDigestsMatch(r TrialRecordV1, manifestSHA string) bool {
	if manifestSHA == "" {
		return false
	}
	candidates := [3]string{
		strings.ToLower(strings.TrimSpace(r.HoldoutSHA256)),
		strings.ToLower(strings.TrimSpace(r.HoldoutStreamSHA256)),
		extractStreamDigestFromNotes(r.Notes),
	}
	for _, c := range candidates {
		if c != "" && c == manifestSHA {
			return true
		}
	}
	return false
}

func v1HoldoutWindowOverlaps(r TrialRecordV1, rec TrialRecordV2) bool {
	first := strings.TrimSpace(r.HoldoutFirstDate)
	last := strings.TrimSpace(r.HoldoutLastDate)
	if holdoutDateRangesOverlap(first, last, rec.HoldoutStart, rec.HoldoutEnd) {
		return true
	}
	start := strings.TrimSpace(r.HoldoutStart)
	return start != "" && first == "" && holdoutDateRangesOverlap(start, start, rec.HoldoutStart, rec.HoldoutEnd)
}

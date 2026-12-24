package execution

import (
	"fmt"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type strictReceiptConfig struct {
	StrategyParams      string  `json:"strategy_params"`
	BarSymbols          *string `json:"bar_symbols"`
	CostMarket          string  `json:"cost_market"`
	BuyFeeBps           int64   `json:"buy_fee_bps"`
	SellFeeBps          int64   `json:"sell_fee_bps"`
	SlippageBps         int64   `json:"slippage_bps"`
	NXTSlippageExtraBps int64   `json:"nxt_slippage_extra_bps"`
	HasSellTaxOverride  bool    `json:"has_sell_tax_override"`
	SellTaxOverrideBps  int64   `json:"sell_tax_override_bps"`
	InitialCashTicks    int64   `json:"initial_cash_ticks"`
	IdleCashRateBps     int64   `json:"idle_cash_rate_bps"`
	LiquidityPolicy     string  `json:"liquidity_policy,omitempty"`
	MaxParticipationBps int64   `json:"max_participation_bps"`
	FillDelayBars       int     `json:"fill_delay_bars"`
	AllowShort          bool    `json:"allow_short"`
	ShortCollateralBps  int64   `json:"short_collateral_bps"`
	DefaultBorrowFeeBps int64   `json:"default_borrow_fee_bps"`
	ShortMaturityDays   int     `json:"short_maturity_days"`
	LotAccounting       int     `json:"lot_accounting"`
	HoldoutStart        string  `json:"holdout_start"`
}

type strictReceiptTrialLog struct {
	Seq          int    `json:"seq"`
	RecordSHA256 string `json:"record_sha256"`
	Canonical    bool   `json:"canonical"`
}

type strictReceiptProvenance struct {
	CodeVersion            string                 `json:"code_version"`
	DataSHA256             string                 `json:"data_sha256"`
	StreamSHA256           string                 `json:"stream_sha256"`
	QuarantinedDisclosures uint                   `json:"quarantined_disclosures"`
	HoldoutStreamSHA256    string                 `json:"holdout_stream_sha256"`
	Config                 *strictReceiptConfig   `json:"config"`
	TrialLog               *strictReceiptTrialLog `json:"trial_log"`
}

func checkReceiptProvenance(p *strictReceiptProvenance, cumulativeTrialsM int) error {
	if p == nil {
		return fmt.Errorf("%w: provenance block required", ErrInvalidReceipt)
	}
	if p.CodeVersion != CourtCodeVersion {
		return fmt.Errorf("%w: provenance.code_version=%q want %q", ErrInvalidReceipt, p.CodeVersion, CourtCodeVersion)
	}
	if err := checkProvenanceDigests(p); err != nil {
		return err
	}
	if err := checkProvenanceConfig(p.Config); err != nil {
		return err
	}
	return checkProvenanceTrialLog(p.TrialLog, cumulativeTrialsM)
}

func checkProvenanceDigests(p *strictReceiptProvenance) error {
	digests := [...]struct{ field, value string }{
		{field: "data_sha256", value: p.DataSHA256},
		{field: "stream_sha256", value: p.StreamSHA256},
		{field: "holdout_stream_sha256", value: p.HoldoutStreamSHA256},
	}
	for _, d := range digests {
		if !isNonZeroLowerHex64(d.value) {
			return fmt.Errorf("%w: provenance.%s must be non-zero 64-char lowercase hex", ErrInvalidReceipt, d.field)
		}
	}
	return nil
}

func checkProvenanceConfig(c *strictReceiptConfig) error {
	if c == nil {
		return fmt.Errorf("%w: provenance.config required", ErrInvalidReceipt)
	}
	if strings.TrimSpace(c.StrategyParams) == "" || strings.TrimSpace(c.CostMarket) == "" {
		return fmt.Errorf("%w: provenance.config strategy_params and cost_market required", ErrInvalidReceipt)
	}
	if c.InitialCashTicks <= 0 {
		return fmt.Errorf("%w: provenance.config.initial_cash_ticks=%d <= 0", ErrInvalidReceipt, c.InitialCashTicks)
	}
	if c.IdleCashRateBps < 0 {
		return fmt.Errorf("%w: provenance.config.idle_cash_rate_bps=%d < 0", ErrInvalidReceipt, c.IdleCashRateBps)
	}
	switch c.LiquidityPolicy {
	case "", "volume_cap", "etf_lp":
	default:
		return fmt.Errorf("%w: provenance.config.liquidity_policy=%q invalid", ErrInvalidReceipt, c.LiquidityPolicy)
	}
	if c.MaxParticipationBps < 0 || c.MaxParticipationBps > fixed.BpsDenom {
		return fmt.Errorf("%w: provenance.config.max_participation_bps=%d outside [0,%d]", ErrInvalidReceipt, c.MaxParticipationBps, fixed.BpsDenom)
	}
	if c.FillDelayBars < 1 {
		return fmt.Errorf("%w: provenance.config.fill_delay_bars=%d < 1", ErrInvalidReceipt, c.FillDelayBars)
	}
	if _, err := time.Parse(time.DateOnly, c.HoldoutStart); err != nil {
		return fmt.Errorf("%w: provenance.config.holdout_start=%q is not YYYY-MM-DD", ErrInvalidReceipt, c.HoldoutStart)
	}
	return nil
}

func checkProvenanceTrialLog(a *strictReceiptTrialLog, cumulativeTrialsM int) error {
	if a == nil {
		return fmt.Errorf("%w: provenance.trial_log anchor required", ErrInvalidReceipt)
	}
	if !a.Canonical {
		return fmt.Errorf("%w: provenance.trial_log.canonical=false: holdout proof must come from the canonical trial log", ErrInvalidReceipt)
	}
	if a.Seq < 1 || a.Seq != cumulativeTrialsM {
		return fmt.Errorf("%w: provenance.trial_log.seq=%d must equal cumulative_trials_m=%d", ErrInvalidReceipt, a.Seq, cumulativeTrialsM)
	}
	if !isNonZeroLowerHex64(a.RecordSHA256) {
		return fmt.Errorf("%w: provenance.trial_log.record_sha256 must be non-zero 64-char lowercase hex", ErrInvalidReceipt)
	}
	return nil
}

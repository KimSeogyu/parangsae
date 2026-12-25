package forward

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type ReceiptMetrics struct {
	FinalEquity string `json:"final_equity"`
	NetExcess   string `json:"net_excess"`
	RFEnd       string `json:"rf_end"`
	Sharpe      string `json:"sharpe"`
	DSR         string `json:"dsr"`
	MaxDrawdown string `json:"max_drawdown"`
	WinRate     string `json:"win_rate"`
	PnLHHI      string `json:"pnl_hhi"`
	TradeCount  int    `json:"trade_count"`
	FillCount   int    `json:"fill_count"`
}

type BetaAuditMetrics struct {
	RawAnnualSharpe    string `json:"raw_annual_sharpe"`
	ExcessAnnualSharpe string `json:"excess_annual_sharpe"`
	TotalReturn        string `json:"total_return"`
	CAGR               string `json:"cagr"`
	AnnualVol          string `json:"annual_vol"`
	BenchmarkSymbol    string `json:"benchmark_symbol"`
	BenchmarkCAGR      string `json:"benchmark_cagr"`
	BenchmarkSharpe    string `json:"benchmark_sharpe"`
	TrackingError      string `json:"tracking_error"`
	InformationRatio   string `json:"information_ratio"`
	Beta               string `json:"beta"`
	MaxDrawdown        string `json:"max_drawdown"`
	Turnover           string `json:"turnover"`
	RejectedCount      int    `json:"rejected_count"`
	ZeroFillReason     string `json:"zero_fill_reason"`
}

type PropositionSummary struct {
	ID             string `json:"id"`
	Passed         bool   `json:"passed"`
	Summary        string `json:"summary"`
	Counterexample string `json:"counterexample"`
}

type TrialLogAnchor struct {
	TrialSeq     int    `json:"trial_seq"`
	RecordSHA256 string `json:"record_sha256"`
	Canonical    bool   `json:"canonical"`
}

type JudgedCostFloors struct {
	QuoteAsset                    spec.AssetID               `json:"quote_asset"`
	MarginAsset                   spec.AssetID               `json:"margin_asset"`
	SettlementCycle               spec.SettlementCycle       `json:"settlement_cycle"`
	MakerFeeBps                   fixed.Bps                  `json:"maker_fee_bps"`
	TakerFeeBps                   fixed.Bps                  `json:"taker_fee_bps"`
	SlippageBps                   fixed.Bps                  `json:"slippage_bps"`
	NXTSlippageExtraBps           fixed.Bps                  `json:"nxt_slippage_extra_bps"`
	DefaultBorrowFeeBps           fixed.Bps                  `json:"default_borrow_fee_bps"`
	MinEffectiveSellTaxBps        fixed.Bps                  `json:"min_effective_sell_tax_bps"`
	DividendWithholdingTaxBps     fixed.Bps                  `json:"dividend_withholding_tax_bps"`
	AllowShort                    bool                       `json:"allow_short"`
	ShortInitialMarginBps         fixed.Bps                  `json:"short_initial_margin_bps"`
	ShortMaintenanceCollateralBps fixed.SignedBps            `json:"short_maintenance_collateral_bps"`
	ShortMaturityDays             int                        `json:"short_maturity_days"`
	CollateralHaircutBps          fixed.Bps                  `json:"collateral_haircut_bps"`
	MarginCollateralHaircutBps    map[spec.AssetID]fixed.Bps `json:"margin_collateral_haircut_bps"`
	MarginMode                    spec.MarginMode            `json:"margin_mode"`
	FundingIntervalDuration       string                     `json:"funding_interval_duration"`
	ExecutionCalendar             string                     `json:"execution_calendar"`
	UnderlyingReferenceCalendar   string                     `json:"underlying_reference_calendar,omitempty"`
	MarginTierSnapshots           [][]spec.MarginTier        `json:"margin_tier_snapshots"`
}

type ReceiptCostModel struct {
	FeeBpsSource         string                                 `json:"fee_bps_source"`
	SlippageModel        string                                 `json:"slippage_model"`
	BorrowFeeSource      string                                 `json:"borrow_fee_source"`
	FundingMultiplier    int                                    `json:"funding_multiplier"`
	JudgedCostFloors     map[spec.InstrumentID]JudgedCostFloors `json:"judged_cost_floors"`
	JudgedTemplateFloors map[string]JudgedCostFloors            `json:"judged_template_floors"`
}

type ExpectedCodeVersions struct {
	Court     string
	Strategy  string
	AssetSpec string
}

type Keyring struct {
	SchemaVersion int            `json:"schema_version"`
	Keys          []KeyringEntry `json:"keys"`
}

type KeyringEntry struct {
	KeyID        string  `json:"key_id"`
	PubKeyBase64 string  `json:"pubkey_base64"`
	CreatedAt    string  `json:"created_at"`
	RevokedAt    *string `json:"revoked_at"`
}

type TrialLogCheckpoint struct {
	PrefixBytes  int64  `json:"prefix_bytes"`
	PrefixSHA256 string `json:"prefix_sha256"`
}

type VerifiedReceiptV2 struct {
	Payload       ReceiptPayloadV2
	PayloadSHA256 string
	KeyID         string
}

type SignedReceiptV2 struct {
	SchemaVersion   int              `json:"schema_version"`
	Payload         ReceiptPayloadV2 `json:"payload"`
	SignatureBase64 string           `json:"signature_base64,omitempty"`
}

type ReceiptPayloadV2 struct {
	Track                   string                                 `json:"track"`
	VerdictStatus           string                                 `json:"verdict_status"`
	PropositionsPassed      []string                               `json:"propositions_passed"`
	Propositions            []PropositionSummary                   `json:"propositions"`
	Metrics                 ReceiptMetrics                         `json:"metrics"`
	HoldoutMetrics          *ReceiptMetrics                        `json:"holdout_metrics"`
	AuditMetrics            *BetaAuditMetrics                      `json:"audit_metrics"`
	CumulativeTrialsM       int                                    `json:"cumulative_trials_m"`
	HypothesisID            string                                 `json:"hypothesis_id"`
	StrategyID              string                                 `json:"strategy_id"`
	SelectsByFilings        bool                                   `json:"selects_by_filings"`
	CanonicalSpecSHA256     string                                 `json:"canonical_spec_sha256"`
	CourtCodeVersion        string                                 `json:"court_code_version"`
	StrategyCodeSHA256      string                                 `json:"strategy_code_sha256"`
	AssetSpecCodeSHA256     string                                 `json:"asset_spec_code_sha256"`
	PreregSHA256            string                                 `json:"prereg_sha256"`
	DevManifestSHA256       string                                 `json:"dev_manifest_sha256"`
	HoldoutManifestSHA256   string                                 `json:"holdout_manifest_sha256"`
	TrialLogAnchor          *TrialLogAnchor                        `json:"trial_log_anchor"`
	UniverseSpecSHA256      string                                 `json:"universe_spec_sha256"`
	AssetClass              spec.AssetClass                        `json:"asset_class"`
	Universe                []spec.InstrumentID                    `json:"universe"`
	InstrumentRealms        map[spec.InstrumentID]spec.Realm       `json:"instrument_realms"`
	InitialCapital          map[spec.Realm]map[spec.AssetID]string `json:"initial_capital"`
	InitialCapitalReporting string                                 `json:"initial_capital_reporting"`
	ReportingCurrency       spec.AssetID                           `json:"reporting_currency"`
	BarInterval             string                                 `json:"bar_interval"`
	EvalReturnInterval      spec.ReturnInterval                    `json:"eval_return_interval"`
	LiquidityPolicy         spec.LiquidityPolicy                   `json:"liquidity_policy"`
	MaxParticipationBps     fixed.Bps                              `json:"max_participation_bps"`
	CostModel               ReceiptCostModel                       `json:"cost_model"`
	QuarantinedDisclosures  []QuarantinedDisclosureMeta            `json:"quarantined_disclosures"`
	HoldoutStart            string                                 `json:"holdout_start"`
	HoldoutEnd              string                                 `json:"holdout_end"`
	KeyID                   string                                 `json:"key_id,omitempty"`
	IssuedAt                string                                 `json:"issued_at,omitempty"`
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

func parseStrictSignedReceipt(raw []byte) (SignedReceiptV2, error) {
	if len(raw) == 0 || len(raw) > MaxReceiptBytes {
		return SignedReceiptV2{}, fmt.Errorf("%w: invalid receipt size %d", ErrInvalidReceipt, len(raw))
	}
	if err := validateStrictReceiptJSON(raw); err != nil {
		return SignedReceiptV2{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var signed SignedReceiptV2
	if err := dec.Decode(&signed); err != nil {
		return SignedReceiptV2{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	if err := ensureDecoderEOF(dec); err != nil {
		return SignedReceiptV2{}, fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	return signed, nil
}

func checkReceiptPayload(p ReceiptPayloadV2, expected ExpectedCodeVersions) error {
	if err := checkReceiptStatusAndVersions(p, expected); err != nil {
		return err
	}
	if err := checkReceiptIdentityAndHashes(p); err != nil {
		return err
	}
	if err := checkReceiptPropositionsV2(p.Propositions, p.PropositionsPassed); err != nil {
		return err
	}
	return checkReceiptMetricsAndWindow(p)
}

func checkReceiptStatusAndVersions(p ReceiptPayloadV2, expected ExpectedCodeVersions) error {
	if p.Track != "alpha" || p.VerdictStatus != "PROVEN_VALID" {
		return fmt.Errorf("%w: track=%q verdict_status=%q", ErrInvalidReceipt, p.Track, p.VerdictStatus)
	}
	if p.LiquidityPolicy != spec.LiquidityVolumeCap {
		return fmt.Errorf("%w: liquidity_policy=%q", ErrInvalidReceipt, p.LiquidityPolicy)
	}
	if expected.Court == "" || !isNonZeroLowerHex64(p.CourtCodeVersion) || p.CourtCodeVersion != expected.Court {
		return fmt.Errorf("%w: court_code_version=%q want %q", ErrCodeVersionMismatch, p.CourtCodeVersion, expected.Court)
	}
	if expected.Strategy == "" || !isNonZeroLowerHex64(p.StrategyCodeSHA256) || p.StrategyCodeSHA256 != expected.Strategy {
		return fmt.Errorf("%w: strategy_code_sha256=%q want %q", ErrCodeVersionMismatch, p.StrategyCodeSHA256, expected.Strategy)
	}
	if p.AssetSpecCodeSHA256 != expected.AssetSpec {
		return fmt.Errorf("%w: asset_spec_code_sha256=%q want %q", ErrCodeVersionMismatch, p.AssetSpecCodeSHA256, expected.AssetSpec)
	}
	if p.AssetSpecCodeSHA256 != "" && !isNonZeroLowerHex64(p.AssetSpecCodeSHA256) {
		return fmt.Errorf("%w: invalid asset_spec_code_sha256 %q", ErrCodeVersionMismatch, p.AssetSpecCodeSHA256)
	}
	return nil
}

func checkReceiptIdentityAndHashes(p ReceiptPayloadV2) error {
	if strings.TrimSpace(p.HypothesisID) == "" || p.HypothesisID != strings.TrimSpace(p.HypothesisID) {
		return fmt.Errorf("%w: invalid hypothesis_id", ErrInvalidReceipt)
	}
	if strings.TrimSpace(p.StrategyID) == "" || p.StrategyID != strings.TrimSpace(p.StrategyID) {
		return fmt.Errorf("%w: invalid strategy_id", ErrInvalidReceipt)
	}
	if !p.AssetClass.Valid() || p.AssetClass == spec.AssetUSEquity {
		return fmt.Errorf("%w: invalid asset_class %q", ErrInvalidReceipt, p.AssetClass)
	}
	for _, h := range [5]string{p.PreregSHA256, p.DevManifestSHA256, p.HoldoutManifestSHA256, p.CanonicalSpecSHA256, p.UniverseSpecSHA256} {
		if !isNonZeroLowerHex64(h) {
			return fmt.Errorf("%w: non-zero 64-hex digest required", ErrInvalidReceipt)
		}
	}
	if p.CumulativeTrialsM < 1 || p.TrialLogAnchor == nil || !p.TrialLogAnchor.Canonical || p.TrialLogAnchor.TrialSeq < 1 || !isNonZeroLowerHex64(p.TrialLogAnchor.RecordSHA256) {
		return fmt.Errorf("%w: valid canonical trial_log_anchor and cumulative_trials_m required", ErrInvalidReceipt)
	}
	return nil
}

func checkReceiptPropositionsV2(props []PropositionSummary, passed []string) error {
	if len(props) != 4 || len(passed) != 4 {
		return fmt.Errorf("%w: 4 passed propositions required", ErrInvalidReceipt)
	}
	for i := range 4 {
		wantID := fmt.Sprintf("P%d", i+1)
		if props[i].ID != wantID || !props[i].Passed || strings.TrimSpace(props[i].Counterexample) != "" || passed[i] != wantID {
			return fmt.Errorf("%w: proposition %s failed or invalid", ErrInvalidReceipt, wantID)
		}
	}
	return nil
}

func checkReceiptMetricsAndWindow(p ReceiptPayloadV2) error {
	if p.AuditMetrics != nil || p.HoldoutMetrics == nil || p.HoldoutMetrics.FillCount <= 0 {
		return fmt.Errorf("%w: evaluated holdout metrics with positive fill_count required", ErrInvalidReceipt)
	}
	if err := requirePositiveDecimal(p.Metrics.FinalEquity, "metrics.final_equity"); err != nil {
		return err
	}
	if err := requirePositiveDecimal(p.Metrics.NetExcess, "metrics.net_excess"); err != nil {
		return err
	}
	if err := requirePositiveDecimal(p.HoldoutMetrics.FinalEquity, "holdout_metrics.final_equity"); err != nil {
		return err
	}
	if err := requirePositiveDecimal(p.HoldoutMetrics.NetExcess, "holdout_metrics.net_excess"); err != nil {
		return err
	}
	if p.ReportingCurrency == "" || (p.EvalReturnInterval != spec.ReturnInterval1D && p.EvalReturnInterval != spec.ReturnInterval1H) {
		return fmt.Errorf("%w: invalid reporting_currency or eval_return_interval", ErrInvalidReceipt)
	}
	if _, _, err := validateHoldoutWindow(p.HoldoutStart, p.HoldoutEnd); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidReceipt, err)
	}
	return nil
}

func requirePositiveDecimal(raw, label string) error {
	v, err := fixed.ParseInt128(raw)
	if err != nil || v.Sign() <= 0 {
		return fmt.Errorf("%w: %s must be > 0, got %q", ErrInvalidReceipt, label, raw)
	}
	return nil
}

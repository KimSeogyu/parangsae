package spec

import (
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type listingsFile struct {
	SchemaVersion int           `json:"schema_version"`
	Listings      []ListingSpec `json:"listings"`
}

type TickBand struct {
	MinPrice fixed.Int128 `json:"min_price"`
	TickSize fixed.Int128 `json:"tick_size"`
}

type MarginTier struct {
	MaxNotional       fixed.Int128 `json:"max_notional"`
	IMRBps            fixed.Bps    `json:"imr_bps"`
	MMRBps            fixed.Bps    `json:"mmr_bps"`
	IMDeduction       fixed.Int128 `json:"im_deduction,omitempty"`
	MaintenanceAmount fixed.Int128 `json:"maintenance_amount"`
	MaxLeverage       fixed.Int128 `json:"max_leverage"`
}

type ListingSpec struct {
	InstrumentID                  InstrumentID    `json:"instrument_id"`
	Board                         Board           `json:"board"`
	EffectiveFrom                 string          `json:"effective_from"`
	EffectiveTo                   string          `json:"effective_to"`
	TickTable                     []TickBand      `json:"tick_table"`
	LotStep                       fixed.Int128    `json:"lot_step"`
	MinNotional                   fixed.Int128    `json:"min_notional"`
	QuoteAsset                    AssetID         `json:"quote_asset"`
	MarginAsset                   AssetID         `json:"margin_asset"`
	MarginMode                    MarginMode      `json:"margin_mode"`
	MakerFeeBps                   fixed.Bps       `json:"maker_fee_bps"`
	TakerFeeBps                   fixed.Bps       `json:"taker_fee_bps"`
	SlippageBps                   fixed.Bps       `json:"slippage_bps"`
	NXTSlippageExtraBps           fixed.Bps       `json:"nxt_slippage_extra_bps"`
	SellTaxSchedule               string          `json:"sell_tax_schedule"`
	SellTaxBps                    fixed.Bps       `json:"sell_tax_bps"`
	DividendWithholdingTaxBps     fixed.Bps       `json:"dividend_withholding_tax_bps"`
	AllowShort                    bool            `json:"allow_short"`
	ShortInitialMarginBps         fixed.Bps       `json:"short_initial_margin_bps"`
	ShortMaintenanceCollateralBps fixed.SignedBps `json:"short_maintenance_collateral_bps"`
	ShortMaturityDays             int             `json:"short_maturity_days"`
	DefaultBorrowFeeBps           fixed.Bps       `json:"default_borrow_fee_bps"`
	FundingIntervalDuration       string          `json:"funding_interval_duration"`
	MarkOracleSource              string          `json:"mark_oracle_source"`
	MaxMarkStalenessDuration      string          `json:"max_mark_staleness_duration"`
	MaxMarkStalenessSessions      int             `json:"max_mark_staleness_sessions"`
	MarginTiers                   []MarginTier    `json:"margin_tiers"`
	CollateralHaircutBps          fixed.Bps       `json:"collateral_haircut_bps"`
	ExecutionCalendar             string          `json:"execution_calendar,omitempty"`
	UnderlyingReferenceCalendar   string          `json:"underlying_reference_calendar"`
}

type effectiveSpan struct {
	listing ListingSpec
	fromUs  int64
	toUs    int64
	hasTo   bool
}

func parseEffectiveWindow(fromRaw, toRaw string) (effectiveSpan, error) {
	if fromRaw == "" {
		return effectiveSpan{}, fmt.Errorf("spec: effective_from required")
	}
	fromT, err := time.Parse(time.RFC3339Nano, fromRaw)
	if err != nil {
		return effectiveSpan{}, fmt.Errorf("spec: invalid effective_from %q: %w", fromRaw, err)
	}
	span := effectiveSpan{fromUs: fromT.UTC().UnixMicro()}
	if toRaw == "" {
		return span, nil
	}
	toT, err := time.Parse(time.RFC3339Nano, toRaw)
	if err != nil {
		return effectiveSpan{}, fmt.Errorf("spec: invalid effective_to %q: %w", toRaw, err)
	}
	if !toT.After(fromT) {
		return effectiveSpan{}, fmt.Errorf("spec: effective_to %q must follow effective_from %q", toRaw, fromRaw)
	}
	span.toUs = toT.UTC().UnixMicro()
	span.hasTo = true
	return span, nil
}

func validateTickTable(bands []TickBand) error {
	if len(bands) == 0 {
		return fmt.Errorf("spec: tick_table required")
	}
	if bands[0].MinPrice.Sign() < 0 {
		return fmt.Errorf("spec: negative tick_table min_price")
	}
	for i, b := range bands {
		if b.TickSize.Sign() <= 0 {
			return fmt.Errorf("spec: tick_size must be > 0")
		}
		if i > 0 && b.MinPrice.Cmp(bands[i-1].MinPrice) <= 0 {
			return fmt.Errorf("spec: tick_table min_price must strictly increase")
		}
	}
	return nil
}

func validateMarginTiers(tiers []MarginTier, isPerp bool) error {
	if isPerp && len(tiers) == 0 {
		return fmt.Errorf("spec: margin_tiers required for perp")
	}
	for i, tier := range tiers {
		if err := validateMarginTier(tier); err != nil {
			return err
		}
		if i > 0 && tier.MaxNotional.Cmp(tiers[i-1].MaxNotional) <= 0 {
			return fmt.Errorf("spec: margin_tiers max_notional must strictly increase")
		}
	}
	return nil
}

func validateMarginTier(tier MarginTier) error {
	if err := validateBps(tier.IMRBps); err != nil {
		return fmt.Errorf("spec: margin tier imr_bps: %w", err)
	}
	if err := validateBps(tier.MMRBps); err != nil {
		return fmt.Errorf("spec: margin tier mmr_bps: %w", err)
	}
	if tier.IMRBps.Int64() < tier.MMRBps.Int64() {
		return fmt.Errorf("spec: margin tier imr_bps < mmr_bps")
	}
	if tier.MaxNotional.Sign() <= 0 || tier.MaxLeverage.Sign() <= 0 {
		return fmt.Errorf("spec: margin tier max_notional and max_leverage must be > 0")
	}
	if tier.IMDeduction.Sign() < 0 || tier.MaintenanceAmount.Sign() < 0 {
		return fmt.Errorf("spec: margin tier deduction and maintenance_amount must be >= 0")
	}
	return nil
}

func validateListingBps(l ListingSpec) error {
	fields := [9]fixed.Bps{
		l.MakerFeeBps,
		l.TakerFeeBps,
		l.SlippageBps,
		l.NXTSlippageExtraBps,
		l.SellTaxBps,
		l.DividendWithholdingTaxBps,
		l.ShortInitialMarginBps,
		l.DefaultBorrowFeeBps,
		l.CollateralHaircutBps,
	}
	for _, b := range fields {
		if err := validateBps(b); err != nil {
			return fmt.Errorf("spec: listing %s: %w", l.InstrumentID, err)
		}
	}
	return nil
}

func validateListingShortAndTax(l ListingSpec) error {
	switch l.SellTaxSchedule {
	case "none", "krx_equity_statutory", "fixed":
	default:
		return fmt.Errorf("spec: invalid sell_tax_schedule %q for %s", l.SellTaxSchedule, l.InstrumentID)
	}
	if l.AllowShort {
		if l.ShortMaintenanceCollateralBps.Int64() < fixed.BpsDenom {
			return fmt.Errorf("spec: short_maintenance_collateral_bps must be >= %d for %s", fixed.BpsDenom, l.InstrumentID)
		}
		if l.InstrumentID.MarketType != MarketPerp && (l.ShortMaturityDays < 1 || l.ShortMaturityDays > 365) {
			return fmt.Errorf("spec: short_maturity_days out of [1, 365] for %s", l.InstrumentID)
		}
		return nil
	}
	if l.ShortMaturityDays < 0 {
		return fmt.Errorf("spec: negative short_maturity_days for %s", l.InstrumentID)
	}
	return nil
}

func validateListingDurations(l ListingSpec) error {
	if l.InstrumentID.MarketType == MarketPerp {
		if err := validatePositiveDuration(l.FundingIntervalDuration, false); err != nil {
			return fmt.Errorf("spec: perp %s funding_interval_duration: %w", l.InstrumentID, err)
		}
	} else if l.FundingIntervalDuration != "" {
		return fmt.Errorf("spec: non-perp %s must have empty funding_interval_duration", l.InstrumentID)
	}
	if err := validateListingMarkStaleness(l); err != nil {
		return err
	}
	return validateListingCalendars(l)
}

func validateListingMarkStaleness(l ListingSpec) error {
	if l.MaxMarkStalenessDuration == "" {
		if l.MaxMarkStalenessSessions <= 0 {
			return fmt.Errorf("spec: max_mark_staleness_sessions must be > 0 when duration is empty for %s", l.InstrumentID)
		}
		return nil
	}
	if err := validatePositiveDuration(l.MaxMarkStalenessDuration, false); err != nil {
		return fmt.Errorf("spec: %s max_mark_staleness_duration: %w", l.InstrumentID, err)
	}
	if l.MaxMarkStalenessSessions < 0 {
		return fmt.Errorf("spec: negative max_mark_staleness_sessions for %s", l.InstrumentID)
	}
	return nil
}

func validateListingCalendars(l ListingSpec) error {
	if l.ExecutionCalendar != "" {
		if _, err := CalendarByName(l.ExecutionCalendar); err != nil {
			return fmt.Errorf("spec: listing %s execution_calendar: %w", l.InstrumentID, err)
		}
	}
	if _, err := CalendarByName(l.UnderlyingReferenceCalendar); err != nil {
		return fmt.Errorf("spec: listing %s underlying_reference_calendar: %w", l.InstrumentID, err)
	}
	return nil
}

func validateListingSpec(l ListingSpec, v VenueSpec) (effectiveSpan, error) {
	if err := validateListingIdentity(l); err != nil {
		return effectiveSpan{}, err
	}
	if err := validateListingAssets(l, v); err != nil {
		return effectiveSpan{}, err
	}
	if err := validateListingBps(l); err != nil {
		return effectiveSpan{}, err
	}
	if err := validateListingShortAndTax(l); err != nil {
		return effectiveSpan{}, err
	}
	if err := validateListingDurations(l); err != nil {
		return effectiveSpan{}, err
	}
	if err := validateMarginTiers(l.MarginTiers, l.InstrumentID.MarketType == MarketPerp); err != nil {
		return effectiveSpan{}, err
	}
	span, err := parseEffectiveWindow(l.EffectiveFrom, l.EffectiveTo)
	if err != nil {
		return effectiveSpan{}, err
	}
	span.listing = l
	return span, nil
}

func validateListingIdentity(l ListingSpec) error {
	if err := l.InstrumentID.Validate(); err != nil {
		return err
	}
	if !l.Board.Valid() {
		return fmt.Errorf("spec: invalid board %q for listing %s", l.Board, l.InstrumentID)
	}
	if l.InstrumentID.NativeSymbol == "*" && !isKRXWildcard(l.InstrumentID, l.Board) {
		return fmt.Errorf("spec: wildcard listing %s with board %s forbidden", l.InstrumentID, l.Board)
	}
	return validateTickTable(l.TickTable)
}

func validateListingAssets(l ListingSpec, v VenueSpec) error {
	if l.LotStep.Sign() <= 0 || l.MinNotional.Sign() < 0 {
		return fmt.Errorf("spec: invalid lot_step or min_notional for %s", l.InstrumentID)
	}
	if l.QuoteAsset == "" || l.MarginAsset == "" || !l.MarginMode.Valid() {
		return fmt.Errorf("spec: invalid quote/margin asset or margin_mode for %s", l.InstrumentID)
	}
	if l.InstrumentID.MarketType == MarketPerp && l.MarginAsset != l.QuoteAsset {
		return fmt.Errorf("spec: linear perp %s requires margin_asset == quote_asset", l.InstrumentID)
	}
	if l.MarginMode == MarginIsolated && v.DefaultFeeAsset != "" && v.DefaultFeeAsset != l.MarginAsset {
		return fmt.Errorf("spec: isolated listing %s fee asset mismatch", l.InstrumentID)
	}
	return nil
}

package spec

import (
	"fmt"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type venuesFile struct {
	SchemaVersion int         `json:"schema_version"`
	Venues        []VenueSpec `json:"venues"`
}

type EndpointSpec struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Path   string `json:"path"`
}

type RolloverRule struct {
	Timezone string `json:"timezone"`
	Hour     int    `json:"hour"`
	Minute   int    `json:"minute"`
}

type VenueSpec struct {
	VenueID                      VenueID                `json:"venue_id"`
	ProtocolClass                ProtocolClass          `json:"protocol_class"`
	SettlementCycle              SettlementCycle        `json:"settlement_cycle"`
	DefaultFeeAsset              AssetID                `json:"default_fee_asset"`
	AllowThirdPartyFeeAsset      bool                   `json:"allow_third_party_fee_asset"`
	AccountBaseCurrency          AssetID                `json:"account_base_currency"`
	MarginCollateralHaircutBps   map[AssetID]fixed.Bps  `json:"margin_collateral_haircut_bps"`
	MarketOrderReserveBufferBps  fixed.Bps              `json:"market_order_reserve_buffer_bps"`
	MaxFXStalenessDuration       string                 `json:"max_fx_staleness_duration"`
	MaxFXStalenessSessions       int                    `json:"max_fx_staleness_sessions"`
	MaxFeedSilence               string                 `json:"max_feed_silence"`
	MaxMarkJumpBps               fixed.Bps              `json:"max_mark_jump_bps"`
	ExecutionCalendar            string                 `json:"execution_calendar"`
	RolloverRule                 RolloverRule           `json:"rollover_rule"`
	AllowedTIFs                  []TimeInForce          `json:"allowed_tifs"`
	RiskFreeRateBpsByCurrency    map[AssetID]fixed.Bps  `json:"risk_free_rate_bps_by_currency"`
	AllowedEndpointsByEnv        map[Env][]EndpointSpec `json:"allowed_endpoints_by_env"`
	ReadOrAuthPostEndpointsByEnv map[Env][]EndpointSpec `json:"read_or_auth_post_endpoints_by_env"`
}

func HaircutOrDefault(haircuts map[AssetID]fixed.Bps, asset AssetID) fixed.Bps {
	if b, ok := haircuts[asset]; ok {
		return b
	}
	return fixed.BpsFull
}

func validateBps(b fixed.Bps) error {
	v := b.Int64()
	if v < 0 || v > fixed.BpsDenom {
		return fmt.Errorf("%w: %d", fixed.ErrInvalidBps, v)
	}
	return nil
}

func validateBpsMap(m map[AssetID]fixed.Bps) error {
	for asset, b := range m {
		if asset == "" {
			return fmt.Errorf("spec: empty asset key in bps map")
		}
		if err := validateBps(b); err != nil {
			return fmt.Errorf("spec: bps for %s: %w", asset, err)
		}
	}
	return nil
}

func validateEndpointsByEnv(epMap map[Env][]EndpointSpec) error {
	for env, eps := range epMap {
		if !env.Valid() {
			return fmt.Errorf("spec: invalid endpoint env %q", env)
		}
		for _, ep := range eps {
			if ep.Scheme == "" || ep.Host == "" || !strings.HasPrefix(ep.Path, "/") ||
				strings.ContainsAny(ep.Path, "?#") || strings.Contains(ep.Path, "..") {
				return fmt.Errorf("spec: invalid endpoint %+v for env %s", ep, env)
			}
		}
	}
	return nil
}

func validatePositiveDuration(raw string, allowEmpty bool) error {
	if raw == "" {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("spec: duration required")
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return fmt.Errorf("spec: invalid positive duration %q", raw)
	}
	return nil
}

func validateVenueSpec(v VenueSpec) error {
	if err := validateVenueCore(v); err != nil {
		return err
	}
	if err := validateVenueStaleness(v); err != nil {
		return err
	}
	if err := validateVenueTIFs(v); err != nil {
		return err
	}
	if err := validateEndpointsByEnv(v.AllowedEndpointsByEnv); err != nil {
		return err
	}
	return validateEndpointsByEnv(v.ReadOrAuthPostEndpointsByEnv)
}

func validateVenueCore(v VenueSpec) error {
	if hasForbiddenPathComponent(string(v.VenueID)) {
		return fmt.Errorf("spec: invalid venue_id %q", v.VenueID)
	}
	if !v.ProtocolClass.Valid() {
		return fmt.Errorf("spec: invalid protocol_class %q for %s", v.ProtocolClass, v.VenueID)
	}
	if !v.SettlementCycle.Valid() {
		return fmt.Errorf("spec: invalid settlement_cycle %q for %s", v.SettlementCycle, v.VenueID)
	}
	if v.AccountBaseCurrency == "" {
		return fmt.Errorf("spec: empty account_base_currency for %s", v.VenueID)
	}
	if err := validateBps(v.MarketOrderReserveBufferBps); err != nil {
		return fmt.Errorf("spec: market_order_reserve_buffer_bps for %s: %w", v.VenueID, err)
	}
	if err := validateBps(v.MaxMarkJumpBps); err != nil {
		return fmt.Errorf("spec: max_mark_jump_bps for %s: %w", v.VenueID, err)
	}
	if err := validateBpsMap(v.MarginCollateralHaircutBps); err != nil {
		return err
	}
	return validateBpsMap(v.RiskFreeRateBpsByCurrency)
}

func validateVenueStaleness(v VenueSpec) error {
	if v.MaxFXStalenessDuration == "" {
		if v.MaxFXStalenessSessions <= 0 {
			return fmt.Errorf("spec: max_fx_staleness_sessions must be > 0 when duration is empty for %s", v.VenueID)
		}
	} else {
		if err := validatePositiveDuration(v.MaxFXStalenessDuration, false); err != nil {
			return fmt.Errorf("spec: max_fx_staleness_duration for %s: %w", v.VenueID, err)
		}
		if v.MaxFXStalenessSessions < 0 {
			return fmt.Errorf("spec: negative max_fx_staleness_sessions for %s", v.VenueID)
		}
	}
	if err := validatePositiveDuration(v.MaxFeedSilence, true); err != nil {
		return fmt.Errorf("spec: max_feed_silence for %s: %w", v.VenueID, err)
	}
	if _, err := CalendarByName(v.ExecutionCalendar); err != nil {
		return fmt.Errorf("spec: venue %s execution_calendar: %w", v.VenueID, err)
	}
	r := v.RolloverRule
	if r.Timezone == "" || r.Hour < 0 || r.Hour > 23 || r.Minute < 0 || r.Minute > 59 {
		return fmt.Errorf("spec: invalid rollover_rule for %s", v.VenueID)
	}
	if _, err := time.LoadLocation(r.Timezone); err != nil {
		return fmt.Errorf("spec: invalid rollover_rule timezone %q for %s: %w", r.Timezone, v.VenueID, err)
	}
	return nil
}

func validateVenueTIFs(v VenueSpec) error {
	if len(v.AllowedTIFs) == 0 {
		return fmt.Errorf("spec: allowed_tifs empty for %s", v.VenueID)
	}
	seen := make(map[TimeInForce]bool, len(v.AllowedTIFs))
	for _, tif := range v.AllowedTIFs {
		if !tif.Valid() {
			return fmt.Errorf("spec: invalid tif %q for %s", tif, v.VenueID)
		}
		if seen[tif] {
			return fmt.Errorf("spec: duplicate tif %q for %s", tif, v.VenueID)
		}
		seen[tif] = true
	}
	return nil
}

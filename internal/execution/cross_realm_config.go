package execution

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type HedgeGroupLegConfig struct {
	Realm            spec.Realm        `json:"realm"`
	SleeveID         string            `json:"sleeve_id"`
	InstrumentID     spec.InstrumentID `json:"instrument_id"`
	Board            spec.Board        `json:"board,omitempty"`
	HedgeRatio       fixed.Int128      `json:"hedge_ratio"`
	MaxOrderNotional MoneyLimit        `json:"max_order_notional"`
	MinFreeMargin    MoneyLimit        `json:"min_free_margin"`
	MaxDailyLoss     MoneyLimit        `json:"max_daily_loss"`
}

type HedgeGroupConfigDoc struct {
	HedgeGroupID         string                `json:"hedge_group_id"`
	ReportingCurrency    spec.AssetID          `json:"reporting_currency"`
	BarInterval          string                `json:"bar_interval"`
	RolloverRule         spec.RolloverRule     `json:"rollover_rule"`
	GracePeriodSec       int64                 `json:"grace_period_sec"`
	ImbalanceGraceSec    int64                 `json:"imbalance_grace_sec"`
	MaxDeltaImbalanceBps fixed.Bps             `json:"max_delta_imbalance_bps"`
	MaxUnhedgedNotional  MoneyLimit            `json:"max_unhedged_notional"`
	MaxGroupDailyLoss    MoneyLimit            `json:"max_group_daily_loss"`
	MaxSlippageBps       fixed.Bps             `json:"max_slippage_bps"`
	PriceRelaxSteps      int                   `json:"price_relax_steps"`
	Legs                 []HedgeGroupLegConfig `json:"legs"`
}

func isSafeGroupID(id string) bool {
	if id == "" || id == "." || id == ".." || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func ParseHedgeGroupConfig(path string, expectedEnv spec.Env) (HedgeGroupConfigDoc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return HedgeGroupConfigDoc{}, UsageError(fmt.Sprintf("read hedge group config %s: %v", path, err))
	}
	var doc HedgeGroupConfigDoc
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return HedgeGroupConfigDoc{}, UsageError(fmt.Sprintf("decode hedge group config %s: %v", path, err))
	}
	if err := validateHedgeGroupDoc(doc, expectedEnv); err != nil {
		return HedgeGroupConfigDoc{}, err
	}
	return doc, nil
}

func validateHedgeGroupDoc(doc HedgeGroupConfigDoc, expectedEnv spec.Env) error {
	if err := validateHedgeGroupHeader(doc); err != nil {
		return err
	}
	if len(doc.Legs) == 0 {
		return UsageError("hedge_group legs must not be empty")
	}
	uniformSleeve := doc.Legs[0].SleeveID
	for i, leg := range doc.Legs {
		if err := validateHedgeGroupLeg(leg, expectedEnv, uniformSleeve, i); err != nil {
			return err
		}
	}
	return nil
}

func validateHedgeGroupHeader(doc HedgeGroupConfigDoc) error {
	if !isSafeGroupID(doc.HedgeGroupID) || doc.ReportingCurrency == "" || !isValidGroupBarInterval(doc.BarInterval) {
		return UsageError(fmt.Sprintf("invalid hedge_group id/reporting_currency/bar_interval (%q, %q)", doc.HedgeGroupID, doc.BarInterval))
	}
	if err := validateRolloverRuleCfg(doc.RolloverRule); err != nil {
		return err
	}
	return validateHedgeGroupThresholds(doc)
}

func validateHedgeGroupThresholds(doc HedgeGroupConfigDoc) error {
	if doc.GracePeriodSec <= 0 || doc.ImbalanceGraceSec < 0 || doc.PriceRelaxSteps < 1 {
		return UsageError("invalid hedge_group grace/price_relax_steps parameters")
	}
	if !isValidBpsRange(doc.MaxDeltaImbalanceBps) || !isValidBpsRange(doc.MaxSlippageBps) {
		return UsageError("invalid hedge_group bps parameters")
	}
	if !isPositiveMoneyLimit(doc.MaxUnhedgedNotional) || !isPositiveMoneyLimit(doc.MaxGroupDailyLoss) {
		return UsageError("hedge_group max_unhedged_notional and max_group_daily_loss must be positive")
	}
	return nil
}

func isValidBpsRange(b fixed.Bps) bool {
	return b.Int64() >= 0 && b.Int64() <= fixed.BpsDenom
}

func isPositiveMoneyLimit(m MoneyLimit) bool {
	return m.Asset != "" && m.Amount.Sign() > 0
}

func isValidOptionalMoneyLimit(m MoneyLimit) bool {
	if m.Amount.Sign() < 0 {
		return false
	}
	return m.Amount.IsZero() || m.Asset != ""
}

func isValidGroupBarInterval(s string) bool {
	switch s {
	case "1m", "5m", "15m", "1h", "1d":
		return true
	default:
		return false
	}
}

func validateRolloverRuleCfg(rr spec.RolloverRule) error {
	if rr.Timezone == "" {
		return UsageError("rollover_rule.timezone required")
	}
	if _, err := time.LoadLocation(rr.Timezone); err != nil {
		return UsageError(fmt.Sprintf("invalid rollover_rule.timezone %q: %v", rr.Timezone, err))
	}
	if rr.Hour < 0 || rr.Hour > 23 || rr.Minute < 0 || rr.Minute > 59 {
		return UsageError(fmt.Sprintf("invalid rollover_rule time %02d:%02d", rr.Hour, rr.Minute))
	}
	return nil
}

func validateHedgeGroupLeg(leg HedgeGroupLegConfig, expectedEnv spec.Env, uniformSleeve string, idx int) error {
	if err := leg.Realm.Validate(); err != nil {
		return UsageError(fmt.Sprintf("leg[%d] invalid realm: %v", idx, err))
	}
	if expectedEnv != "" && leg.Realm.Env != expectedEnv {
		return UsageError(fmt.Sprintf("leg[%d] realm env %s != %s", idx, leg.Realm.Env, expectedEnv))
	}
	if leg.SleeveID == "" || leg.SleeveID == SystemSleeveID || leg.SleeveID != uniformSleeve {
		return UsageError(fmt.Sprintf("leg[%d] invalid or non-uniform sleeve_id %q", idx, leg.SleeveID))
	}
	if leg.InstrumentID.IsZero() || leg.HedgeRatio.Sign() <= 0 || !isPositiveMoneyLimit(leg.MaxOrderNotional) {
		return UsageError(fmt.Sprintf("leg[%d] invalid instrument_id, hedge_ratio, or max_order_notional", idx))
	}
	if !isValidOptionalMoneyLimit(leg.MinFreeMargin) || !isValidOptionalMoneyLimit(leg.MaxDailyLoss) {
		return UsageError(fmt.Sprintf("leg[%d] invalid min_free_margin or max_daily_loss", idx))
	}
	return nil
}

func validateHedgeGroupRegistryRules(doc HedgeGroupConfigDoc, reg *spec.Registry, nowUs int64) error {
	if reg == nil {
		return UsageError("registry required for hedge group validation")
	}
	byRealm := legsByRealm(doc)
	for _, r := range groupSortedRealms(doc) {
		ids := legIDs(byRealm[r])
		if _, err := validateRealmUniverse(r, reg, ids); err != nil {
			return err
		}
	}
	for i, leg := range doc.Legs {
		l, err := reg.ListingAt(leg.InstrumentID, leg.Board, nowUs)
		if err != nil {
			return UsageError(fmt.Sprintf("leg[%d] listing %s: %v", i, leg.InstrumentID, err))
		}
		needsMargin := l.MarginMode != spec.MarginCashOnly || l.AllowShort
		if needsMargin && leg.MinFreeMargin.Amount.Sign() <= 0 {
			return UsageError(fmt.Sprintf("leg[%d] %s requires positive min_free_margin", i, leg.InstrumentID))
		}
	}
	return nil
}

func groupSortedRealms(doc HedgeGroupConfigDoc) []spec.Realm {
	seen := make(map[spec.Realm]bool, len(doc.Legs))
	out := make([]spec.Realm, 0, len(doc.Legs))
	for _, l := range doc.Legs {
		if !seen[l.Realm] {
			seen[l.Realm] = true
			out = append(out, l.Realm)
		}
	}
	slices.SortFunc(out, func(a, b spec.Realm) int { return strings.Compare(a.String(), b.String()) })
	return out
}

func legsByRealm(doc HedgeGroupConfigDoc) map[spec.Realm][]HedgeGroupLegConfig {
	out := make(map[spec.Realm][]HedgeGroupLegConfig)
	for _, l := range doc.Legs {
		out[l.Realm] = append(out[l.Realm], l)
	}
	return out
}

func groupHasMemberRealm(doc HedgeGroupConfigDoc, target spec.Realm) bool {
	for _, l := range doc.Legs {
		if l.Realm == target {
			return true
		}
	}
	return false
}

func groupInstrumentRealms(doc HedgeGroupConfigDoc) map[spec.InstrumentID]spec.Realm {
	out := make(map[spec.InstrumentID]spec.Realm, len(doc.Legs))
	for _, l := range doc.Legs {
		out[l.InstrumentID] = l.Realm
	}
	return out
}

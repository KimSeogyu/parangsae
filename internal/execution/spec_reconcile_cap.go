package execution

import (
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func checkReceiptCapitalAndNotional(req ReceiptCompatRequest, p forward.ReceiptPayloadV2) error {
	initRep, err := fixed.ParseInt128(p.InitialCapitalReporting)
	if err != nil || initRep.Sign() <= 0 {
		return UsageError("invalid receipt initial_capital_reporting")
	}
	mktSet := marketTypeSetForUniverse(req.Universe)
	if err := checkNativeCapitalCapMap(req.Realm.VenueID, mktSet, req.InitialCapital, p); err != nil {
		return err
	}
	if req.IsFreshRealm && len(req.InitialCapital) > 0 {
		totalRep, err := sumCapitalInReporting(req.InitialCapital, p.ReportingCurrency, req.FX)
		if err != nil {
			return UsageError(fmt.Sprintf("convert online initial capital: %v", err))
		}
		if totalRep.Cmp(initRep) > 0 {
			return UsageError(fmt.Sprintf("online capital %s exceeds receipt initial_capital_reporting %s", totalRep, initRep))
		}
	}
	return checkMaxOrderNotionalCap(req, p, initRep)
}

func checkNativeCapitalCapMap(venueID spec.VenueID, mktSet string, online map[spec.AssetID]fixed.Int128, p forward.ReceiptPayloadV2) error {
	if len(online) == 0 {
		return nil
	}
	recNative, ok := receiptNativeCapital(venueID, mktSet, p)
	if !ok {
		return nil
	}
	for asset, amt := range online {
		capAmt, has := recNative[asset]
		if !has {
			continue
		}
		if amt.Cmp(capAmt) > 0 {
			return UsageError(fmt.Sprintf("online %s capital %s exceeds receipt native cap %s", asset, amt, capAmt))
		}
	}
	return nil
}

func receiptNativeCapital(venueID spec.VenueID, mktSet string, p forward.ReceiptPayloadV2) (map[spec.AssetID]fixed.Int128, bool) {
	realmTypes := make(map[spec.Realm]map[spec.MarketType]bool)
	for id, r := range p.InstrumentRealms {
		if realmTypes[r] == nil {
			realmTypes[r] = make(map[spec.MarketType]bool)
		}
		realmTypes[r][id.MarketType] = true
	}
	totals := make(map[spec.AssetID]fixed.Int128)
	matched := false
	for r, assets := range p.InitialCapital {
		if r.VenueID != venueID || (!p.SelectsByFilings && !realmMatchesMarkets(realmTypes[r], mktSet)) {
			continue
		}
		matched = true
		addCapitalAmounts(totals, assets)
	}
	return totals, matched
}

func realmMatchesMarkets(m map[spec.MarketType]bool, mktSet string) bool {
	if mktSet == "" {
		return true
	}
	rSet := sortedMarketTypeKey(m)
	return rSet == "" || rSet == mktSet
}

func addCapitalAmounts(dst map[spec.AssetID]fixed.Int128, src map[spec.AssetID]string) {
	for a, raw := range src {
		if v, err := fixed.ParseInt128(raw); err == nil {
			dst[a], _ = dst[a].Add(v)
		}
	}
}

func marketTypeSetForUniverse(ids []spec.InstrumentID) string {
	seen := make(map[spec.MarketType]bool, len(ids))
	for _, id := range ids {
		seen[id.MarketType] = true
	}
	return sortedMarketTypeKey(seen)
}

func sortedMarketTypeKey(m map[spec.MarketType]bool) string {
	if len(m) == 0 {
		return ""
	}
	parts := make([]string, 0, len(m))
	for mt := range m {
		parts = append(parts, string(mt))
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func sumCapitalInReporting(caps map[spec.AssetID]fixed.Int128, rep spec.AssetID, fx ledgerFXLookupAlias) (fixed.Int128, error) {
	var total fixed.Int128
	for asset, amt := range caps {
		conv, err := ConvertViaFX(amt, asset, rep, fx)
		if err != nil {
			return fixed.Int128{}, err
		}
		total, err = total.Add(conv)
		if err != nil {
			return fixed.Int128{}, err
		}
	}
	return total, nil
}

func checkMaxOrderNotionalCap(req ReceiptCompatRequest, p forward.ReceiptPayloadV2, initRep fixed.Int128) error {
	if req.MaxOrderNotional == nil {
		return nil
	}
	orderRep, err := ConvertViaFX(req.MaxOrderNotional.Amount, req.MaxOrderNotional.Asset, p.ReportingCurrency, req.FX)
	if err != nil {
		return UsageError(fmt.Sprintf("convert max_order_notional: %v", err))
	}
	capRep := initRep
	hasMargin, maxLev := receiptMaxJudgedLeverage(p)
	if hasMargin && maxLev.Cmp(fixed.ScaleInt128) > 0 {
		if scaled, err := initRep.MulDivFloor(maxLev, fixed.ScaleInt128); err == nil {
			capRep = scaled
		}
	}
	if orderRep.Cmp(capRep) > 0 {
		return UsageError(fmt.Sprintf("max_order_notional %s exceeds cap %s", orderRep, capRep))
	}
	return nil
}

func receiptMaxJudgedLeverage(p forward.ReceiptPayloadV2) (bool, fixed.Int128) {
	hasMargin := false
	maxLev := fixed.ScaleInt128
	updateFloor := func(jf forward.JudgedCostFloors) {
		if lev, ok := floorMaxLeverage(jf); ok {
			hasMargin = true
			if lev.Cmp(maxLev) > 0 {
				maxLev = lev
			}
		}
	}
	for _, jf := range p.CostModel.JudgedCostFloors {
		updateFloor(jf)
	}
	for _, jf := range p.CostModel.JudgedTemplateFloors {
		updateFloor(jf)
	}
	return hasMargin, maxLev
}

func floorMaxLeverage(jf forward.JudgedCostFloors) (fixed.Int128, bool) {
	if jf.MarginMode != spec.MarginCross && jf.MarginMode != spec.MarginIsolated {
		return fixed.Int128{}, false
	}
	var best fixed.Int128
	for _, snap := range jf.MarginTierSnapshots {
		for _, t := range snap {
			if t.MaxLeverage.Cmp(best) > 0 {
				best = t.MaxLeverage
			}
		}
	}
	return best, true
}

type DepositCapReq struct {
	Receipt  forward.ReceiptPayloadV2
	VenueID  spec.VenueID
	Universe []spec.InstrumentID
	PaidIn   map[spec.AssetID]fixed.Int128
	FX       ledgerFXLookupAlias
}

func CheckExternalCashflowDepositCap(req DepositCapReq) error {
	p := req.Receipt
	mktSet := marketTypeSetForUniverse(req.Universe)
	if err := checkNativeCapitalCapMap(req.VenueID, mktSet, req.PaidIn, p); err != nil {
		return err
	}
	initRep, err := fixed.ParseInt128(p.InitialCapitalReporting)
	if err != nil || initRep.Sign() <= 0 {
		return UsageError("invalid receipt initial_capital_reporting")
	}
	totalRep, err := sumCapitalInReporting(req.PaidIn, p.ReportingCurrency, req.FX)
	if err != nil {
		return err
	}
	if totalRep.Cmp(initRep) > 0 {
		return fmt.Errorf("execution: external deposit total %s exceeds initial_capital_reporting %s", totalRep, initRep)
	}
	return nil
}

func lookupMarginRule(p spec.AssetSpecProvider, venueID spec.VenueID) spec.MarginRule {
	if p == nil {
		return nil
	}
	return p.MarginRules()[venueID]
}

func evalRuleIM(rule spec.MarginRule, ctx spec.MarginContext) (fixed.Int128, error) {
	if rule != nil {
		return rule.InitialMargin(ctx)
	}
	if len(ctx.Listing.MarginTiers) == 0 {
		return fixed.Int128{}, nil
	}
	q, _ := ctx.PositionQty.Add(ctx.OrderDeltaQty)
	absQ, _ := q.Abs()
	notional, err := absQ.MulDivCeil(ctx.MarkPrice, fixed.ScaleInt128)
	if err != nil {
		return fixed.Int128{}, err
	}
	tier := selectTierSimple(ctx.Listing.MarginTiers, notional)
	im, err := notional.FeeCeil(tier.IMRBps)
	if err != nil {
		return fixed.Int128{}, err
	}
	if ctx.MarginMode != spec.MarginIsolated && tier.MaxLeverage.Sign() > 0 {
		if levIM, err := notional.MulDivCeil(fixed.ScaleInt128, tier.MaxLeverage); err == nil && levIM.Cmp(im) > 0 {
			im = levIM
		}
	}
	return im, nil
}

func evalRuleMM(rule spec.MarginRule, ctx spec.MarginContext) (fixed.Int128, error) {
	if rule != nil {
		return rule.MaintenanceMargin(ctx)
	}
	if len(ctx.Listing.MarginTiers) == 0 {
		return fixed.Int128{}, nil
	}
	q, _ := ctx.PositionQty.Add(ctx.OrderDeltaQty)
	absQ, _ := q.Abs()
	notional, err := absQ.MulDivCeil(ctx.MarkPrice, fixed.ScaleInt128)
	if err != nil {
		return fixed.Int128{}, err
	}
	tier := selectTierSimple(ctx.Listing.MarginTiers, notional)
	mm, err := notional.FeeCeil(tier.MMRBps)
	if err != nil {
		return fixed.Int128{}, err
	}
	if d, err := mm.Sub(tier.MaintenanceAmount); err == nil && d.Sign() > 0 {
		return d, nil
	}
	return fixed.Int128{}, nil
}

func selectTierSimple(tiers []spec.MarginTier, n fixed.Int128) spec.MarginTier {
	for i, t := range tiers {
		if n.Cmp(t.MaxNotional) <= 0 || i == len(tiers)-1 {
			return t
		}
	}
	return tiers[len(tiers)-1]
}

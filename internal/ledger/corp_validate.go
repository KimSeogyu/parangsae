package ledger

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (g *GLControl) balance(key CoAKey) fixed.Int128 {
	return g.balances[key]
}

func (g *GLControl) settledCash(sleeve string, asset spec.AssetID) fixed.Int128 {
	return g.balances[CoAKey{Realm: g.realm, SleeveID: sleeve, AssetID: asset, Bucket: BucketSettledCash}]
}

func (g *GLControl) lockedQtyVal(sleeve string, base spec.AssetID, id spec.InstrumentID) fixed.Int128 {
	return g.lockedQty[CoAKey{Realm: g.realm, SleeveID: sleeve, AssetID: base, InstrumentID: id, Bucket: BucketPositionInventory}]
}

func (g *GLControl) setLockedQtyVal(sleeve string, base spec.AssetID, id spec.InstrumentID, qty fixed.Int128) {
	k := CoAKey{Realm: g.realm, SleeveID: sleeve, AssetID: base, InstrumentID: id, Bucket: BucketPositionInventory}
	if qty.Sign() <= 0 {
		delete(g.lockedQty, k)
		return
	}
	g.lockedQty[k] = qty
}

func (g *GLControl) boardFor(id spec.InstrumentID) spec.Board {
	if g.interner != nil {
		if b, ok := g.interner.BoardFor(id); ok && b != "" {
			return b
		}
		if strings.HasSuffix(id.NativeSymbol, ".RT") {
			base := id
			base.NativeSymbol = strings.TrimSuffix(id.NativeSymbol, ".RT")
			if b, ok := g.interner.BoardFor(base); ok && b != "" {
				return b
			}
		}
	}
	return ""
}

func (g *GLControl) instrument(id spec.InstrumentID) (spec.InstrumentSpec, error) {
	return g.reg.Instrument(id, g.boardFor(id))
}

func (g *GLControl) listingAt(id spec.InstrumentID, availUs int64) (spec.ListingSpec, error) {
	return g.reg.ListingAt(id, g.boardFor(id), availUs)
}

func (g *GLControl) executionCalendar(listing spec.ListingSpec) (spec.Calendar, error) {
	name := listing.ExecutionCalendar
	if name == "" {
		name = g.venue.ExecutionCalendar
	}
	return spec.CalendarByName(name)
}

func (g *GLControl) settlementDays() int {
	switch g.venue.SettlementCycle {
	case spec.SettlementT1:
		return 1
	case spec.SettlementT2:
		return 2
	default:
		return 0
	}
}

func (g *GLControl) defaultFeeAsset(listing spec.ListingSpec) spec.AssetID {
	if g.venue.DefaultFeeAsset != "" {
		return g.venue.DefaultFeeAsset
	}
	return listing.QuoteAsset
}

func (g *GLControl) shortMaturityAvailUs(availUs int64, days int) (int64, error) {
	if days < 1 || days > 365 {
		return 0, ErrInvalidShortMaturity
	}
	cal, err := spec.CalendarByName(g.venue.ExecutionCalendar)
	if err != nil {
		return 0, err
	}
	d := cal.TradingDateAt(availUs).AddDays(days)
	return cal.DayStartMicros(d), nil
}

func cloneOrMakeMap[K comparable, V any](src map[K]V) map[K]V {
	if src == nil {
		return make(map[K]V)
	}
	return maps.Clone(src)
}

func cloneEntitlementMap(src map[string]map[spec.InstrumentID]EntitlementSpec) map[string]map[spec.InstrumentID]EntitlementSpec {
	out := make(map[string]map[spec.InstrumentID]EntitlementSpec, len(src))
	for k, v := range src {
		out[k] = maps.Clone(v)
	}
	return out
}

func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func validateCorpAction(req CorpActionPosting) error {
	if err := req.InstrumentID.Validate(); err != nil {
		return err
	}
	if req.InstrumentID.MarketType == spec.MarketPerp {
		return fmt.Errorf("ledger: corporate action unsupported on perp %s", req.InstrumentID)
	}
	switch req.Kind {
	case timeline.CorpActionCashDividend, timeline.CorpActionCapitalReduction:
		return validateCashOrCapRedCA(req)
	case timeline.CorpActionStockDividend, timeline.CorpActionSplit, timeline.CorpActionReverseSplit, timeline.CorpActionSpinoff:
		return validateSplitOrSpinoffCA(req)
	case timeline.CorpActionRightsEntitlement, timeline.CorpActionRightsExercise:
		return validateRightsCA(req)
	case timeline.CorpActionDelist, timeline.CorpActionTenderProRata:
		return validateDelistOrTenderCA(req)
	case timeline.CorpActionAppraisalLock, timeline.CorpActionAppraisalSettle:
		return validateAppraisalCA(req)
	default:
		return timeline.ErrInvalidCorpActionKind
	}
}

func validateCashOrCapRedCA(req CorpActionPosting) error {
	if !req.EntitlementInstrumentID.IsZero() {
		return fmt.Errorf("ledger: unexpected entitlement id")
	}
	if req.Kind == timeline.CorpActionCashDividend {
		hasOv := req.AllocationOverride != nil && req.AllocationOverride.GrossCashOverride.Sign() > 0
		if (!hasOv && req.CashPerShare.Sign() <= 0) || req.Num != 0 || req.Den != 0 {
			return fmt.Errorf("ledger: invalid cash dividend params")
		}
		return nil
	}
	if req.Num < 0 || req.Den <= 0 || req.Num >= req.Den || req.CashPerShare.Sign() < 0 || req.TaxBps.Int64() != 0 {
		return fmt.Errorf("ledger: invalid capital reduction params")
	}
	return nil
}

func validateSplitOrSpinoffCA(req CorpActionPosting) error {
	if req.CashPerShare.Sign() < 0 || req.TaxBps.Int64() != 0 {
		return fmt.Errorf("ledger: invalid split or spinoff params")
	}
	if req.Kind == timeline.CorpActionSpinoff {
		if req.EntitlementInstrumentID.IsZero() || req.EntitlementInstrumentID == req.InstrumentID || req.Num <= 0 || req.Num >= req.Den || !req.CashPerShare.IsZero() {
			return fmt.Errorf("ledger: invalid spinoff params")
		}
		return nil
	}
	if req.Num <= 0 || req.Den <= 0 || !req.EntitlementInstrumentID.IsZero() {
		return fmt.Errorf("ledger: invalid split params")
	}
	return nil
}

func validateRightsCA(req CorpActionPosting) error {
	if req.EntitlementInstrumentID.IsZero() || req.EntitlementInstrumentID == req.InstrumentID || req.Num <= 0 || req.Den <= 0 || req.TaxBps.Int64() != 0 {
		return fmt.Errorf("ledger: invalid rights params")
	}
	if req.Kind == timeline.CorpActionRightsEntitlement && req.CashPerShare.Sign() < 0 {
		return fmt.Errorf("ledger: invalid rights entitlement price")
	}
	if req.Kind == timeline.CorpActionRightsExercise && req.CashPerShare.Sign() <= 0 {
		return fmt.Errorf("ledger: invalid rights exercise price")
	}
	return nil
}

func validateDelistOrTenderCA(req CorpActionPosting) error {
	if !req.EntitlementInstrumentID.IsZero() || req.CashPerShare.Sign() < 0 || req.TaxBps.Int64() < 0 || req.TaxBps.Int64() > fixed.BpsDenom {
		return fmt.Errorf("ledger: invalid special ca params")
	}
	if req.Kind == timeline.CorpActionDelist {
		if req.Num != 0 || req.Den != 0 || req.TaxBps.Int64() != 0 {
			return fmt.Errorf("ledger: invalid delist params")
		}
		return nil
	}
	if req.Num <= 0 || req.Num > req.Den || req.CashPerShare.Sign() <= 0 {
		return fmt.Errorf("ledger: invalid tender params")
	}
	return nil
}

func validateAppraisalCA(req CorpActionPosting) error {
	if !req.EntitlementInstrumentID.IsZero() || req.CashPerShare.Sign() < 0 || req.TaxBps.Int64() < 0 || req.TaxBps.Int64() > fixed.BpsDenom {
		return fmt.Errorf("ledger: invalid appraisal params")
	}
	if req.Kind == timeline.CorpActionAppraisalLock {
		if req.Num <= 0 || req.Num > req.Den || req.TaxBps.Int64() != 0 {
			return fmt.Errorf("ledger: invalid appraisal lock params")
		}
		return nil
	}
	ratioOK := (req.Num == 0 && req.Den == 0) || (req.Num > 0 && req.Num <= req.Den)
	if req.CashPerShare.Sign() <= 0 || !ratioOK {
		return fmt.Errorf("ledger: invalid appraisal settle params")
	}
	return nil
}

type sleeveInstKey struct {
	sleeve string
	id     spec.InstrumentID
}

type lotSummaryMaps struct {
	openQty   map[sleeveInstKey]fixed.Int128
	openCost  map[sleeveInstKey]fixed.Int128
	shortQty  map[sleeveInstKey]fixed.Int128
	shortCost map[sleeveInstKey]fixed.Int128
}

func validateSnapshotData(realm spec.Realm, snap GLSnapshot) error {
	debits := make(map[spec.AssetID]fixed.Int128)
	credits := make(map[spec.AssetID]fixed.Int128)
	for k, v := range snap.Balances {
		if err := k.Validate(); err != nil || k.Realm != realm {
			return fmt.Errorf("%w: invalid snapshot key %+v", ErrConservationViolation, k)
		}
		var err error
		if k.Bucket.IsDebitNormal() {
			debits[k.AssetID], err = debits[k.AssetID].Add(v)
		} else {
			credits[k.AssetID], err = credits[k.AssetID].Add(v)
		}
		if err != nil {
			return err
		}
	}
	for asset, d := range debits {
		if d.Cmp(credits[asset]) != 0 {
			return fmt.Errorf("%w: snapshot asset %s imbalance", ErrConservationViolation, asset)
		}
	}
	for asset, c := range credits {
		if debits[asset].Cmp(c) != 0 {
			return fmt.Errorf("%w: snapshot asset %s imbalance", ErrConservationViolation, asset)
		}
	}
	return validateSnapshotLotsAndPending(realm, snap)
}

func validateSnapshotLotsAndPending(realm spec.Realm, snap GLSnapshot) error {
	for k, v := range snap.LockedQty {
		if err := k.Validate(); err != nil || k.Realm != realm || v.Sign() < 0 {
			return ErrConservationViolation
		}
	}
	for _, p := range snap.PendingSettlements {
		if p.RemainingAmount.Sign() <= 0 || p.Asset == "" {
			return ErrConservationViolation
		}
	}
	openQty, openCost, err := sumLotsForValidation(snap.OpenLots, false)
	if err != nil {
		return err
	}
	shortQty, shortCost, err := sumLotsForValidation(snap.ShortLots, true)
	if err != nil {
		return err
	}
	return verifyLotsAgainstBalanceMap(realm, snap.Balances, lotSummaryMaps{openQty: openQty, openCost: openCost, shortQty: shortQty, shortCost: shortCost})
}

func sumLotsForValidation(lots []CostLot, isShort bool) (map[sleeveInstKey]fixed.Int128, map[sleeveInstKey]fixed.Int128, error) {
	qty := make(map[sleeveInstKey]fixed.Int128)
	cost := make(map[sleeveInstKey]fixed.Int128)
	for _, lot := range lots {
		if lot.IsShort != isShort || lot.Qty.Sign() <= 0 || lot.CostBasis.Sign() < 0 {
			return nil, nil, ErrConservationViolation
		}
		lk := sleeveInstKey{sleeve: lot.SleeveID, id: lot.InstrumentID}
		qty[lk], _ = qty[lk].Add(lot.Qty)
		cost[lk], _ = cost[lk].Add(lot.CostBasis)
	}
	return qty, cost, nil
}

func verifyLotsAgainstBalanceMap(realm spec.Realm, balances map[CoAKey]fixed.Int128, sums lotSummaryMaps) error {
	for k, v := range balances {
		if k.Realm != realm || k.InstrumentID.IsZero() || k.InstrumentID.MarketType == spec.MarketPerp {
			continue
		}
		lk := sleeveInstKey{sleeve: k.SleeveID, id: k.InstrumentID}
		if expected, ok := expectedLotSum(k.Bucket, lk, sums); ok && expected.Cmp(v) != 0 {
			return ErrConservationViolation
		}
	}
	return nil
}

func expectedLotSum(bucket Bucket, lk sleeveInstKey, sums lotSummaryMaps) (fixed.Int128, bool) {
	switch bucket {
	case BucketPositionInventory:
		return sums.openQty[lk], true
	case BucketPositionCost:
		return sums.openCost[lk], true
	case BucketShortInventory:
		return sums.shortQty[lk], true
	case BucketShortLiability:
		return sums.shortCost[lk], true
	default:
		return fixed.Int128{}, false
	}
}

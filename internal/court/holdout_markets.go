package court

import (
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

var ErrNoSharedSymbol = errors.New("court: the holdout stream shares no tradable symbol with the development stream")

func assetClassCalendar(ac spec.AssetClass) (spec.Calendar, error) {
	switch ac {
	case spec.AssetKRXEquity:
		return spec.CalendarByName("KRX")
	case spec.AssetUSEquity:
		return spec.CalendarByName("NYSE")
	case spec.AssetCryptoSpotPerp, spec.AssetTokenizedEquity:
		return spec.CalendarByName("24x7")
	default:
		return nil, fmt.Errorf("court: unsupported asset_class %q", ac)
	}
}

func resolveInstrumentRealm(req TrialRequest, id spec.InstrumentID) (spec.Realm, bool) {
	if r, ok := req.InstrumentRealms[id]; ok {
		return r, true
	}
	if len(req.InitialCapital) <= 1 && id.VenueID == req.DefaultRealm.VenueID {
		return req.DefaultRealm, true
	}
	var match spec.Realm
	count := 0
	for r := range req.InitialCapital {
		if r.VenueID == id.VenueID {
			match = r
			count++
		}
	}
	if count == 1 && len(req.InstrumentRealms) == 0 {
		return match, true
	}
	return spec.Realm{}, false
}

func tradableInstrumentSet(meta forward.ManifestMeta) map[spec.InstrumentID]spec.Board {
	out := make(map[spec.InstrumentID]spec.Board, len(meta.TradableInstrumentKeys))
	if meta.Interner == nil {
		return out
	}
	for _, k := range meta.TradableInstrumentKeys {
		id, ok := meta.Interner.InstrumentByKey(k)
		if !ok || id.IsZero() {
			continue
		}
		board, _ := meta.Interner.BoardFor(id)
		out[id] = board
	}
	return out
}

func checkHoldoutTradableInstrument(req TrialRequest, id spec.InstrumentID, board spec.Board, devByVenueSym map[string]spec.MarketType) error {
	inst, err := req.Registry.Instrument(id, board)
	if err != nil {
		return fmt.Errorf("%w: holdout instrument %s (%s): %w", ErrInvalidManifest, id.String(), board, err)
	}
	if inst.AssetClass != req.AssetClass {
		return fmt.Errorf("%w: holdout instrument %s has asset_class %s, want %s", ErrInvalidManifest, id.String(), inst.AssetClass, req.AssetClass)
	}
	realm, ok := resolveInstrumentRealm(req, id)
	if !ok {
		return fmt.Errorf("%w: holdout instrument %s has no mapped realm in initial capital", ErrInvalidManifest, id.String())
	}
	if _, hasCap := req.InitialCapital[realm]; !hasCap && realm != req.DefaultRealm {
		return fmt.Errorf("%w: holdout instrument %s realm %s has no initial capital", ErrInvalidManifest, id.String(), realm.String())
	}
	vsKey := string(id.VenueID) + ":" + id.NativeSymbol
	if devMkt, seen := devByVenueSym[vsKey]; seen && devMkt != id.MarketType {
		return fmt.Errorf("%w: %s switched market type from %s in dev to %s in holdout", ErrInvalidManifest, id.NativeSymbol, devMkt, id.MarketType)
	}
	return nil
}

func checkHoldoutMarkets(req TrialRequest, devMeta, holdMeta forward.ManifestMeta) error {
	devSet := tradableInstrumentSet(devMeta)
	holdSet := tradableInstrumentSet(holdMeta)
	devByVenueSym := make(map[string]spec.MarketType, len(devSet))
	for id := range devSet {
		devByVenueSym[string(id.VenueID)+":"+id.NativeSymbol] = id.MarketType
	}
	shared := false
	for id, board := range holdSet {
		if err := checkHoldoutTradableInstrument(req, id, board, devByVenueSym); err != nil {
			return err
		}
		if _, ok := devSet[id]; ok {
			shared = true
		}
	}
	if shared {
		return nil
	}
	if !req.SelectsByFilings {
		return fmt.Errorf("%w: %d tradable instruments in dev, %d in holdout", ErrNoSharedSymbol, len(devSet), len(holdSet))
	}
	if hasTradableDisclosureOverlap(holdMeta) {
		return nil
	}
	return fmt.Errorf("%w: selects_by_filings holdout has no tradable instrument with a disclosure", ErrNoSharedSymbol)
}

func hasTradableDisclosureOverlap(meta forward.ManifestMeta) bool {
	if len(meta.TradableInstrumentKeys) == 0 || len(meta.DisclosureInstrumentKeys) == 0 {
		return false
	}
	discSet := make(map[uint32]bool, len(meta.DisclosureInstrumentKeys))
	for _, k := range meta.DisclosureInstrumentKeys {
		discSet[k] = true
	}
	for _, k := range meta.TradableInstrumentKeys {
		if discSet[k] {
			return true
		}
	}
	return false
}

func resolveLiquidityPolicy(track string, policy spec.LiquidityPolicy, devMeta forward.ManifestMeta) (spec.LiquidityPolicy, error) {
	if track == TrackAlpha {
		if policy == "" || policy == spec.LiquidityAuto {
			return spec.LiquidityVolumeCap, nil
		}
		if policy == spec.LiquidityETFLP {
			return "", ErrAlphaLiquidityPolicy
		}
		if policy == spec.LiquidityVolumeCap {
			return policy, nil
		}
		return "", fmt.Errorf("court: unsupported liquidity_policy %q", policy)
	}
	if policy == "" || policy == spec.LiquidityAuto {
		if devMeta.AssetClass == spec.AssetKRXEquity && allTradableAreETF(devMeta) {
			return spec.LiquidityETFLP, nil
		}
		return spec.LiquidityVolumeCap, nil
	}
	if policy == spec.LiquidityVolumeCap || policy == spec.LiquidityETFLP {
		return policy, nil
	}
	return "", fmt.Errorf("court: unsupported liquidity_policy %q", policy)
}

func allTradableAreETF(meta forward.ManifestMeta) bool {
	if len(meta.TradableInstrumentKeys) == 0 || meta.Interner == nil {
		return false
	}
	for _, k := range meta.TradableInstrumentKeys {
		id, ok := meta.Interner.InstrumentByKey(k)
		if !ok || id.MarketType != spec.MarketETF {
			return false
		}
	}
	return true
}

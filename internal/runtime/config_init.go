package runtime

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func parseBarIntervalDuration(barInterval string) (string, time.Duration, error) {
	switch barInterval {
	case "", "1d":
		return "1d", 24 * time.Hour, nil
	case "1m":
		return barInterval, time.Minute, nil
	case "5m":
		return barInterval, 5 * time.Minute, nil
	case "15m":
		return barInterval, 15 * time.Minute, nil
	case "1h":
		return barInterval, time.Hour, nil
	default:
		return "", 0, fmt.Errorf("runtime: invalid bar_interval %q", barInterval)
	}
}

func validateRuntimeConfig(cfg *RunConfig, s Strategy) error {
	if !cfg.Mode.Valid() || cfg.Registry == nil || cfg.Interner == nil || s == nil {
		return fmt.Errorf("runtime: invalid run config or nil strategy")
	}
	if err := cfg.DefaultRealm.Validate(); err != nil {
		return err
	}
	if cfg.Mode == RunModeSimulatedBacktest && cfg.DefaultRealm.Env != spec.EnvBacktest {
		return fmt.Errorf("runtime: simulated backtest requires EnvBacktest realm")
	}
	if cfg.Mode == RunModeOnline && cfg.DefaultRealm.Env != spec.EnvPaper && cfg.DefaultRealm.Env != spec.EnvLive {
		return fmt.Errorf("runtime: online mode requires EnvPaper or EnvLive realm")
	}
	return nil
}

func (st *RuntimeState) mergeAssetSpecProvider(barInterval string) error {
	p := st.cfg.AssetSpecProvider
	if p == nil {
		return nil
	}
	if err := p.ValidateRunConfig(barInterval, st.cfg.FillDelayBars); err != nil {
		return err
	}
	if st.marginRules == nil {
		st.marginRules = make(map[spec.VenueID]spec.MarginRule)
	}
	for v, r := range p.MarginRules() {
		if _, exists := st.marginRules[v]; !exists {
			st.marginRules[v] = r
		}
	}
	st.preTradeRules = append(slices.Clone(p.PreTradeRiskRules()), st.preTradeRules...)
	st.positionRiskRules = append(slices.Clone(p.PositionRiskRules()), st.positionRiskRules...)
	return nil
}

func (st *RuntimeState) initRealmAccounts(barDur time.Duration) error {
	set := map[spec.Realm]bool{st.cfg.DefaultRealm: true}
	for _, r := range st.cfg.InstrumentRealms {
		set[r] = true
	}
	for r := range st.cfg.InitialCapital {
		set[r] = true
	}
	var realms []spec.Realm
	for r := range set {
		realms = append(realms, r)
	}
	slices.SortFunc(realms, func(a, b spec.Realm) int { return strings.Compare(a.String(), b.String()) })
	for _, r := range realms {
		if err := st.initSingleRealm(r, barDur); err != nil {
			return err
		}
	}
	st.realms = realms
	return nil
}

func (st *RuntimeState) initSingleRealm(r spec.Realm, barDur time.Duration) error {
	if err := st.validateRealmUniverse(r); err != nil {
		return err
	}
	gl, err := ledger.NewGLControl(r, st.cfg.Registry, st.cfg.Interner, st.marginRules[r.VenueID])
	if err != nil {
		return err
	}
	if st.cfg.Mode == RunModeSimulatedBacktest {
		gl.SetMinStalenessDuration(2 * barDur)
		if initCap := st.cfg.InitialCapital[r]; len(initCap) > 0 {
			if _, err := gl.ApplyBootstrap(ledger.BootstrapRequest{
				DefaultSleeveID: st.cfg.DefaultSleeveID, SettledBalances: initCap,
				Correlation: spec.CorrelationEnvelope{Realm: r, SleeveID: st.cfg.DefaultSleeveID},
			}); err != nil {
				return err
			}
		}
	}
	st.accounts[r] = gl
	return nil
}

func (st *RuntimeState) validateRealmUniverse(r spec.Realm) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if st.cfg.Mode == RunModeSimulatedBacktest && r.Env != spec.EnvBacktest {
		return fmt.Errorf("runtime: non-backtest realm %s in backtest", r)
	}
	hasBNBFeePool := st.cfg.InitialCapital[r][spec.AssetBNB].Sign() > 0
	spotQuotesByBase := make(map[spec.AssetID]spec.AssetID)
	for id, targetRealm := range st.cfg.InstrumentRealms {
		if targetRealm != r || id.MarketType == spec.MarketPerp {
			continue
		}
		if err := st.validateSpotUniverseInst(r, id, hasBNBFeePool, spotQuotesByBase); err != nil {
			return err
		}
	}
	return nil
}

func (st *RuntimeState) validateSpotUniverseInst(r spec.Realm, id spec.InstrumentID, hasBNB bool, quotes map[spec.AssetID]spec.AssetID) error {
	board, _ := st.cfg.Interner.BoardFor(id)
	inst, err := st.cfg.Registry.Instrument(id, board)
	if err != nil {
		return nil
	}
	if hasBNB && inst.BaseCurrency == spec.AssetBNB {
		return fmt.Errorf("runtime: cannot trade BNB base and use BNB fee pool in realm %s", r)
	}
	listings, err := st.cfg.Registry.ListingsInRange(id, board, 0, 1<<62)
	if err == nil && len(listings) > 0 {
		if prevQ, seen := quotes[inst.BaseCurrency]; seen && prevQ != listings[0].QuoteAsset {
			return fmt.Errorf("runtime: ambiguous multi-quote spot base %s in realm %s", inst.BaseCurrency, r)
		}
		quotes[inst.BaseCurrency] = listings[0].QuoteAsset
	}
	return nil
}

func (a *stepAcc) applyOrderFillPosting(realm spec.Realm, wo *WorkingOrderView, meta timeline.ControlMeta, postFilled fixed.Int128) error {
	gl := a.st.accounts[realm]
	if gl == nil {
		return fmt.Errorf("runtime: unknown realm %s", realm)
	}
	entries, err := gl.ApplyFill(ledger.FillPosting{
		AvailUs: a.availUs, SleeveID: wo.SleeveID, InstrumentID: wo.InstrumentID, Side: wo.Side,
		Qty: meta.Qty, Price: meta.Price, MarkPrice: a.markPriceOr(wo.InstrumentID, meta.Price),
		Fee: meta.Fee, Tax: meta.Tax, FeeAsset: spec.AssetID(meta.FeeAsset), LocateID: wo.LocateID,
		PostFillIsolatedLocked: optInt128(meta.HasPostFillIsolatedLocked, meta.PostFillIsolatedLocked),
		Correlation:            a.corrFromMeta(realm, meta, wo.InstrumentID),
	})
	if err != nil {
		return err
	}
	a.out.Journal = append(a.out.Journal, entries...)
	wo.FilledQty = postFilled
	notional, _ := meta.Qty.MulDivFloor(meta.Price, fixed.ScaleInt128)
	wo.CumFillNotional, _ = wo.CumFillNotional.Add(notional)
	wo.CumFee, _ = wo.CumFee.Add(meta.Fee)
	wo.CumTax, _ = wo.CumTax.Add(meta.Tax)
	if meta.ControlSource == timeline.ControlSourceReconcile && postFilled.Cmp(wo.ReconciledCumFilledQty) > 0 {
		wo.ReconciledCumFilledQty = postFilled
	}
	rec := a.st.appliedFillIDs[wo.ClientOrderID]
	if meta.VenueFillID != "" {
		rec.FillIDs = append(rec.FillIDs, meta.VenueFillID)
	}
	if wo.VenueOrderID != "" {
		rec.VenueOrderID = wo.VenueOrderID
	}
	a.st.appliedFillIDs[wo.ClientOrderID] = rec
	for _, je := range entries {
		for _, ln := range je.Lines {
			if ln.Key.Bucket == ledger.BucketLiquidationAdjustment && ln.Credit.Sign() > 0 {
				a.st.liquidationCount++
				a.st.bankruptRealms[realm] = true
				a.latchHalt(realm, HaltLiquidation)
				return nil
			}
		}
	}
	return nil
}

func evalMaintenanceMargin(rule spec.MarginRule, ctx spec.MarginContext) (fixed.Int128, error) {
	if rule != nil {
		return rule.MaintenanceMargin(ctx)
	}
	absQ, _ := ctx.PositionQty.Abs()
	notional, err := absQ.MulDivCeil(ctx.MarkPrice, fixed.ScaleInt128)
	if err != nil || notional.IsZero() {
		return fixed.Int128{}, err
	}
	if ctx.Listing.InstrumentID.MarketType == spec.MarketPerp {
		return defaultPerpMM(notional, ctx.Listing.MarginTiers)
	}
	return defaultShortSpotMM(notional, ctx)
}

func defaultShortSpotMM(shortMV fixed.Int128, ctx spec.MarginContext) (fixed.Int128, error) {
	basis := shortMV
	if ctx.ShortLiability.Cmp(basis) > 0 {
		basis = ctx.ShortLiability
	}
	reqColl, err := basis.MulDivCeil(fixed.Int128FromRaw(ctx.Listing.ShortMaintenanceCollateralBps.Int64()), fixed.Int128FromRaw(fixed.BpsDenom))
	if err != nil {
		return fixed.Int128{}, err
	}
	excess, err := reqColl.Sub(shortMV)
	if err != nil || excess.Sign() <= 0 {
		return fixed.Int128{}, err
	}
	return excess, nil
}

func cmpInstrumentID(a, b spec.InstrumentID) int {
	if c := cmp.Compare(a.VenueID, b.VenueID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.MarketType, b.MarketType); c != 0 {
		return c
	}
	return cmp.Compare(a.NativeSymbol, b.NativeSymbol)
}

func sortedInstrumentKeys[V any](m map[spec.InstrumentID]V) []spec.InstrumentID {
	keys := make([]spec.InstrumentID, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, cmpInstrumentID)
	return keys
}

func defaultPerpMM(notional fixed.Int128, tiers []spec.MarginTier) (fixed.Int128, error) {
	if len(tiers) == 0 {
		return notional.FeeCeil(fixed.MustBps(500))
	}
	tier := tiers[0]
	for _, t := range tiers {
		tier = t
		if notional.Cmp(t.MaxNotional) <= 0 {
			break
		}
	}
	mm, err := notional.FeeCeil(tier.MMRBps)
	if err != nil {
		return fixed.Int128{}, err
	}
	if res, sErr := mm.Sub(tier.MaintenanceAmount); sErr == nil && res.Sign() > 0 {
		return res, nil
	}
	return fixed.Int128{}, nil
}

func resolveReportingRate(st *RuntimeState, from, to spec.AssetID) fixed.Int128 {
	if from == to {
		return fixed.ScaleInt128
	}
	if r, _, ok := st.fxLookup(from, to); ok {
		return r
	}
	if inv, _, ok := st.fxLookup(to, from); ok && inv.Sign() > 0 {
		r, _ := fixed.ScaleInt128.MulDivFloor(fixed.ScaleInt128, inv)
		return r
	}
	return fixed.ScaleInt128
}

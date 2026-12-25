package ledger

import (
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (g *GLControl) applySpinoffAction(ctx caExecCtx) ([]JournalEntry, error) {
	req := ctx.req
	if ctx.shortQty.Sign() > 0 || g.hasShort(req.SleeveID, req.EntitlementInstrumentID) {
		return nil, ErrShortCorpActionConflict
	}
	childInst, err := g.instrument(req.EntitlementInstrumentID)
	if err != nil {
		return nil, err
	}
	if req.AllocationOverride != nil && req.AllocationOverride.ParentNewShares != nil {
		return g.applySpinoffOverride(ctx, childInst)
	}
	return g.applySpinoffSingle(ctx, childInst)
}

func (g *GLControl) applySpinoffSingle(ctx caExecCtx, childInst spec.InstrumentSpec) ([]JournalEntry, error) {
	req, inst, listing, oldQty := ctx.req, ctx.inst, ctx.listing, ctx.openQty
	if oldQty.IsZero() {
		return nil, nil
	}
	childQty, err := scaleQtyFloor(oldQty, req.Num, req.Den, inst.AllowFractionalQty)
	if err != nil || childQty.IsZero() {
		return nil, err
	}
	var m errMath
	parentNewQty := m.sub(oldQty, childQty)
	if err := g.rescaleLockedQtyRatio(lockedRescaleReq{sleeve: req.SleeveID, base: inst.BaseCurrency, id: req.InstrumentID, num: req.Den - req.Num, den: req.Den, capQty: parentNewQty}); err != nil {
		return nil, err
	}
	oldCost := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: listing.QuoteAsset, InstrumentID: req.InstrumentID, Bucket: BucketPositionCost})
	spinCost := m.mulFloor(oldCost, childQty, oldQty)
	parentFinalCost := m.sub(oldCost, spinCost)
	if m.err != nil {
		return nil, m.err
	}
	b := newEntryBuilder(g.realm)
	b.pair(b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketPositionInventory), childQty)
	b.pair(b.inst(req.SleeveID, childInst.BaseCurrency, req.EntitlementInstrumentID, BucketPositionInventory), b.acct(req.SleeveID, childInst.BaseCurrency, BucketTradingClearing), childQty)
	b.pair(b.inst(req.SleeveID, listing.QuoteAsset, req.EntitlementInstrumentID, BucketPositionCost), b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketPositionCost), spinCost)
	if err := g.rescaleOpenLots(lotRescaleReq{sleeve: req.SleeveID, id: req.InstrumentID, ownTargetQty: parentNewQty, ownTargetCost: parentFinalCost, availUs: req.AvailUs, allowFractional: inst.AllowFractionalQty}); err != nil {
		return nil, err
	}
	g.appendOpenLot(CostLot{SleeveID: req.SleeveID, InstrumentID: req.EntitlementInstrumentID, Qty: childQty, CostBasis: spinCost, OpenedAvailUs: req.AvailUs})
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "corp_action", corr: req.Correlation})
}

type spinoffOverridePlan struct {
	parentNewQty, childNewQty, oldCost fixed.Int128
	ownParentCost, ownChildCost        fixed.Int128
	finalParentCost, finalChildCost    fixed.Int128
	isContributor                      bool
}

func (g *GLControl) applySpinoffOverride(ctx caExecCtx, childInst spec.InstrumentSpec) ([]JournalEntry, error) {
	req, inst, listing, oldQty := ctx.req, ctx.inst, ctx.listing, ctx.openQty
	ov := req.AllocationOverride
	if (ov.ParentCostBasisDelta.Sign() < 0 && ov.CostBasisDelta.Sign() > 0) || (ov.ParentCostBasisDelta.Sign() > 0 && ov.CostBasisDelta.Sign() < 0) {
		return nil, ErrConservationViolation
	}
	parentNewQty, childNewQty := *ov.ParentNewShares, ov.NewShares
	if oldQty.IsZero() && parentNewQty.IsZero() && childNewQty.IsZero() {
		return nil, nil
	}
	if err := g.rescaleLockedQtyRatio(lockedRescaleReq{sleeve: req.SleeveID, base: inst.BaseCurrency, id: req.InstrumentID, num: req.Den - req.Num, den: req.Den, capQty: parentNewQty}); err != nil {
		return nil, err
	}
	oldCost := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: listing.QuoteAsset, InstrumentID: req.InstrumentID, Bucket: BucketPositionCost})
	plan, err := computeSpinoffPlan(oldCost, parentNewQty, childNewQty, ov)
	if err != nil {
		return nil, err
	}
	b := newEntryBuilder(g.realm)
	postInventoryDelta(b, invDeltaReq{sleeve: req.SleeveID, base: inst.BaseCurrency, id: req.InstrumentID, newQty: parentNewQty, oldQty: oldQty})
	b.pair(b.inst(req.SleeveID, childInst.BaseCurrency, req.EntitlementInstrumentID, BucketPositionInventory), b.acct(req.SleeveID, childInst.BaseCurrency, BucketTradingClearing), childNewQty)
	postSpinoffCostEntries(b, ctx, ov, plan)
	if err := g.rescaleSpinoffOverrideLots(ctx, ov, plan); err != nil {
		return nil, err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "corp_action", corr: req.Correlation})
}

func computeSpinoffPlan(oldCost, parentNewQty, childNewQty fixed.Int128, ov *timeline.CorpActionAllocationOverride) (spinoffOverridePlan, error) {
	var m errMath
	totalShares := m.add(parentNewQty, childNewQty)
	deltaSum := m.add(ov.ParentCostBasisDelta, ov.CostBasisDelta)
	p := spinoffOverridePlan{parentNewQty: parentNewQty, childNewQty: childNewQty, oldCost: oldCost}
	if deltaSum.Sign() < 0 {
		p.isContributor = true
		retained := m.add(oldCost, deltaSum)
		if m.err != nil || retained.Sign() < 0 {
			return spinoffOverridePlan{}, ErrConservationViolation
		}
		if totalShares.Sign() > 0 && childNewQty.Sign() > 0 {
			p.finalChildCost = m.mulFloor(retained, childNewQty, totalShares)
		}
		p.finalParentCost = m.sub(retained, p.finalChildCost)
		return p, m.err
	}
	if oldCost.Sign() > 0 && totalShares.Sign() > 0 && childNewQty.Sign() > 0 {
		p.ownChildCost = m.mulFloor(oldCost, childNewQty, totalShares)
	}
	p.ownParentCost = m.sub(oldCost, p.ownChildCost)
	p.finalParentCost = m.add(p.ownParentCost, ov.ParentCostBasisDelta)
	p.finalChildCost = m.add(p.ownChildCost, ov.CostBasisDelta)
	return p, m.err
}

func postSpinoffCostEntries(b *entryBuilder, ctx caExecCtx, ov *timeline.CorpActionAllocationOverride, plan spinoffOverridePlan) {
	req, quote := ctx.req, ctx.listing.QuoteAsset
	transferNet, _ := ov.ParentCostBasisDelta.Add(ov.CostBasisDelta)
	if plan.isContributor {
		b.dr(b.acct(req.SleeveID, quote, BucketSleeveTransferClearing), mustNeg(transferNet))
		b.cr(b.inst(req.SleeveID, quote, req.InstrumentID, BucketPositionCost), mustSub(plan.oldCost, plan.finalParentCost))
		b.dr(b.inst(req.SleeveID, quote, req.EntitlementInstrumentID, BucketPositionCost), plan.finalChildCost)
		return
	}
	b.cr(b.acct(req.SleeveID, quote, BucketSleeveTransferClearing), transferNet)
	b.dr(b.inst(req.SleeveID, quote, req.EntitlementInstrumentID, BucketPositionCost), plan.finalChildCost)
	b.signed(b.inst(req.SleeveID, quote, req.InstrumentID, BucketPositionCost), mustSub(plan.finalParentCost, plan.oldCost))
}

func (g *GLControl) rescaleSpinoffOverrideLots(ctx caExecCtx, ov *timeline.CorpActionAllocationOverride, plan spinoffOverridePlan) error {
	req, inst := ctx.req, ctx.inst
	if plan.isContributor || (ov.ParentCostBasisDelta.IsZero() && ov.CostBasisDelta.IsZero()) {
		if err := g.rescaleOpenLots(lotRescaleReq{sleeve: req.SleeveID, id: req.InstrumentID, ownTargetQty: plan.parentNewQty, ownTargetCost: plan.finalParentCost, availUs: req.AvailUs, allowFractional: inst.AllowFractionalQty}); err != nil {
			return err
		}
		g.appendOpenLot(CostLot{SleeveID: req.SleeveID, InstrumentID: req.EntitlementInstrumentID, Qty: plan.childNewQty, CostBasis: plan.finalChildCost, OpenedAvailUs: req.AvailUs})
		return nil
	}
	if err := g.rescaleReceiverSideLots(ctx, req.InstrumentID, receiverLotArgs{num: req.Den - req.Num, den: req.Den, totalQty: plan.parentNewQty, ownCost: plan.ownParentCost, deltaCost: ov.ParentCostBasisDelta}); err != nil {
		return err
	}
	return g.rescaleReceiverSideLots(ctx, req.EntitlementInstrumentID, receiverLotArgs{num: req.Num, den: req.Den, totalQty: plan.childNewQty, ownCost: plan.ownChildCost, deltaCost: ov.CostBasisDelta})
}

type receiverLotArgs struct {
	num, den                     int64
	totalQty, ownCost, deltaCost fixed.Int128
}

func (g *GLControl) rescaleReceiverSideLots(ctx caExecCtx, targetID spec.InstrumentID, args receiverLotArgs) error {
	req, inst := ctx.req, ctx.inst
	ownQty, err := scaleQtyFloor(ctx.openQty, args.num, args.den, inst.AllowFractionalQty)
	if err != nil {
		return err
	}
	ownQty = minInt128(ownQty, args.totalQty)
	extraQty, _ := args.totalQty.Sub(ownQty)
	ownCost, extraCost := args.ownCost, args.deltaCost
	if extraQty.IsZero() && extraCost.Sign() > 0 {
		ownCost, _ = ownCost.Add(extraCost)
		extraCost = fixed.Int128{}
	}
	return g.rescaleOpenLots(lotRescaleReq{sleeve: req.SleeveID, id: targetID, ownTargetQty: ownQty, ownTargetCost: ownCost, extraQty: extraQty, extraCost: extraCost, availUs: req.AvailUs, allowFractional: inst.AllowFractionalQty})
}

type lotRescaleReq struct {
	sleeve                                           string
	id                                               spec.InstrumentID
	ownTargetQty, ownTargetCost, extraQty, extraCost fixed.Int128
	availUs                                          int64
	allowFractional                                  bool
}

type lotScaleState struct{ oldQty, oldCost, remQty, remCost fixed.Int128 }

func (g *GLControl) rescaleOpenLots(req lotRescaleReq) error {
	var matching []CostLot
	keptOther := make([]CostLot, 0, len(g.openLots))
	var oldQty, oldCost fixed.Int128
	for _, lot := range g.openLots {
		if lot.SleeveID == req.sleeve && lot.InstrumentID == req.id {
			matching = append(matching, lot)
			oldQty, _ = oldQty.Add(lot.Qty)
			oldCost, _ = oldCost.Add(lot.CostBasis)
			continue
		}
		keptOther = append(keptOther, lot)
	}
	scaled, err := buildRescaledLots(req, matching, oldQty, oldCost)
	if err != nil {
		return err
	}
	g.openLots = slices.Concat(keptOther, scaled)
	return nil
}

func buildRescaledLots(req lotRescaleReq, matching []CostLot, oldQty, oldCost fixed.Int128) ([]CostLot, error) {
	var out []CostLot
	if req.ownTargetQty.Sign() > 0 {
		if len(matching) == 0 {
			out = append(out, CostLot{SleeveID: req.sleeve, InstrumentID: req.id, Qty: req.ownTargetQty, CostBasis: req.ownTargetCost, UnitCost: computeUnitCost(req.ownTargetCost, req.ownTargetQty), OpenedAvailUs: req.availUs})
		} else {
			rescaled, err := telescopeExistingLots(req, matching, oldQty, oldCost)
			if err != nil {
				return nil, err
			}
			out = append(out, rescaled...)
		}
	}
	if req.extraQty.Sign() > 0 {
		out = append(out, CostLot{SleeveID: req.sleeve, InstrumentID: req.id, Qty: req.extraQty, CostBasis: req.extraCost, UnitCost: computeUnitCost(req.extraCost, req.extraQty), OpenedAvailUs: req.availUs})
	}
	return out, nil
}

func telescopeExistingLots(req lotRescaleReq, matching []CostLot, oldQty, oldCost fixed.Int128) ([]CostLot, error) {
	st := lotScaleState{oldQty: oldQty, oldCost: oldCost, remQty: req.ownTargetQty, remCost: req.ownTargetCost}
	out := make([]CostLot, 0, len(matching))
	for i, lot := range matching {
		lq, lc := st.remQty, st.remCost
		if i < len(matching)-1 {
			var err error
			if lq, lc, err = stepRescaledLot(lot, req, st); err != nil {
				return nil, err
			}
		}
		if lq.Sign() <= 0 {
			continue
		}
		st.remQty, _ = st.remQty.Sub(lq)
		st.remCost, _ = st.remCost.Sub(lc)
		out = append(out, CostLot{SleeveID: req.sleeve, InstrumentID: req.id, Qty: lq, CostBasis: lc, UnitCost: computeUnitCost(lc, lq), OpenedAvailUs: lot.OpenedAvailUs})
	}
	return out, nil
}

func stepRescaledLot(lot CostLot, req lotRescaleReq, st lotScaleState) (fixed.Int128, fixed.Int128, error) {
	lq, err := lot.Qty.MulDivFloor(req.ownTargetQty, st.oldQty)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, err
	}
	if !req.allowFractional {
		whole, err := lq.WholeInt64()
		if err != nil {
			return fixed.Int128{}, fixed.Int128{}, err
		}
		if lq, err = fixed.Int128FromInt(whole); err != nil {
			return fixed.Int128{}, fixed.Int128{}, err
		}
	}
	lq = minInt128(lq, st.remQty)
	if lq.IsZero() {
		return fixed.Int128{}, fixed.Int128{}, nil
	}
	var lc fixed.Int128
	if st.oldCost.Sign() > 0 && req.ownTargetCost.Sign() > 0 {
		if lc, err = lot.CostBasis.MulDivFloor(req.ownTargetCost, st.oldCost); err != nil {
			return fixed.Int128{}, fixed.Int128{}, err
		}
		lc = minInt128(lc, st.remCost)
	}
	return lq, lc, nil
}

type InsuranceClearancePosting struct {
	AvailUs     int64
	SleeveID    string
	Asset       spec.AssetID
	Amount      fixed.Int128
	Correlation spec.CorrelationEnvelope
}

func (g *GLControl) ApplyInsuranceClearance(req InsuranceClearancePosting) (JournalEntry, error) {
	if req.Asset == "" || req.Amount.Sign() <= 0 {
		return JournalEntry{}, fmt.Errorf("ledger: invalid insurance clearance")
	}
	return g.withRollbackEntry(func() (JournalEntry, error) {
		b := newEntryBuilder(g.realm)
		b.pair(b.acct(req.SleeveID, req.Asset, BucketSettledCash), b.acct(req.SleeveID, req.Asset, BucketLiquidationAdjustment), req.Amount)
		if err := g.appendBorrowPayableOffsets(b, req.SleeveID, req.Asset); err != nil {
			return JournalEntry{}, err
		}
		return b.post(g, journalMeta{availUs: req.AvailUs, kind: "insurance_clearance", corr: req.Correlation})
	})
}

func (g *GLControl) ApplyIsolatedCollateral(req IsolatedCollateralPosting) (JournalEntry, error) {
	if req.Delta.IsZero() {
		return JournalEntry{}, fmt.Errorf("ledger: zero isolated collateral delta")
	}
	listing, err := g.listingAt(req.InstrumentID, req.AvailUs)
	if err != nil {
		return JournalEntry{}, err
	}
	if req.InstrumentID.MarketType != spec.MarketPerp || listing.MarginMode != spec.MarginIsolated {
		return JournalEntry{}, fmt.Errorf("ledger: isolated collateral requires isolated perp")
	}
	return g.withRollbackEntry(func() (JournalEntry, error) {
		if req.Delta.Sign() > 0 && g.settledCash(req.SleeveID, listing.MarginAsset).Cmp(req.Delta) < 0 {
			return JournalEntry{}, ErrInsufficientCash
		}
		if req.Delta.Sign() < 0 && g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: listing.MarginAsset, InstrumentID: req.InstrumentID, Bucket: BucketLockedCollateral}).Cmp(mustNeg(req.Delta)) < 0 {
			return JournalEntry{}, ErrInsufficientMargin
		}
		b := newEntryBuilder(g.realm)
		b.signed(b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketLockedCollateral), req.Delta)
		b.signed(b.acct(req.SleeveID, listing.MarginAsset, BucketSettledCash), mustNeg(req.Delta))
		return b.post(g, journalMeta{availUs: req.AvailUs, kind: "isolated_collateral", corr: req.Correlation})
	})
}

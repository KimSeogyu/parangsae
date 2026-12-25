package ledger

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type CorpActionPosting struct {
	AvailUs                 int64
	SleeveID                string
	InstrumentID            spec.InstrumentID
	Kind                    timeline.CorpActionKind
	EntitlementInstrumentID spec.InstrumentID
	CashPerShare            fixed.Int128
	Num, Den                int64
	TaxBps                  fixed.Bps
	AllocationOverride      *timeline.CorpActionAllocationOverride
	Correlation             spec.CorrelationEnvelope
}

type caExecCtx struct {
	req               CorpActionPosting
	inst              spec.InstrumentSpec
	listing           spec.ListingSpec
	openQty, shortQty fixed.Int128
}

func (g *GLControl) ApplyCorpAction(req CorpActionPosting) ([]JournalEntry, error) {
	if err := validateCorpAction(req); err != nil {
		return nil, err
	}
	return g.withRollback(func() ([]JournalEntry, error) {
		inst, err := g.instrument(req.InstrumentID)
		if err != nil {
			return nil, err
		}
		listing, err := g.listingAt(req.InstrumentID, req.AvailUs)
		if err != nil {
			return nil, err
		}
		ctx := caExecCtx{
			req: req, inst: inst, listing: listing,
			openQty:  g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketPositionInventory}),
			shortQty: g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketShortInventory}),
		}
		return g.dispatchCorpAction(ctx)
	})
}

func (g *GLControl) dispatchCorpAction(ctx caExecCtx) ([]JournalEntry, error) {
	req := ctx.req
	switch req.Kind {
	case timeline.CorpActionCashDividend:
		return g.applyCashDividend(ctx)
	case timeline.CorpActionStockDividend, timeline.CorpActionSplit, timeline.CorpActionReverseSplit:
		return g.applySplitAction(ctx)
	case timeline.CorpActionSpinoff:
		return g.applySpinoffAction(ctx)
	case timeline.CorpActionCapitalReduction:
		return g.applyCapitalReduction(ctx)
	case timeline.CorpActionRightsEntitlement:
		return g.applyRightsEntitlement(ctx)
	case timeline.CorpActionRightsExercise:
		return g.applyRightsExercise(ctx)
	case timeline.CorpActionDelist:
		return g.applyDelist(ctx)
	case timeline.CorpActionTenderProRata:
		return g.applyTenderProRata(req, ctx.inst, ctx.listing, ctx.openQty)
	case timeline.CorpActionAppraisalLock:
		return g.applyAppraisalLock(req, ctx.inst, ctx.openQty)
	case timeline.CorpActionAppraisalSettle:
		return g.applyAppraisalSettle(req, ctx.inst, ctx.listing)
	default:
		return nil, timeline.ErrInvalidCorpActionKind
	}
}

func (g *GLControl) applyCashDividend(ctx caExecCtx) ([]JournalEntry, error) {
	req, listing := ctx.req, ctx.listing
	hasOv := req.AllocationOverride != nil && req.AllocationOverride.GrossCashOverride.Sign() > 0
	if ctx.openQty.IsZero() && ctx.shortQty.IsZero() && !hasOv {
		return nil, nil
	}
	b := newEntryBuilder(g.realm)
	if ctx.openQty.Sign() > 0 || hasOv {
		if err := appendLongDividend(b, ctx, hasOv); err != nil {
			return nil, err
		}
	}
	if ctx.shortQty.Sign() > 0 {
		if pil, err := ctx.shortQty.MulDivFloor(req.CashPerShare, fixed.ScaleInt128); err != nil {
			return nil, err
		} else if pil.Sign() > 0 {
			g.postCashOrBorrowPayable(b, cashOrPayableReq{sleeve: req.SleeveID, quote: listing.QuoteAsset, id: req.InstrumentID, expBucket: BucketBorrowExpense, amt: pil})
		}
	}
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, listing.QuoteAsset); err != nil {
		return nil, err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "corp_action", corr: req.Correlation})
}

func appendLongDividend(b *entryBuilder, ctx caExecCtx, hasOv bool) error {
	req, listing := ctx.req, ctx.listing
	gross, err := ctx.openQty.MulDivFloor(req.CashPerShare, fixed.ScaleInt128)
	if err != nil {
		return err
	}
	if hasOv {
		gross = req.AllocationOverride.GrossCashOverride
	}
	taxBps := req.TaxBps
	if taxBps.Int64() == 0 {
		taxBps = listing.DividendWithholdingTaxBps
	}
	tax, err := gross.FeeCeil(taxBps)
	if err != nil {
		return err
	}
	if ov := req.AllocationOverride; ov != nil && (ov.WithholdingTax.Sign() > 0 || (hasOv && req.TaxBps.Int64() == 0)) {
		tax = ov.WithholdingTax
	}
	b.pair(b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketDividendIncome), gross)
	b.pair(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketTaxExpense), b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), tax)
	return nil
}

func (g *GLControl) hasShort(sleeve string, id spec.InstrumentID) bool {
	inst, err := g.instrument(id)
	if err != nil {
		return false
	}
	return g.balance(CoAKey{Realm: g.realm, SleeveID: sleeve, AssetID: inst.BaseCurrency, InstrumentID: id, Bucket: BucketShortInventory}).Sign() > 0
}

func (g *GLControl) applyRightsEntitlement(ctx caExecCtx) ([]JournalEntry, error) {
	req := ctx.req
	if ctx.shortQty.Sign() > 0 || g.hasShort(req.SleeveID, req.EntitlementInstrumentID) {
		return nil, ErrShortCorpActionConflict
	}
	grantedQty, err := resolveActionTargetQty(ctx.openQty, req, ctx.inst.AllowFractionalQty)
	if err != nil || grantedQty.Sign() <= 0 {
		return nil, err
	}
	entInst, err := g.instrument(req.EntitlementInstrumentID)
	if err != nil {
		return nil, err
	}
	b := newEntryBuilder(g.realm)
	b.pair(b.inst(req.SleeveID, entInst.BaseCurrency, req.EntitlementInstrumentID, BucketPositionInventory), b.acct(req.SleeveID, entInst.BaseCurrency, BucketTradingClearing), grantedQty)
	g.appendOpenLot(CostLot{SleeveID: req.SleeveID, InstrumentID: req.EntitlementInstrumentID, Qty: grantedQty, OpenedAvailUs: req.AvailUs})
	if g.entitlementSpecs[req.SleeveID] == nil {
		g.entitlementSpecs[req.SleeveID] = make(map[spec.InstrumentID]EntitlementSpec)
	}
	g.entitlementSpecs[req.SleeveID][req.EntitlementInstrumentID] = EntitlementSpec{
		UnderlyingInstrumentID: req.InstrumentID, SubscriptionPrice: req.CashPerShare, GrantAvailUs: req.AvailUs,
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "corp_action", corr: req.Correlation})
}

func (g *GLControl) applyRightsExercise(ctx caExecCtx) ([]JournalEntry, error) {
	req := ctx.req
	if ctx.shortQty.Sign() > 0 || g.hasShort(req.SleeveID, req.EntitlementInstrumentID) {
		return nil, ErrShortCorpActionConflict
	}
	entInst, err := g.instrument(req.EntitlementInstrumentID)
	if err != nil {
		return nil, err
	}
	entQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: entInst.BaseCurrency, InstrumentID: req.EntitlementInstrumentID, Bucket: BucketPositionInventory})
	if entQty.Sign() <= 0 {
		return nil, nil
	}
	if g.lockedQtyVal(req.SleeveID, entInst.BaseCurrency, req.EntitlementInstrumentID).Sign() > 0 {
		return nil, ErrSharesLocked
	}
	exQty, err := resolveActionTargetQty(entQty, req, ctx.inst.AllowFractionalQty)
	if err != nil {
		return nil, err
	}
	entCost, err := g.consumeOpenLotsFIFO(req.SleeveID, req.EntitlementInstrumentID, entQty)
	if err != nil {
		return nil, err
	}
	g.deleteEntitlementSpec(req.SleeveID, req.EntitlementInstrumentID)
	b := newEntryBuilder(g.realm)
	b.pair(b.acct(req.SleeveID, entInst.BaseCurrency, BucketTradingClearing), b.inst(req.SleeveID, entInst.BaseCurrency, req.EntitlementInstrumentID, BucketPositionInventory), entQty)
	if err := g.exerciseRightsBookOutcome(b, ctx, exQty, entCost); err != nil {
		return nil, err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "corp_action", corr: req.Correlation})
}

func (g *GLControl) deleteEntitlementSpec(sleeve string, entID spec.InstrumentID) {
	if m := g.entitlementSpecs[sleeve]; m != nil {
		delete(m, entID)
		if len(m) == 0 {
			delete(g.entitlementSpecs, sleeve)
		}
	}
}

func (g *GLControl) exerciseRightsBookOutcome(b *entryBuilder, ctx caExecCtx, exQty, entCost fixed.Int128) error {
	req := ctx.req
	if exQty.Sign() <= 0 {
		b.pair(b.inst(req.SleeveID, ctx.listing.QuoteAsset, req.EntitlementInstrumentID, BucketRealizedPnL), b.inst(req.SleeveID, ctx.listing.QuoteAsset, req.EntitlementInstrumentID, BucketPositionCost), entCost)
		return nil
	}
	subCost, err := exQty.MulDivCeil(req.CashPerShare, fixed.ScaleInt128)
	if err != nil {
		return err
	}
	if g.settledCash(req.SleeveID, ctx.listing.QuoteAsset).Cmp(subCost) < 0 {
		return ErrInsufficientCash
	}
	b.pair(b.inst(req.SleeveID, ctx.listing.QuoteAsset, req.InstrumentID, BucketPositionCost), b.acct(req.SleeveID, ctx.listing.QuoteAsset, BucketSettledCash), subCost)
	b.pair(b.inst(req.SleeveID, ctx.listing.QuoteAsset, req.InstrumentID, BucketPositionCost), b.inst(req.SleeveID, ctx.listing.QuoteAsset, req.EntitlementInstrumentID, BucketPositionCost), entCost)
	b.pair(b.inst(req.SleeveID, ctx.inst.BaseCurrency, req.InstrumentID, BucketPositionInventory), b.acct(req.SleeveID, ctx.inst.BaseCurrency, BucketTradingClearing), exQty)
	totalBasis, err := subCost.Add(entCost)
	if err != nil {
		return err
	}
	g.appendOpenLot(CostLot{SleeveID: req.SleeveID, InstrumentID: req.InstrumentID, Qty: exQty, CostBasis: totalBasis, OpenedAvailUs: req.AvailUs})
	return nil
}

func (g *GLControl) applyDelist(ctx caExecCtx) ([]JournalEntry, error) {
	req, inst, listing := ctx.req, ctx.inst, ctx.listing
	g.setLockedQtyVal(req.SleeveID, inst.BaseCurrency, req.InstrumentID, fixed.Int128{})
	if ctx.openQty.IsZero() && ctx.shortQty.IsZero() {
		return nil, nil
	}
	b := newEntryBuilder(g.realm)
	if ctx.openQty.Sign() > 0 {
		proceeds, err := ctx.openQty.MulDivFloor(req.CashPerShare, fixed.ScaleInt128)
		if err != nil {
			return nil, err
		}
		totalCost, err := g.consumeOpenLotsFIFO(req.SleeveID, req.InstrumentID, ctx.openQty)
		if err != nil {
			return nil, err
		}
		b.dr(b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), proceeds)
		b.cr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketPositionCost), totalCost)
		b.signed(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketRealizedPnL), mustSub(totalCost, proceeds))
		b.pair(b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketPositionInventory), ctx.openQty)
	}
	if ctx.shortQty.Sign() > 0 {
		if err := g.delistShortLeg(b, ctx); err != nil {
			return nil, err
		}
	}
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, listing.QuoteAsset); err != nil {
		return nil, err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "corp_action", corr: req.Correlation})
}

func (g *GLControl) delistShortLeg(b *entryBuilder, ctx caExecCtx) error {
	req, inst, listing := ctx.req, ctx.inst, ctx.listing
	shortBasis, err := g.consumeShortLotsFIFO(req.SleeveID, req.InstrumentID, ctx.shortQty)
	if err != nil {
		return err
	}
	coverCost, err := ctx.shortQty.MulDivFloor(req.CashPerShare, fixed.ScaleInt128)
	if err != nil {
		return err
	}
	unsettledUsed, settledUsed, err := g.splitCoverSettlement(coverSettleReq{sleeve: req.SleeveID, id: req.InstrumentID, listing: listing, totalCashOut: coverCost, availUs: req.AvailUs})
	if err != nil {
		return err
	}
	b.dr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketShortLiability), shortBasis)
	b.cr(b.acct(req.SleeveID, listing.QuoteAsset, BucketUnsettledCash), unsettledUsed)
	b.cr(b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), settledUsed)
	b.signed(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketRealizedPnL), mustSub(coverCost, shortBasis))
	b.pair(b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketShortInventory), b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), ctx.shortQty)
	delete(g.lastBorrowAccrualUs, req.InstrumentID)
	return nil
}

func consumeLotsFIFO(lots *[]CostLot, sleeve string, id spec.InstrumentID, qty fixed.Int128) (fixed.Int128, error) {
	var m errMath
	var basis fixed.Int128
	rem := qty
	out := make([]CostLot, 0, len(*lots))
	for _, lot := range *lots {
		if lot.SleeveID != sleeve || lot.InstrumentID != id || rem.IsZero() {
			out = append(out, lot)
			continue
		}
		if lot.Qty.Cmp(rem) <= 0 {
			basis = m.add(basis, lot.CostBasis)
			rem = m.sub(rem, lot.Qty)
			continue
		}
		partBasis := m.mulFloor(lot.CostBasis, rem, lot.Qty)
		basis = m.add(basis, partBasis)
		lot.Qty, lot.CostBasis = m.sub(lot.Qty, rem), m.sub(lot.CostBasis, partBasis)
		lot.UnitCost = computeUnitCost(lot.CostBasis, lot.Qty)
		rem = fixed.Int128{}
		out = append(out, lot)
	}
	if m.err != nil {
		return fixed.Int128{}, m.err
	}
	if !rem.IsZero() {
		return fixed.Int128{}, ErrConservationViolation
	}
	*lots = out
	return basis, nil
}

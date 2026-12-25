package ledger

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func (g *GLControl) applySplitAction(ctx caExecCtx) ([]JournalEntry, error) {
	req, listing := ctx.req, ctx.listing
	g.rescaleEntitlementSpecs(req.SleeveID, req.InstrumentID, req.Num, req.Den)
	hasOv := req.AllocationOverride != nil
	if ctx.openQty.IsZero() && ctx.shortQty.IsZero() && !hasOv {
		return nil, nil
	}
	b := newEntryBuilder(g.realm)
	if ctx.openQty.Sign() > 0 || hasOv {
		if err := g.applySplitLong(b, ctx); err != nil {
			return nil, err
		}
	}
	if ctx.shortQty.Sign() > 0 {
		if err := g.applySplitShort(b, ctx); err != nil {
			return nil, err
		}
	}
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, listing.QuoteAsset); err != nil {
		return nil, err
	}
	if len(b.lines) == 0 {
		return nil, b.err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "corp_action", corr: req.Correlation})
}

func (g *GLControl) rescaleEntitlementSpecs(sleeve string, underlyingID spec.InstrumentID, num, den int64) {
	m := g.entitlementSpecs[sleeve]
	if len(m) == 0 || num <= 0 || den <= 0 {
		return
	}
	numI, denI := fixed.Int128FromRaw(num), fixed.Int128FromRaw(den)
	for entID, sp := range m {
		if sp.UnderlyingInstrumentID == underlyingID {
			if scaled, err := sp.SubscriptionPrice.MulDivFloor(denI, numI); err == nil {
				sp.SubscriptionPrice = scaled
				m[entID] = sp
			}
		}
	}
}

type splitAmounts struct {
	newQty, cilCash, cilCost, deltaCost fixed.Int128
}

type invDeltaReq struct {
	sleeve         string
	base           spec.AssetID
	id             spec.InstrumentID
	newQty, oldQty fixed.Int128
}

func postInventoryDelta(b *entryBuilder, req invDeltaReq) {
	delta, err := req.newQty.Sub(req.oldQty)
	if err != nil {
		b.err = err
		return
	}
	b.signed(b.inst(req.sleeve, req.base, req.id, BucketPositionInventory), delta)
	b.signed(b.acct(req.sleeve, req.base, BucketTradingClearing), mustNeg(delta))
}

func (g *GLControl) applySplitLong(b *entryBuilder, ctx caExecCtx) error {
	req, inst, listing, oldQty := ctx.req, ctx.inst, ctx.listing, ctx.openQty
	oldCost := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: listing.QuoteAsset, InstrumentID: req.InstrumentID, Bucket: BucketPositionCost})
	amt, err := computeSplitQuantities(ctx, oldCost)
	if err != nil {
		return err
	}
	if err := g.rescaleLockedQtyRatio(lockedRescaleReq{sleeve: req.SleeveID, base: inst.BaseCurrency, id: req.InstrumentID, num: req.Num, den: req.Den, capQty: amt.newQty}); err != nil {
		return err
	}
	postInventoryDelta(b, invDeltaReq{sleeve: req.SleeveID, base: inst.BaseCurrency, id: req.InstrumentID, newQty: amt.newQty, oldQty: oldQty})
	b.dr(b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), amt.cilCash)
	b.cr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketPositionCost), amt.cilCost)
	b.signed(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketRealizedPnL), mustSub(amt.cilCost, amt.cilCash))
	b.signed(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketPositionCost), amt.deltaCost)
	b.signed(b.acct(req.SleeveID, listing.QuoteAsset, BucketSleeveTransferClearing), mustNeg(amt.deltaCost))
	return g.rescaleSplitOpenLots(ctx, oldCost, amt)
}

func computeSplitQuantities(ctx caExecCtx, oldCost fixed.Int128) (splitAmounts, error) {
	req := ctx.req
	if ov := req.AllocationOverride; ov != nil {
		return splitAmounts{newQty: ov.NewShares, cilCash: ov.CILCash, cilCost: ov.CILCostBasis, deltaCost: ov.CostBasisDelta}, nil
	}
	newQty, err := scaleQtyFloor(ctx.openQty, req.Num, req.Den, ctx.inst.AllowFractionalQty)
	if err != nil {
		return splitAmounts{}, err
	}
	out := splitAmounts{newQty: newQty}
	uTotal := new(big.Int).Mul(ctx.openQty.BigInt(), big.NewInt(req.Num))
	rem := new(big.Int).Sub(uTotal, new(big.Int).Mul(newQty.BigInt(), big.NewInt(req.Den)))
	if rem.Sign() > 0 && uTotal.Sign() > 0 {
		if req.CashPerShare.Sign() > 0 {
			denScale := new(big.Int).Mul(big.NewInt(req.Den), big.NewInt(fixed.Scale))
			cilBig := new(big.Int).Quo(new(big.Int).Mul(req.CashPerShare.BigInt(), rem), denScale)
			if out.cilCash, err = bigIntToInt128Raw(cilBig); err != nil {
				return splitAmounts{}, err
			}
		}
		if oldCost.Sign() > 0 {
			costBig := new(big.Int).Quo(new(big.Int).Mul(oldCost.BigInt(), rem), uTotal)
			if out.cilCost, err = bigIntToInt128Raw(costBig); err != nil {
				return splitAmounts{}, err
			}
		}
	}
	return out, nil
}

func (g *GLControl) rescaleSplitOpenLots(ctx caExecCtx, oldCost fixed.Int128, amt splitAmounts) error {
	req := ctx.req
	ownCost, err := oldCost.Sub(amt.cilCost)
	if err != nil {
		return err
	}
	if amt.deltaCost.Sign() <= 0 {
		finalCost, err := ownCost.Add(amt.deltaCost)
		if err != nil {
			return err
		}
		return g.rescaleOpenLots(lotRescaleReq{
			sleeve: req.SleeveID, id: req.InstrumentID,
			ownTargetQty: amt.newQty, ownTargetCost: finalCost,
			availUs: req.AvailUs, allowFractional: ctx.inst.AllowFractionalQty,
		})
	}
	ownNewQty, err := scaleQtyFloor(ctx.openQty, req.Num, req.Den, ctx.inst.AllowFractionalQty)
	if err != nil {
		return err
	}
	ownNewQty = minInt128(ownNewQty, amt.newQty)
	extraQty, err := amt.newQty.Sub(ownNewQty)
	if err != nil {
		return err
	}
	extraCost := amt.deltaCost
	if extraQty.IsZero() {
		if ownCost, err = ownCost.Add(amt.deltaCost); err != nil {
			return err
		}
		extraCost = fixed.Int128{}
	}
	return g.rescaleOpenLots(lotRescaleReq{
		sleeve: req.SleeveID, id: req.InstrumentID,
		ownTargetQty: ownNewQty, ownTargetCost: ownCost,
		extraQty: extraQty, extraCost: extraCost,
		availUs: req.AvailUs, allowFractional: ctx.inst.AllowFractionalQty,
	})
}

func (g *GLControl) applySplitShort(b *entryBuilder, ctx caExecCtx) error {
	req, inst, shortQty := ctx.req, ctx.inst, ctx.shortQty
	newQty, err := scaleQtyFloor(shortQty, req.Num, req.Den, inst.AllowFractionalQty)
	if err != nil {
		return err
	}
	uTotal := new(big.Int).Mul(shortQty.BigInt(), big.NewInt(req.Num))
	kept := new(big.Int).Mul(newQty.BigInt(), big.NewInt(req.Den))
	if uTotal.Cmp(kept) != 0 {
		return ErrShortCorpActionConflict
	}
	delta, err := newQty.Sub(shortQty)
	if err != nil {
		return err
	}
	b.signed(b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), delta)
	b.signed(b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketShortInventory), mustNeg(delta))
	return g.rescaleShortLotsExact(req.SleeveID, req.InstrumentID, req.Num, req.Den)
}

func (g *GLControl) rescaleShortLotsExact(sleeve string, id spec.InstrumentID, num, den int64) error {
	numI, denI := fixed.Int128FromRaw(num), fixed.Int128FromRaw(den)
	for i := range g.shortLots {
		lot := &g.shortLots[i]
		if lot.SleeveID != sleeve || lot.InstrumentID != id {
			continue
		}
		scaled, err := lot.Qty.MulDivFloor(numI, denI)
		if err != nil {
			return err
		}
		lot.Qty = scaled
		lot.UnitCost = computeUnitCost(lot.CostBasis, lot.Qty)
	}
	return nil
}

func (g *GLControl) applyCapitalReduction(ctx caExecCtx) ([]JournalEntry, error) {
	req, inst, listing := ctx.req, ctx.inst, ctx.listing
	if ctx.shortQty.Sign() > 0 {
		return nil, ErrShortCorpActionConflict
	}
	if ctx.openQty.IsZero() && req.AllocationOverride == nil {
		return nil, nil
	}
	g.rescaleEntitlementSpecs(req.SleeveID, req.InstrumentID, req.Num, req.Den)
	oldCost := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: listing.QuoteAsset, InstrumentID: req.InstrumentID, Bucket: BucketPositionCost})
	amt, err := computeCapRedParams(ctx)
	if err != nil {
		return nil, err
	}
	if err := g.rescaleLockedQtyRatio(lockedRescaleReq{sleeve: req.SleeveID, base: inst.BaseCurrency, id: req.InstrumentID, num: req.Num, den: req.Den, capQty: amt.newQty}); err != nil {
		return nil, err
	}
	b := newEntryBuilder(g.realm)
	basisOffset := minInt128(oldCost, amt.cilCash)
	postCapRedEntries(b, ctx, oldCost, amt)
	if err := g.rescaleCapRedLots(ctx, oldCost, basisOffset, amt); err != nil {
		return nil, err
	}
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, listing.QuoteAsset); err != nil {
		return nil, err
	}
	entry, err := b.post(g, journalMeta{availUs: req.AvailUs, kind: "corp_action", corr: req.Correlation})
	if err != nil {
		return nil, err
	}
	return []JournalEntry{entry}, nil
}

func postCapRedEntries(b *entryBuilder, ctx caExecCtx, oldCost fixed.Int128, amt splitAmounts) {
	req, inst, listing := ctx.req, ctx.inst, ctx.listing
	postInventoryDelta(b, invDeltaReq{sleeve: req.SleeveID, base: inst.BaseCurrency, id: req.InstrumentID, newQty: amt.newQty, oldQty: ctx.openQty})
	refund := amt.cilCash
	basisOffset := minInt128(oldCost, refund)
	if refund.Sign() > 0 {
		b.dr(b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), refund)
		b.cr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketPositionCost), basisOffset)
		b.cr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketRealizedPnL), mustSub(refund, basisOffset))
	}
	b.signed(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketPositionCost), amt.deltaCost)
	b.signed(b.acct(req.SleeveID, listing.QuoteAsset, BucketSleeveTransferClearing), mustNeg(amt.deltaCost))
	postCost, _ := oldCost.Sub(basisOffset)
	if postCost, err := postCost.Add(amt.deltaCost); err == nil && amt.newQty.IsZero() && postCost.Sign() > 0 {
		b.pair(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketRealizedPnL), b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketPositionCost), postCost)
	}
}

func (g *GLControl) rescaleCapRedLots(ctx caExecCtx, oldCost, basisOffset fixed.Int128, amt splitAmounts) error {
	if amt.newQty.IsZero() {
		return g.rescaleOpenLots(lotRescaleReq{sleeve: ctx.req.SleeveID, id: ctx.req.InstrumentID})
	}
	amt.cilCost = basisOffset
	return g.rescaleSplitOpenLots(ctx, oldCost, amt)
}

func computeCapRedParams(ctx caExecCtx) (splitAmounts, error) {
	req := ctx.req
	if ov := req.AllocationOverride; ov != nil {
		return splitAmounts{newQty: ov.NewShares, cilCash: ov.GrossCashOverride, deltaCost: ov.CostBasisDelta}, nil
	}
	newQty, err := scaleQtyFloor(ctx.openQty, req.Num, req.Den, ctx.inst.AllowFractionalQty)
	if err != nil {
		return splitAmounts{}, err
	}
	reduced, err := ctx.openQty.Sub(newQty)
	if err != nil {
		return splitAmounts{}, err
	}
	refund, err := reduced.MulDivFloor(req.CashPerShare, fixed.ScaleInt128)
	return splitAmounts{newQty: newQty, cilCash: refund}, err
}

func scaleQtyFloor(qty fixed.Int128, num, den int64, allowFractional bool) (fixed.Int128, error) {
	if qty.Sign() <= 0 || num <= 0 || den <= 0 {
		return fixed.Int128{}, nil
	}
	numBig := new(big.Int).Mul(qty.BigInt(), big.NewInt(num))
	denBig := big.NewInt(den)
	if !allowFractional {
		whole := new(big.Int).Quo(numBig, new(big.Int).Mul(denBig, big.NewInt(fixed.Scale)))
		if !whole.IsInt64() {
			return fixed.Int128{}, fixed.ErrOverflow
		}
		return fixed.Int128FromInt(whole.Int64())
	}
	return bigIntToInt128Raw(new(big.Int).Quo(numBig, denBig))
}

func bigIntToInt128Raw(v *big.Int) (fixed.Int128, error) {
	if v.Sign() < 0 {
		neg, err := bigIntToInt128Raw(new(big.Int).Neg(v))
		if err != nil {
			return fixed.Int128{}, err
		}
		return neg.Neg()
	}
	if v.BitLen() > 127 {
		return fixed.Int128{}, fixed.ErrOverflow
	}
	var buf [16]byte
	v.FillBytes(buf[:])
	return fixed.Int128FromBytes16(buf), nil
}

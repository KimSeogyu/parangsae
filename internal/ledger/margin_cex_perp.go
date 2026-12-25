package ledger

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type FundingPosting struct {
	AvailUs         int64
	SleeveID        string
	InstrumentID    spec.InstrumentID
	Rate, MarkPrice fixed.Int128
	SettledOverride *fixed.Int128
	Correlation     spec.CorrelationEnvelope
}

func selectMarginTier(tiers []spec.MarginTier, notional fixed.Int128) (spec.MarginTier, fixed.Int128, error) {
	if len(tiers) == 0 {
		return spec.MarginTier{}, fixed.Int128{}, ErrInsufficientMargin
	}
	imDeduction := tiers[0].IMDeduction
	for i, tier := range tiers {
		var err error
		if imDeduction, err = stepTierDeduction(tiers, i, imDeduction); err != nil {
			return spec.MarginTier{}, fixed.Int128{}, err
		}
		if notional.Cmp(tier.MaxNotional) <= 0 || i == len(tiers)-1 {
			return tier, imDeduction, nil
		}
	}
	return tiers[len(tiers)-1], imDeduction, nil
}

func stepTierDeduction(tiers []spec.MarginTier, i int, prev fixed.Int128) (fixed.Int128, error) {
	if i == 0 {
		return prev, nil
	}
	tier := tiers[i]
	if !tier.IMDeduction.IsZero() {
		return tier.IMDeduction, nil
	}
	deltaBps := tier.IMRBps.Int64() - tiers[i-1].IMRBps.Int64()
	if deltaBps == 0 {
		return prev, nil
	}
	step, err := tiers[i-1].MaxNotional.MulDivFloor(fixed.Int128FromRaw(deltaBps), fixed.Int128FromRaw(fixed.BpsDenom))
	if err != nil {
		return fixed.Int128{}, err
	}
	return prev.Add(step)
}

type perpTierSel struct {
	notional, imDed fixed.Int128
	tier            spec.MarginTier
}

func selectPerpNotionalTier(ctx spec.MarginContext) (perpTierSel, error) {
	postQty, err := ctx.PositionQty.Add(ctx.OrderDeltaQty)
	if err != nil || postQty.IsZero() {
		return perpTierSel{}, err
	}
	absQty, _ := postQty.Abs()
	notional, err := absQty.MulDivCeil(ctx.MarkPrice, fixed.ScaleInt128)
	if err != nil || notional.IsZero() {
		return perpTierSel{}, err
	}
	tier, imDed, err := selectMarginTier(ctx.Listing.MarginTiers, notional)
	return perpTierSel{notional: notional, imDed: imDed, tier: tier}, err
}

func cexPerpInitialMargin(ctx spec.MarginContext) (fixed.Int128, error) {
	s, err := selectPerpNotionalTier(ctx)
	if err != nil || s.notional.IsZero() {
		return fixed.Int128{}, err
	}
	im, err := s.notional.FeeCeil(s.tier.IMRBps)
	if err != nil {
		return fixed.Int128{}, err
	}
	if ctx.MarginMode == spec.MarginIsolated {
		return maxInt128(fixed.Int128{}, mustSub(im, s.imDed)), nil
	}
	if s.tier.MaxLeverage.Sign() > 0 {
		levIM, err := s.notional.MulDivCeil(fixed.ScaleInt128, s.tier.MaxLeverage)
		if err != nil {
			return fixed.Int128{}, err
		}
		im = maxInt128(im, levIM)
	}
	return im, nil
}

func cexPerpMaintenanceMargin(ctx spec.MarginContext) (fixed.Int128, error) {
	s, err := selectPerpNotionalTier(ctx)
	if err != nil || s.notional.IsZero() {
		return fixed.Int128{}, err
	}
	mm, err := s.notional.FeeCeil(s.tier.MMRBps)
	if err != nil {
		return fixed.Int128{}, err
	}
	return maxInt128(fixed.Int128{}, mustSub(mm, s.tier.MaintenanceAmount)), nil
}

func (g *GLControl) ApplyFunding(req FundingPosting) (JournalEntry, error) {
	if req.InstrumentID.MarketType != spec.MarketPerp {
		return JournalEntry{}, fmt.Errorf("ledger: funding requires perp instrument")
	}
	return g.withRollbackEntry(func() (JournalEntry, error) {
		inst, err := g.instrument(req.InstrumentID)
		if err != nil {
			return JournalEntry{}, err
		}
		listing, err := g.listingAt(req.InstrumentID, req.AvailUs)
		if err != nil {
			return JournalEntry{}, err
		}
		cashflow, err := g.computeFundingCashflow(req, inst)
		if err != nil || cashflow.IsZero() {
			return JournalEntry{AvailUs: req.AvailUs, Kind: "funding", Correlation: req.Correlation}, err
		}
		b := newEntryBuilder(g.realm)
		targetKey := b.acct(req.SleeveID, listing.MarginAsset, BucketSettledCash)
		if listing.MarginMode == spec.MarginIsolated {
			targetKey = b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketLockedCollateral)
		}
		b.signed(targetKey, cashflow)
		b.signed(b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketFundingPnL), mustNeg(cashflow))
		return b.post(g, journalMeta{availUs: req.AvailUs, kind: "funding", corr: req.Correlation})
	})
}

func (g *GLControl) computeFundingCashflow(req FundingPosting, inst spec.InstrumentSpec) (fixed.Int128, error) {
	if req.SettledOverride != nil {
		return *req.SettledOverride, nil
	}
	longQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketPositionInventory})
	shortQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketShortInventory})
	signedQty, _ := longQty.Sub(shortQty)
	if signedQty.IsZero() {
		return fixed.Int128{}, nil
	}
	notional, err := signedQty.MulDivFloor(req.MarkPrice, fixed.ScaleInt128)
	if err != nil {
		return fixed.Int128{}, err
	}
	return mustNeg(notional).MulDivFloor(req.Rate, fixed.ScaleInt128)
}

func (g *GLControl) applyPerpFill(req FillPosting) ([]JournalEntry, error) {
	inst, err := g.instrument(req.InstrumentID)
	if err != nil {
		return nil, err
	}
	listing, err := g.listingAt(req.InstrumentID, req.AvailUs)
	if err != nil {
		return nil, err
	}
	longQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketPositionInventory})
	shortQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketShortInventory})
	signedOpen, _ := longQty.Sub(shortQty)
	sameDir := signedOpen.IsZero() || (signedOpen.Sign() > 0 && req.Side == spec.SideBuy) || (signedOpen.Sign() < 0 && req.Side == spec.SideSell)
	if sameDir {
		return wrapEntrySlice(g.applyPerpOpenOrScale(req, inst, listing, signedOpen))
	}
	openAbs, _ := signedOpen.Abs()
	if req.Qty.Cmp(openAbs) <= 0 {
		return wrapEntrySlice(g.applyPerpClose(req, inst, listing))
	}
	return g.applyPerpFlip(req, inst, listing, openAbs)
}

func wrapEntrySlice(e JournalEntry, err error) ([]JournalEntry, error) {
	if err != nil {
		return nil, err
	}
	return []JournalEntry{e}, nil
}

func (g *GLControl) applyPerpFlip(req FillPosting, inst spec.InstrumentSpec, listing spec.ListingSpec, closeQty fixed.Int128) ([]JournalEntry, error) {
	openNewQty, _ := req.Qty.Sub(closeQty)
	closeFee, err := req.Fee.MulDivFloor(closeQty, req.Qty)
	if err != nil {
		return nil, err
	}
	leg1Req, leg2Req := req, req
	leg1Req.Qty, leg1Req.Fee, leg1Req.PostFillIsolatedLocked = closeQty, closeFee, nil
	leg1, err := g.applyPerpClose(leg1Req, inst, listing)
	if err != nil {
		return nil, err
	}
	leg2Req.Qty = openNewQty
	leg2Req.Fee, _ = req.Fee.Sub(closeFee)
	leg2, err := g.applyPerpOpenOrScale(leg2Req, inst, listing, fixed.Int128{})
	if err != nil {
		return nil, err
	}
	return []JournalEntry{leg1, leg2}, nil
}

func (g *GLControl) applyPerpOpenOrScale(req FillPosting, inst spec.InstrumentSpec, listing spec.ListingSpec, signedOpen fixed.Int128) (JournalEntry, error) {
	notional, err := req.Qty.MulDivFloor(req.Price, fixed.ScaleInt128)
	if err != nil {
		return JournalEntry{}, err
	}
	markPx := req.MarkPrice
	if markPx.Sign() <= 0 {
		markPx = req.Price
	}
	deltaQty := req.Qty
	if req.Side == spec.SideSell {
		deltaQty = mustNeg(req.Qty)
	}
	postIM, err := g.marginRule.InitialMargin(spec.MarginContext{
		Realm: g.realm, Venue: g.venue, Listing: listing, MarginMode: listing.MarginMode, PositionQty: signedOpen, OrderDeltaQty: deltaQty, MarkPrice: markPx,
	})
	if err != nil {
		return JournalEntry{}, err
	}
	curLocked := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: listing.MarginAsset, InstrumentID: req.InstrumentID, Bucket: BucketLockedCollateral})
	deltaIM, err := computeDeltaIM(listing.MarginMode, curLocked, postIM, req.PostFillIsolatedLocked)
	if err != nil {
		return JournalEntry{}, err
	}
	feeAsset := g.fillFeeAsset(req, listing)
	if listing.MarginMode != spec.MarginCross {
		if err := g.checkPerpOpenCash(req, listing.MarginAsset, feeAsset, deltaIM); err != nil {
			return JournalEntry{}, err
		}
	}
	b := newEntryBuilder(g.realm)
	b.signed(b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketLockedCollateral), deltaIM)
	b.signed(b.acct(req.SleeveID, listing.MarginAsset, BucketSettledCash), mustNeg(deltaIM))
	if req.Side == spec.SideBuy {
		b.pair(b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketPerpLongNotional), b.acct(req.SleeveID, listing.MarginAsset, BucketPerpNotionalClearing), notional)
		b.pair(b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketPositionInventory), b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), req.Qty)
	} else {
		b.pair(b.acct(req.SleeveID, listing.MarginAsset, BucketPerpNotionalClearing), b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketPerpShortNotional), notional)
		b.pair(b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketShortInventory), req.Qty)
	}
	b.pair(b.inst(req.SleeveID, feeAsset, req.InstrumentID, BucketFeeExpense), b.acct(req.SleeveID, feeAsset, BucketSettledCash), req.Fee)
	return b.post(g, journalMeta{availUs: req.AvailUs, kind: "fill", corr: req.Correlation})
}

func computeDeltaIM(mode spec.MarginMode, curLocked, postIM fixed.Int128, target *fixed.Int128) (fixed.Int128, error) {
	if mode == spec.MarginIsolated && target != nil {
		return target.Sub(curLocked)
	}
	delta, err := postIM.Sub(curLocked)
	if err != nil || delta.Sign() <= 0 {
		return fixed.Int128{}, err
	}
	return delta, nil
}

func (g *GLControl) checkPerpOpenCash(req FillPosting, marginAsset, feeAsset spec.AssetID, deltaIM fixed.Int128) error {
	marginDelta := deltaIM
	if feeAsset == marginAsset {
		var err error
		if marginDelta, err = deltaIM.Add(req.Fee); err != nil {
			return err
		}
	}
	if marginDelta.Sign() > 0 && g.settledCash(req.SleeveID, marginAsset).Cmp(marginDelta) < 0 {
		return ErrInsufficientCash
	}
	if feeAsset != marginAsset && g.settledCash(req.SleeveID, feeAsset).Cmp(req.Fee) < 0 {
		return ErrInsufficientCash
	}
	return nil
}

func (g *GLControl) applyPerpClose(req FillPosting, inst spec.InstrumentSpec, listing spec.ListingSpec) (JournalEntry, error) {
	ctx, err := g.preparePerpClose(perpCloseReq{sleeve: req.SleeveID, id: req.InstrumentID, inst: inst, listing: listing, closeQty: req.Qty, execPrice: req.Price})
	if err != nil {
		return JournalEntry{}, err
	}
	feeAsset := g.fillFeeAsset(req, listing)
	b := newEntryBuilder(g.realm)
	postPerpCloseNotionalAndQty(b, ctx)
	if listing.MarginMode != spec.MarginCross {
		return g.applyPerpIsolatedClose(b, req, feeAsset, ctx)
	}
	curLocked := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: listing.MarginAsset, InstrumentID: req.InstrumentID, Bucket: BucketLockedCollateral})
	releaseIM := curLocked
	if !ctx.isFull {
		if releaseIM, err = curLocked.MulDivFloor(req.Qty, ctx.openAbs); err != nil {
			return JournalEntry{}, err
		}
	}
	b.pair(b.acct(req.SleeveID, listing.MarginAsset, BucketSettledCash), b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketLockedCollateral), releaseIM)
	b.signed(b.acct(req.SleeveID, listing.MarginAsset, BucketSettledCash), ctx.pnl)
	b.signed(b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketRealizedPnL), mustNeg(ctx.pnl))
	b.pair(b.inst(req.SleeveID, feeAsset, req.InstrumentID, BucketFeeExpense), b.acct(req.SleeveID, feeAsset, BucketSettledCash), req.Fee)
	return b.post(g, journalMeta{availUs: req.AvailUs, kind: "fill", corr: req.Correlation})
}

func (g *GLControl) applyPerpIsolatedClose(b *entryBuilder, req FillPosting, feeAsset spec.AssetID, ctx perpCloseCtx) (JournalEntry, error) {
	listing := ctx.req.listing
	preCredit, err := g.postIsolatedCloseFeeAndPnL(b, isoFeePnLReq{
		sleeve: req.SleeveID, id: req.InstrumentID, listing: listing, feeAsset: feeAsset, fee: req.Fee, pnl: ctx.pnl, pnlBucket: BucketRealizedPnL,
	})
	if err != nil {
		return JournalEntry{}, err
	}
	markPx := req.MarkPrice
	if markPx.Sign() <= 0 {
		markPx = req.Price
	}
	if err := g.finishIsolatedClose(b, isolatedCloseArgs{
		ctx: ctx, preCredit: preCredit, markPx: markPx, postTarget: req.PostFillIsolatedLocked, isLiq: false,
	}); err != nil {
		return JournalEntry{}, err
	}
	return b.post(g, journalMeta{availUs: req.AvailUs, kind: "fill", corr: req.Correlation})
}

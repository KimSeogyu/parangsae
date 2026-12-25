package ledger

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func (g *GLControl) ApplyLiquidation(req LiquidationPosting) (JournalEntry, error) {
	if req.CloseQty.Sign() <= 0 || req.ExecPrice.Sign() <= 0 || req.Fee.Sign() < 0 || req.InsuranceCredit.Sign() < 0 {
		return JournalEntry{}, fmt.Errorf("ledger: invalid liquidation posting")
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
		if inst.InstrumentID.MarketType != spec.MarketPerp {
			return g.liquidateKRXShort(req, inst, listing)
		}
		if listing.MarginMode == spec.MarginIsolated {
			return g.liquidatePerpIsolated(req, inst, listing)
		}
		return g.liquidatePerpCross(req, inst, listing)
	})
}

func (g *GLControl) liquidateKRXShort(req LiquidationPosting, inst spec.InstrumentSpec, listing spec.ListingSpec) (JournalEntry, error) {
	if !req.InsuranceCredit.IsZero() {
		return JournalEntry{}, fmt.Errorf("ledger: insurance_credit unsupported on KRX short liquidation")
	}
	shortQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketShortInventory})
	if req.CloseQty.Cmp(shortQty) > 0 {
		return JournalEntry{}, ErrConservationViolation
	}
	shortBasis, err := g.consumeShortLotsFIFO(req.SleeveID, req.InstrumentID, req.CloseQty)
	if err != nil {
		return JournalEntry{}, err
	}
	coverCost, err := req.CloseQty.MulDivFloor(req.ExecPrice, fixed.ScaleInt128)
	if err != nil {
		return JournalEntry{}, err
	}
	unsettledUsed, settledUsed, err := g.splitCoverSettlement(coverSettleReq{sleeve: req.SleeveID, id: req.InstrumentID, listing: listing, totalCashOut: coverCost, availUs: req.AvailUs})
	if err != nil {
		return JournalEntry{}, err
	}
	feeAsset := liqOrDefaultAsset(req.FeeAsset, g.defaultFeeAsset(listing))
	b := newEntryBuilder(g.realm)
	b.dr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketShortLiability), shortBasis)
	b.cr(b.acct(req.SleeveID, listing.QuoteAsset, BucketUnsettledCash), unsettledUsed)
	b.cr(b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), settledUsed)
	b.pair(b.inst(req.SleeveID, feeAsset, req.InstrumentID, BucketFeeExpense), b.acct(req.SleeveID, feeAsset, BucketSettledCash), req.Fee)
	b.signed(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketLiquidationAdjustment), mustSub(coverCost, shortBasis))
	b.pair(b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketShortInventory), b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), req.CloseQty)
	if req.CloseQty.Cmp(shortQty) == 0 {
		delete(g.lastBorrowAccrualUs, req.InstrumentID)
	}
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, listing.QuoteAsset); err != nil {
		return JournalEntry{}, err
	}
	return b.post(g, journalMeta{availUs: req.AvailUs, kind: "liquidation", corr: req.Correlation})
}

func liqOrDefaultAsset(v, d spec.AssetID) spec.AssetID {
	if v != "" {
		return v
	}
	return d
}

func (g *GLControl) liquidatePerpCross(req LiquidationPosting, inst spec.InstrumentSpec, listing spec.ListingSpec) (JournalEntry, error) {
	if !req.InsuranceCredit.IsZero() {
		return JournalEntry{}, fmt.Errorf("ledger: insurance_credit unsupported on cross liquidation")
	}
	ctx, err := g.preparePerpClose(perpCloseReq{sleeve: req.SleeveID, id: req.InstrumentID, inst: inst, listing: listing, closeQty: req.CloseQty, execPrice: req.ExecPrice})
	if err != nil {
		return JournalEntry{}, err
	}
	curLocked := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: listing.MarginAsset, InstrumentID: req.InstrumentID, Bucket: BucketLockedCollateral})
	releaseIM := curLocked
	if !ctx.isFull {
		if releaseIM, err = curLocked.MulDivFloor(req.CloseQty, ctx.openAbs); err != nil {
			return JournalEntry{}, err
		}
	}
	feeAsset := liqOrDefaultAsset(req.FeeAsset, listing.MarginAsset)
	b := newEntryBuilder(g.realm)
	postPerpCloseNotionalAndQty(b, ctx)
	b.pair(b.acct(req.SleeveID, listing.MarginAsset, BucketSettledCash), b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketLockedCollateral), releaseIM)
	b.pair(b.inst(req.SleeveID, feeAsset, req.InstrumentID, BucketFeeExpense), b.acct(req.SleeveID, feeAsset, BucketSettledCash), req.Fee)
	b.signed(b.inst(req.SleeveID, listing.MarginAsset, req.InstrumentID, BucketLiquidationAdjustment), mustNeg(ctx.pnl))
	b.signed(b.acct(req.SleeveID, listing.MarginAsset, BucketSettledCash), ctx.pnl)
	return b.post(g, journalMeta{availUs: req.AvailUs, kind: "liquidation", corr: req.Correlation})
}

func (g *GLControl) liquidatePerpIsolated(req LiquidationPosting, inst spec.InstrumentSpec, listing spec.ListingSpec) (JournalEntry, error) {
	ctx, err := g.preparePerpClose(perpCloseReq{sleeve: req.SleeveID, id: req.InstrumentID, inst: inst, listing: listing, closeQty: req.CloseQty, execPrice: req.ExecPrice})
	if err != nil {
		return JournalEntry{}, err
	}
	feeAsset := liqOrDefaultAsset(req.FeeAsset, listing.MarginAsset)
	b := newEntryBuilder(g.realm)
	postPerpCloseNotionalAndQty(b, ctx)
	preCredit, err := g.postIsolatedCloseFeeAndPnL(b, isoFeePnLReq{
		sleeve: req.SleeveID, id: req.InstrumentID, listing: listing, feeAsset: feeAsset, fee: req.Fee, pnl: ctx.pnl, pnlBucket: BucketLiquidationAdjustment,
	})
	if err != nil {
		return JournalEntry{}, err
	}
	markPx := req.MarkPrice
	if markPx.Sign() <= 0 {
		markPx = req.ExecPrice
	}
	if err := g.finishIsolatedClose(b, isolatedCloseArgs{
		ctx: ctx, preCredit: preCredit, markPx: markPx, insuranceCredit: req.InsuranceCredit, postTarget: req.PostFillIsolatedLocked, isLiq: true,
	}); err != nil {
		return JournalEntry{}, err
	}
	return b.post(g, journalMeta{availUs: req.AvailUs, kind: "liquidation", corr: req.Correlation})
}

type isoFeePnLReq struct {
	sleeve    string
	id        spec.InstrumentID
	listing   spec.ListingSpec
	feeAsset  spec.AssetID
	fee, pnl  fixed.Int128
	pnlBucket Bucket
}

func (g *GLControl) postIsolatedCloseFeeAndPnL(b *entryBuilder, r isoFeePnLReq) (fixed.Int128, error) {
	marginFee := fixed.Int128{}
	if r.feeAsset == r.listing.MarginAsset {
		marginFee = r.fee
		b.pair(b.inst(r.sleeve, r.listing.MarginAsset, r.id, BucketFeeExpense), b.inst(r.sleeve, r.listing.MarginAsset, r.id, BucketLockedCollateral), r.fee)
	} else if r.fee.Sign() > 0 {
		if g.settledCash(r.sleeve, r.feeAsset).Cmp(r.fee) < 0 {
			return fixed.Int128{}, ErrInsufficientCash
		}
		b.pair(b.inst(r.sleeve, r.feeAsset, r.id, BucketFeeExpense), b.acct(r.sleeve, r.feeAsset, BucketSettledCash), r.fee)
	}
	b.signed(b.inst(r.sleeve, r.listing.MarginAsset, r.id, BucketLockedCollateral), r.pnl)
	b.signed(b.inst(r.sleeve, r.listing.MarginAsset, r.id, r.pnlBucket), mustNeg(r.pnl))
	curLocked := g.balance(CoAKey{Realm: g.realm, SleeveID: r.sleeve, AssetID: r.listing.MarginAsset, InstrumentID: r.id, Bucket: BucketLockedCollateral})
	var m errMath
	return m.sub(m.add(curLocked, r.pnl), marginFee), m.err
}

func (g *GLControl) preparePerpClose(req perpCloseReq) (perpCloseCtx, error) {
	longQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.sleeve, AssetID: req.inst.BaseCurrency, InstrumentID: req.id, Bucket: BucketPositionInventory})
	shortQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.sleeve, AssetID: req.inst.BaseCurrency, InstrumentID: req.id, Bucket: BucketShortInventory})
	wasLong := longQty.Sign() > 0
	openAbs, bucket := shortQty, BucketPerpShortNotional
	if wasLong {
		openAbs, bucket = longQty, BucketPerpLongNotional
	}
	if openAbs.IsZero() || req.closeQty.Cmp(openAbs) > 0 {
		return perpCloseCtx{}, ErrConservationViolation
	}
	curNotional := g.balance(CoAKey{Realm: g.realm, SleeveID: req.sleeve, AssetID: req.listing.MarginAsset, InstrumentID: req.id, Bucket: bucket})
	isFull := req.closeQty.Cmp(openAbs) == 0
	var m errMath
	released := curNotional
	if !isFull {
		released = m.mulFloor(curNotional, req.closeQty, openAbs)
	}
	execNotional := m.mulFloor(req.closeQty, req.execPrice, fixed.ScaleInt128)
	pnl := m.sub(released, execNotional)
	if wasLong {
		pnl = m.sub(execNotional, released)
	}
	return perpCloseCtx{req: req, wasLong: wasLong, isFull: isFull, openAbs: openAbs, curNotional: curNotional, releasedNotional: released, pnl: pnl}, m.err
}

func postPerpCloseNotionalAndQty(b *entryBuilder, ctx perpCloseCtx) {
	r := ctx.req
	if ctx.wasLong {
		b.pair(b.acct(r.sleeve, r.listing.MarginAsset, BucketPerpNotionalClearing), b.inst(r.sleeve, r.listing.MarginAsset, r.id, BucketPerpLongNotional), ctx.releasedNotional)
		b.pair(b.acct(r.sleeve, r.inst.BaseCurrency, BucketTradingClearing), b.inst(r.sleeve, r.inst.BaseCurrency, r.id, BucketPositionInventory), r.closeQty)
		return
	}
	b.pair(b.inst(r.sleeve, r.listing.MarginAsset, r.id, BucketPerpShortNotional), b.acct(r.sleeve, r.listing.MarginAsset, BucketPerpNotionalClearing), ctx.releasedNotional)
	b.pair(b.inst(r.sleeve, r.inst.BaseCurrency, r.id, BucketShortInventory), b.acct(r.sleeve, r.inst.BaseCurrency, BucketTradingClearing), r.closeQty)
}

type isolatedCloseArgs struct {
	ctx                                perpCloseCtx
	preCredit, markPx, insuranceCredit fixed.Int128
	postTarget                         *fixed.Int128
	isLiq                              bool
}

func (g *GLControl) finishIsolatedClose(b *entryBuilder, args isolatedCloseArgs) error {
	if args.isLiq && g.realm.Env == spec.EnvBacktest && args.insuranceCredit.Sign() > 0 {
		return fmt.Errorf("ledger: insurance_credit unsupported in backtest")
	}
	req := args.ctx.req
	if args.insuranceCredit.Sign() > 0 {
		b.pair(b.inst(req.sleeve, req.listing.MarginAsset, req.id, BucketLockedCollateral), b.inst(req.sleeve, req.listing.MarginAsset, req.id, BucketLiquidationAdjustment), args.insuranceCredit)
	}
	postCredit, err := args.preCredit.Add(args.insuranceCredit)
	if err != nil {
		return err
	}
	if args.ctx.isFull {
		return finishIsolatedFullClose(b, args, postCredit)
	}
	return g.finishIsolatedPartial(b, args, postCredit)
}

func finishIsolatedFullClose(b *entryBuilder, args isolatedCloseArgs, postCredit fixed.Int128) error {
	if postCredit.IsZero() {
		return nil
	}
	req := args.ctx.req
	lockedKey := b.inst(req.sleeve, req.listing.MarginAsset, req.id, BucketLockedCollateral)
	if args.isLiq && args.preCredit.Sign() < 0 && args.insuranceCredit.Sign() > 0 {
		absDiff, err := postCredit.Abs()
		if err != nil {
			return err
		}
		if absDiff.Cmp(fixed.Int128FromRaw(1)) <= 0 {
			b.signed(lockedKey, mustNeg(postCredit))
			b.signed(b.inst(req.sleeve, req.listing.MarginAsset, req.id, BucketRoundingDust), postCredit)
			return nil
		}
	}
	if postCredit.Sign() > 0 {
		b.pair(b.acct(req.sleeve, req.listing.MarginAsset, BucketSettledCash), lockedKey, postCredit)
		return nil
	}
	b.pair(lockedKey, b.inst(req.sleeve, req.listing.MarginAsset, req.id, BucketLiquidationAdjustment), mustNeg(postCredit))
	return nil
}

func (g *GLControl) finishIsolatedPartial(b *entryBuilder, args isolatedCloseArgs, postCredit fixed.Int128) error {
	req := args.ctx.req
	lockedKey := b.inst(req.sleeve, req.listing.MarginAsset, req.id, BucketLockedCollateral)
	cashKey := b.acct(req.sleeve, req.listing.MarginAsset, BucketSettledCash)
	if args.postTarget != nil {
		return g.applyIsolatedPartialTarget(b, req, postCredit, *args.postTarget)
	}
	remRequired, err := g.resolveIsolatedPartialTarget(args)
	if err != nil {
		return err
	}
	release, err := postCredit.Sub(remRequired)
	if err != nil || release.Sign() <= 0 {
		return err
	}
	b.pair(cashKey, lockedKey, release)
	return nil
}

func (g *GLControl) applyIsolatedPartialTarget(b *entryBuilder, req perpCloseReq, postCredit, target fixed.Int128) error {
	if target.Sign() < 0 {
		return ErrInsufficientMargin
	}
	delta, err := target.Sub(postCredit)
	if err != nil || delta.IsZero() {
		return err
	}
	lockedKey, cashKey := b.inst(req.sleeve, req.listing.MarginAsset, req.id, BucketLockedCollateral), b.acct(req.sleeve, req.listing.MarginAsset, BucketSettledCash)
	if delta.Sign() < 0 {
		b.pair(cashKey, lockedKey, mustNeg(delta))
		return nil
	}
	flow, err := b.cashFlowDelta(req.sleeve, req.listing.MarginAsset)
	if err != nil {
		return err
	}
	if avail, err := g.settledCash(req.sleeve, req.listing.MarginAsset).Add(flow); err != nil || avail.Cmp(delta) < 0 {
		return ErrInsufficientCash
	}
	b.pair(lockedKey, cashKey, delta)
	return nil
}

func (g *GLControl) resolveIsolatedPartialTarget(args isolatedCloseArgs) (fixed.Int128, error) {
	req := args.ctx.req
	remAbs, _ := args.ctx.openAbs.Sub(req.closeQty)
	remSigned := remAbs
	if !args.ctx.wasLong {
		remSigned = mustNeg(remAbs)
	}
	mCtx := spec.MarginContext{Realm: g.realm, Venue: g.venue, Listing: req.listing, MarginMode: spec.MarginIsolated, PositionQty: remSigned, MarkPrice: args.markPx}
	remIM, err := g.marginRule.InitialMargin(mCtx)
	if err != nil {
		return fixed.Int128{}, err
	}
	remMM, err := g.marginRule.MaintenanceMargin(mCtx)
	if err != nil {
		return fixed.Int128{}, err
	}
	var m errMath
	remNotional, markNotional := m.sub(args.ctx.curNotional, args.ctx.releasedNotional), m.mulFloor(remAbs, args.markPx, fixed.ScaleInt128)
	remUnreal := m.sub(remNotional, markNotional)
	if args.ctx.wasLong {
		remUnreal = m.sub(markNotional, remNotional)
	}
	return m.add(maxInt128(remIM, remMM), maxInt128(fixed.Int128{}, mustNeg(remUnreal))), m.err
}

package ledger

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type BorrowFeePosting struct {
	AvailUs         int64
	SleeveID        string
	InstrumentID    spec.InstrumentID
	Marks           MarkLookup
	SettledOverride *fixed.Int128
	Correlation     spec.CorrelationEnvelope
}

func krxShortInitialMargin(ctx spec.MarginContext) (fixed.Int128, error) {
	postQty, err := ctx.PositionQty.Add(ctx.OrderDeltaQty)
	if err != nil || postQty.Sign() >= 0 {
		return fixed.Int128{}, err
	}
	absPost, _ := postQty.Abs()
	shortMV, err := absPost.MulDivCeil(ctx.MarkPrice, fixed.ScaleInt128)
	if err != nil {
		return fixed.Int128{}, err
	}
	return maxInt128(ctx.ShortLiability, shortMV).FeeCeil(ctx.Listing.ShortInitialMarginBps)
}

func krxShortMaintenanceMargin(ctx spec.MarginContext) (fixed.Int128, error) {
	postQty, err := ctx.PositionQty.Add(ctx.OrderDeltaQty)
	if err != nil || postQty.Sign() >= 0 {
		return fixed.Int128{}, err
	}
	var m errMath
	absPost, _ := postQty.Abs()
	shortMV := m.mulCeil(absPost, ctx.MarkPrice, fixed.ScaleInt128)
	basis := maxInt128(ctx.ShortLiability, shortMV)
	reqColl := m.mulCeil(basis, fixed.Int128FromRaw(ctx.Listing.ShortMaintenanceCollateralBps.Int64()), fixed.Int128FromRaw(fixed.BpsDenom))
	return maxInt128(fixed.Int128{}, m.sub(reqColl, shortMV)), m.err
}

func (g *GLControl) ApplyBorrowFee(req BorrowFeePosting) ([]JournalEntry, error) {
	if err := req.InstrumentID.Validate(); err != nil {
		return nil, err
	}
	return g.withRollback(func() ([]JournalEntry, error) {
		inst, err := g.instrument(req.InstrumentID)
		if err != nil {
			return nil, err
		}
		listing, err := g.listingAt(req.InstrumentID, req.AvailUs)
		if err != nil || inst.InstrumentID.MarketType == spec.MarketPerp {
			return nil, err
		}
		fee, err := g.computeBorrowFeeAmt(req, inst, listing)
		if err != nil || fee.IsZero() {
			return nil, err
		}
		b := newEntryBuilder(g.realm)
		g.postCashOrBorrowPayable(b, cashOrPayableReq{sleeve: req.SleeveID, quote: listing.QuoteAsset, id: req.InstrumentID, expBucket: BucketBorrowExpense, amt: fee})
		return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "borrow_fee", corr: req.Correlation})
	})
}

func (g *GLControl) computeBorrowFeeAmt(req BorrowFeePosting, inst spec.InstrumentSpec, listing spec.ListingSpec) (fixed.Int128, error) {
	if req.SettledOverride != nil {
		fee := *req.SettledOverride
		if fee.Sign() < 0 {
			return fixed.Int128{}, fixed.ErrNegative
		}
		if req.AvailUs > g.lastBorrowAccrualUs[req.InstrumentID] {
			g.lastBorrowAccrualUs[req.InstrumentID] = req.AvailUs
		}
		return fee, nil
	}
	shortQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketShortInventory})
	lastUs := g.lastBorrowAccrualUs[req.InstrumentID]
	if shortQty.Sign() <= 0 || lastUs == 0 {
		if shortQty.Sign() > 0 && req.AvailUs > 0 {
			g.lastBorrowAccrualUs[req.InstrumentID] = req.AvailUs
		}
		return fixed.Int128{}, nil
	}
	if req.AvailUs <= lastUs {
		return fixed.Int128{}, nil
	}
	cal, err := g.executionCalendar(listing)
	if err != nil {
		return fixed.Int128{}, err
	}
	days := cal.TradingDateAt(req.AvailUs).DaysSince(cal.TradingDateAt(lastUs))
	if days <= 0 {
		return fixed.Int128{}, nil
	}
	markPx, err := g.resolvePositionMark(equityQuery{nowUs: req.AvailUs, quoteAsset: listing.QuoteAsset, marks: req.Marks}, req.SleeveID, req.InstrumentID, -1)
	if err != nil {
		return fixed.Int128{}, err
	}
	g.lastBorrowAccrualUs[req.InstrumentID] = req.AvailUs
	var m errMath
	shortMV := m.mulCeil(shortQty, markPx, fixed.ScaleInt128)
	shortLiab := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: listing.QuoteAsset, InstrumentID: req.InstrumentID, Bucket: BucketShortLiability})
	rateDays, err := fixed.CheckedMulInt64(listing.DefaultBorrowFeeBps.Int64(), days)
	if err != nil {
		return fixed.Int128{}, err
	}
	return m.mulCeil(maxInt128(shortLiab, shortMV), fixed.Int128FromRaw(rateDays), fixed.Int128FromRaw(fixed.BpsDenom*365)), m.err
}

type cashOrPayableReq struct {
	sleeve    string
	quote     spec.AssetID
	id        spec.InstrumentID
	expBucket Bucket
	amt       fixed.Int128
}

func (g *GLControl) postCashOrBorrowPayable(b *entryBuilder, r cashOrPayableReq) {
	b.dr(b.inst(r.sleeve, r.quote, r.id, r.expBucket), r.amt)
	delta, err := b.cashFlowDelta(r.sleeve, r.quote)
	if err != nil {
		b.err = err
		return
	}
	cash, err := g.settledCash(r.sleeve, r.quote).Add(delta)
	if err != nil {
		b.err = err
		return
	}
	if cash.Cmp(r.amt) >= 0 {
		b.cr(b.acct(r.sleeve, r.quote, BucketSettledCash), r.amt)
		return
	}
	if cash.Sign() > 0 {
		unpaid, _ := r.amt.Sub(cash)
		b.cr(b.acct(r.sleeve, r.quote, BucketSettledCash), cash)
		b.cr(b.inst(r.sleeve, r.quote, r.id, BucketBorrowPayable), unpaid)
		return
	}
	b.cr(b.inst(r.sleeve, r.quote, r.id, BucketBorrowPayable), r.amt)
}

func (g *GLControl) applyShortOpen(req FillPosting, inst spec.InstrumentSpec, listing spec.ListingSpec, shortQty fixed.Int128) ([]JournalEntry, error) {
	if !listing.AllowShort {
		return nil, ErrInsufficientMargin
	}
	maturityUs, err := g.shortMaturityAvailUs(req.AvailUs, listing.ShortMaturityDays)
	if err != nil {
		return nil, err
	}
	if g.realm.Env != spec.EnvBacktest && req.LocateID == "" {
		return nil, ErrLocateRequired
	}
	proceeds, err := req.Qty.MulDivFloor(req.Price, fixed.ScaleInt128)
	if err != nil {
		return nil, err
	}
	feeAsset := g.fillFeeAsset(req, listing)
	b := newEntryBuilder(g.realm)
	if err := g.postSaleProceeds(b, proceedsCtx{req: req, listing: listing, feeAsset: feeAsset, proceeds: proceeds, source: SettlementShortSale}); err != nil {
		return nil, err
	}
	b.cr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketShortLiability), proceeds)
	b.pair(b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketShortInventory), req.Qty)
	g.appendShortLot(CostLot{
		SleeveID: req.SleeveID, InstrumentID: req.InstrumentID, IsShort: true,
		Qty: req.Qty, CostBasis: proceeds, OpenedAvailUs: req.AvailUs, MaturityAvailUs: maturityUs, LocateID: req.LocateID,
	})
	if shortQty.IsZero() {
		g.lastBorrowAccrualUs[req.InstrumentID] = req.AvailUs
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "fill", corr: req.Correlation})
}

func (g *GLControl) applyShortCover(req FillPosting, inst spec.InstrumentSpec, listing spec.ListingSpec, shortQty fixed.Int128) ([]JournalEntry, error) {
	shortBasis, err := g.consumeShortLotsFIFO(req.SleeveID, req.InstrumentID, req.Qty)
	if err != nil {
		return nil, err
	}
	var m errMath
	coverCost := m.mulFloor(req.Qty, req.Price, fixed.ScaleInt128)
	feeAsset := g.fillFeeAsset(req, listing)
	totalOut := m.add(coverCost, req.Tax)
	if feeAsset == listing.QuoteAsset {
		totalOut = m.add(totalOut, req.Fee)
	}
	if m.err != nil {
		return nil, m.err
	}
	unsettledUsed, settledUsed, err := g.splitCoverSettlement(coverSettleReq{
		sleeve: req.SleeveID, id: req.InstrumentID, listing: listing, totalCashOut: totalOut, availUs: req.AvailUs,
	})
	if err != nil {
		return nil, err
	}
	if g.settledCash(req.SleeveID, listing.QuoteAsset).Cmp(settledUsed) < 0 {
		return nil, ErrInsufficientCash
	}
	if feeAsset != listing.QuoteAsset && g.settledCash(req.SleeveID, feeAsset).Cmp(req.Fee) < 0 {
		return nil, ErrInsufficientCash
	}
	b := newEntryBuilder(g.realm)
	buildShortCoverLines(b, req, coverLinesCtx{inst: inst, listing: listing, feeAsset: feeAsset, shortBasis: shortBasis, coverCost: coverCost, unsettledUsed: unsettledUsed, settledUsed: settledUsed})
	if req.Qty.Cmp(shortQty) == 0 {
		delete(g.lastBorrowAccrualUs, req.InstrumentID)
	}
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, listing.QuoteAsset); err != nil {
		return nil, err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "fill", corr: req.Correlation})
}

type coverLinesCtx struct {
	inst                                              spec.InstrumentSpec
	listing                                           spec.ListingSpec
	feeAsset                                          spec.AssetID
	shortBasis, coverCost, unsettledUsed, settledUsed fixed.Int128
}

func buildShortCoverLines(b *entryBuilder, req FillPosting, ctx coverLinesCtx) {
	q := ctx.listing.QuoteAsset
	b.dr(b.inst(req.SleeveID, q, req.InstrumentID, BucketShortLiability), ctx.shortBasis)
	b.cr(b.acct(req.SleeveID, q, BucketUnsettledCash), ctx.unsettledUsed)
	b.cr(b.acct(req.SleeveID, q, BucketSettledCash), ctx.settledUsed)
	if ctx.feeAsset == q {
		b.dr(b.inst(req.SleeveID, q, req.InstrumentID, BucketFeeExpense), req.Fee)
	} else {
		b.pair(b.inst(req.SleeveID, ctx.feeAsset, req.InstrumentID, BucketFeeExpense), b.acct(req.SleeveID, ctx.feeAsset, BucketSettledCash), req.Fee)
	}
	b.dr(b.inst(req.SleeveID, q, req.InstrumentID, BucketTaxExpense), req.Tax)
	pnl, _ := ctx.shortBasis.Sub(ctx.coverCost)
	b.signed(b.inst(req.SleeveID, q, req.InstrumentID, BucketRealizedPnL), mustNeg(pnl))
	b.pair(b.inst(req.SleeveID, ctx.inst.BaseCurrency, req.InstrumentID, BucketShortInventory), b.acct(req.SleeveID, ctx.inst.BaseCurrency, BucketTradingClearing), req.Qty)
}

type coverSettleReq struct {
	sleeve       string
	id           spec.InstrumentID
	listing      spec.ListingSpec
	totalCashOut fixed.Int128
	availUs      int64
}

func (g *GLControl) splitCoverSettlement(req coverSettleReq) (fixed.Int128, fixed.Int128, error) {
	maxMatUs := req.availUs
	if n := g.settlementDays(); n > 0 {
		cal, err := g.executionCalendar(req.listing)
		if err != nil {
			return fixed.Int128{}, fixed.Int128{}, err
		}
		maxMatUs = cal.DayStartMicros(cal.AddTradingDays(cal.TradingDateAt(req.availUs), n))
	}
	availUnsettled, err := g.shortSaleUnsettledTotal(req.sleeve, req.listing.QuoteAsset, maxMatUs)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, err
	}
	unsettledUsed := minInt128(req.totalCashOut, availUnsettled)
	settledUsed, err := req.totalCashOut.Sub(unsettledUsed)
	if err != nil {
		return fixed.Int128{}, fixed.Int128{}, err
	}
	if err := g.consumeShortSalePending(pendingConsumeQuery{
		sleeve: req.sleeve, id: req.id, asset: req.listing.QuoteAsset, amt: unsettledUsed, maxMaturityUs: maxMatUs,
	}); err != nil {
		return fixed.Int128{}, fixed.Int128{}, err
	}
	return unsettledUsed, settledUsed, nil
}

func (g *GLControl) shortSaleUnsettledTotal(sleeve string, asset spec.AssetID, maxMaturityUs int64) (fixed.Int128, error) {
	var m errMath
	var sum fixed.Int128
	for _, p := range g.pendingSettlements {
		if p.SleeveID == sleeve && p.Asset == asset && p.SourceKind == SettlementShortSale && (maxMaturityUs == 0 || p.MaturityAvailUs <= maxMaturityUs) {
			sum = m.add(sum, p.RemainingAmount)
		}
	}
	return sum, m.err
}

type pendingConsumeQuery struct {
	sleeve        string
	id            spec.InstrumentID
	asset         spec.AssetID
	amt           fixed.Int128
	maxMaturityUs int64
}

func (g *GLControl) consumeShortSalePending(q pendingConsumeQuery) error {
	rem := q.amt
	for _, sameID := range [2]bool{true, false} {
		if rem.IsZero() {
			return nil
		}
		rem = g.drainPendingWhere(rem, func(p PendingSettlement) bool {
			return p.SleeveID == q.sleeve && p.Asset == q.asset && p.SourceKind == SettlementShortSale &&
				(!sameID || p.InstrumentID == q.id) && (q.maxMaturityUs == 0 || p.MaturityAvailUs <= q.maxMaturityUs)
		})
	}
	if !rem.IsZero() {
		return ErrInsufficientCash
	}
	return nil
}

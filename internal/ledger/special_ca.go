package ledger

import (
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func (g *GLControl) applyTenderProRata(req CorpActionPosting, inst spec.InstrumentSpec, listing spec.ListingSpec, openQty fixed.Int128) ([]JournalEntry, error) {
	if openQty.Sign() <= 0 {
		return nil, nil
	}
	acceptQty, err := resolveActionTargetQty(openQty, req, inst.AllowFractionalQty)
	if err != nil || acceptQty.Sign() <= 0 {
		return nil, err
	}
	if sellable, _ := openQty.Sub(g.lockedQtyVal(req.SleeveID, inst.BaseCurrency, req.InstrumentID)); acceptQty.Cmp(sellable) > 0 {
		return nil, ErrSharesLocked
	}
	return g.postImmediateCashout(req, inst, listing, acceptQty)
}

func (g *GLControl) applyAppraisalLock(req CorpActionPosting, inst spec.InstrumentSpec, openQty fixed.Int128) ([]JournalEntry, error) {
	curLocked := g.lockedQtyVal(req.SleeveID, inst.BaseCurrency, req.InstrumentID)
	unlocked, _ := openQty.Sub(curLocked)
	if openQty.Sign() <= 0 || unlocked.Sign() <= 0 {
		return nil, nil
	}
	lockAdd, err := resolveActionTargetQty(unlocked, req, inst.AllowFractionalQty)
	if err != nil || lockAdd.Sign() <= 0 {
		return nil, err
	}
	nextLocked, err := curLocked.Add(minInt128(lockAdd, unlocked))
	if err != nil {
		return nil, err
	}
	g.setLockedQtyVal(req.SleeveID, inst.BaseCurrency, req.InstrumentID, minInt128(nextLocked, openQty))
	return nil, nil
}

func (g *GLControl) applyAppraisalSettle(req CorpActionPosting, inst spec.InstrumentSpec, listing spec.ListingSpec) ([]JournalEntry, error) {
	curLocked := g.lockedQtyVal(req.SleeveID, inst.BaseCurrency, req.InstrumentID)
	if curLocked.Sign() <= 0 {
		return nil, nil
	}
	settleQty := curLocked
	if req.AllocationOverride != nil || req.Num > 0 {
		var err error
		if settleQty, err = resolveActionTargetQty(curLocked, req, inst.AllowFractionalQty); err != nil {
			return nil, err
		}
	}
	if settleQty = minInt128(settleQty, curLocked); settleQty.Sign() <= 0 {
		return nil, nil
	}
	nextLocked, _ := curLocked.Sub(settleQty)
	g.setLockedQtyVal(req.SleeveID, inst.BaseCurrency, req.InstrumentID, nextLocked)
	return g.postImmediateCashout(req, inst, listing, settleQty)
}

func resolveActionTargetQty(baseQty fixed.Int128, req CorpActionPosting, allowFractional bool) (fixed.Int128, error) {
	if req.AllocationOverride != nil {
		return req.AllocationOverride.NewShares, nil
	}
	return scaleQtyFloor(baseQty, req.Num, req.Den, allowFractional)
}

func (g *GLControl) postImmediateCashout(req CorpActionPosting, inst spec.InstrumentSpec, listing spec.ListingSpec, qty fixed.Int128) ([]JournalEntry, error) {
	var m errMath
	proceeds := m.mulFloor(qty, req.CashPerShare, fixed.ScaleInt128)
	tax, err := proceeds.FeeCeil(req.TaxBps)
	if err != nil {
		return nil, err
	}
	costBasis, err := g.consumeOpenLotsFIFO(req.SleeveID, req.InstrumentID, qty)
	if err != nil {
		return nil, err
	}
	b := newEntryBuilder(g.realm)
	netCash := m.sub(proceeds, tax)
	b.signed(b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), netCash)
	b.dr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketTaxExpense), tax)
	b.cr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketPositionCost), costBasis)
	b.signed(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketRealizedPnL), m.sub(costBasis, proceeds))
	b.pair(b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketPositionInventory), qty)
	if m.err != nil {
		return nil, m.err
	}
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, listing.QuoteAsset); err != nil {
		return nil, err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "corp_action", corr: req.Correlation})
}

type lockedRescaleReq struct {
	sleeve   string
	base     spec.AssetID
	id       spec.InstrumentID
	num, den int64
	capQty   fixed.Int128
}

func (g *GLControl) rescaleLockedQtyRatio(req lockedRescaleReq) error {
	cur := g.lockedQtyVal(req.sleeve, req.base, req.id)
	if cur.Sign() <= 0 {
		return nil
	}
	inst, err := g.instrument(req.id)
	if err != nil {
		return err
	}
	scaled, err := scaleQtyFloor(cur, req.num, req.den, inst.AllowFractionalQty)
	if err != nil {
		return err
	}
	g.setLockedQtyVal(req.sleeve, req.base, req.id, minInt128(scaled, req.capQty))
	return nil
}

type stalenessSpec struct {
	nowUs, tsUs int64
	cal         spec.Calendar
	durStr      string
	maxSessions int
	isMark      bool
}

func (g *GLControl) checkStaleness(s stalenessSpec) error {
	staleErr := ErrStaleFX
	if s.isMark {
		staleErr = ErrStaleMark
	}
	if s.tsUs <= 0 || s.tsUs > s.nowUs {
		return staleErr
	}
	if !s.cal.Is24x7() && s.maxSessions > 0 {
		if s.cal.PrevOrSameTradingDay(s.cal.TradingDateAt(s.nowUs)).After(s.cal.AddTradingDays(s.cal.TradingDateAt(s.tsUs), s.maxSessions)) {
			return staleErr
		}
		return nil
	}
	var durUs int64
	if s.durStr != "" {
		d, err := time.ParseDuration(s.durStr)
		if err != nil {
			return staleErr
		}
		durUs = d.Microseconds()
	}
	if limitUs := max(durUs, g.minStalenessUs); limitUs > 0 && s.nowUs-s.tsUs > limitUs {
		return staleErr
	}
	return nil
}

func (g *GLControl) resolveFX(nowUs int64, from, to spec.AssetID, fx FXLookup) (fixed.Int128, error) {
	if from == to {
		return fixed.ScaleInt128, nil
	}
	if fx == nil {
		return fixed.Int128{}, ErrStaleFX
	}
	cal, err := spec.CalendarByName(g.venue.ExecutionCalendar)
	if err != nil {
		return fixed.Int128{}, err
	}
	if rate, ts, ok := fx(from, to); ok && rate.Sign() > 0 {
		return rate, g.checkStaleness(stalenessSpec{nowUs: nowUs, tsUs: ts, cal: cal, durStr: g.venue.MaxFXStalenessDuration, maxSessions: g.venue.MaxFXStalenessSessions})
	}
	if invRate, invTs, ok := fx(to, from); ok && invRate.Sign() > 0 {
		if err := g.checkStaleness(stalenessSpec{nowUs: nowUs, tsUs: invTs, cal: cal, durStr: g.venue.MaxFXStalenessDuration, maxSessions: g.venue.MaxFXStalenessSessions}); err != nil {
			return fixed.Int128{}, err
		}
		return fixed.ScaleInt128.MulDivFloor(fixed.ScaleInt128, invRate)
	}
	return fixed.Int128{}, ErrStaleFX
}

func (g *GLControl) resolveAssetToQuoteFX(q equityQuery, asset spec.AssetID) (fixed.Int128, error) {
	if asset == q.quoteAsset {
		return fixed.ScaleInt128, nil
	}
	if rate, err := g.resolveFX(q.nowUs, asset, q.quoteAsset, q.fx); err == nil {
		return rate, nil
	}
	if asset == spec.AssetBNB && q.marks != nil {
		if bnbRate, ok, bErr := g.resolveBNBViaSpot(q); bErr != nil {
			return fixed.Int128{}, bErr
		} else if ok {
			return bnbRate, nil
		}
	}
	return fixed.Int128{}, ErrStaleFX
}

func (g *GLControl) resolveBNBViaSpot(q equityQuery) (fixed.Int128, bool, error) {
	candidates := [4]spec.AssetID{q.quoteAsset, spec.AssetUSDT, spec.AssetUSDC, spec.AssetUSD}
	for _, qc := range candidates {
		if qc == "" || qc == spec.AssetBNB {
			continue
		}
		pair := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BNB" + string(qc)}
		px, ok, err := g.checkSpotPairMark(q, pair)
		if err != nil {
			return fixed.Int128{}, false, err
		}
		if !ok {
			continue
		}
		if qRate, err := g.resolveFX(q.nowUs, qc, q.quoteAsset, q.fx); err == nil {
			bnbRate, err := px.MulDivFloor(qRate, fixed.ScaleInt128)
			return bnbRate, err == nil, err
		}
	}
	return fixed.Int128{}, false, nil
}

func (g *GLControl) checkSpotPairMark(q equityQuery, pair spec.InstrumentID) (fixed.Int128, bool, error) {
	mq, ok := q.marks(pair)
	if !ok {
		return fixed.Int128{}, false, nil
	}
	px, ts := selectMarkPriceAndTs(mq, spec.MarketSpot, 0)
	listing, err := g.listingAt(pair, q.nowUs)
	if px.Sign() <= 0 || err != nil {
		return fixed.Int128{}, false, nil
	}
	cal, err := g.executionCalendar(listing)
	if err != nil {
		return fixed.Int128{}, false, nil
	}
	if err := g.checkStaleness(stalenessSpec{nowUs: q.nowUs, tsUs: ts, cal: cal, durStr: listing.MaxMarkStalenessDuration, maxSessions: listing.MaxMarkStalenessSessions, isMark: true}); err != nil {
		return fixed.Int128{}, false, err
	}
	return px, true, nil
}

func (g *GLControl) resolvePositionMark(q equityQuery, sleeve string, id spec.InstrumentID, posSign int) (fixed.Int128, error) {
	if specMap := g.entitlementSpecs[sleeve]; specMap != nil {
		if es, ok := specMap[id]; ok {
			return g.resolveEntitlementIntrinsic(q, es)
		}
	}
	if q.marks == nil {
		return fixed.Int128{}, ErrStaleMark
	}
	mq, ok := q.marks(id)
	if !ok {
		return fixed.Int128{}, ErrStaleMark
	}
	return g.verifyMarkQuote(q.nowUs, id, mq, posSign)
}

func (g *GLControl) verifyMarkQuote(nowUs int64, id spec.InstrumentID, mq MarkQuote, posSign int) (fixed.Int128, error) {
	px, ts := selectMarkPriceAndTs(mq, id.MarketType, posSign)
	listing, err := g.listingAt(id, nowUs)
	if px.Sign() <= 0 || err != nil {
		return fixed.Int128{}, errOrStaleMark(err)
	}
	cal, err := g.executionCalendar(listing)
	if err != nil {
		return fixed.Int128{}, err
	}
	if err := g.checkStaleness(stalenessSpec{nowUs: nowUs, tsUs: ts, cal: cal, durStr: listing.MaxMarkStalenessDuration, maxSessions: listing.MaxMarkStalenessSessions, isMark: true}); err != nil {
		return fixed.Int128{}, err
	}
	return px, nil
}

func errOrStaleMark(err error) error {
	if err != nil {
		return err
	}
	return ErrStaleMark
}

func (g *GLControl) resolveEntitlementIntrinsic(q equityQuery, es EntitlementSpec) (fixed.Int128, error) {
	mq, ok := lookupMark(q.marks, es.UnderlyingInstrumentID)
	if !ok {
		return fixed.Int128{}, ErrStaleMark
	}
	px, err := g.verifyMarkQuote(q.nowUs, es.UnderlyingInstrumentID, mq, 1)
	if err != nil {
		return fixed.Int128{}, err
	}
	intrinsic, err := px.Sub(es.SubscriptionPrice)
	if err != nil || intrinsic.Sign() <= 0 {
		return fixed.Int128{}, err
	}
	return intrinsic, nil
}

func lookupMark(marks MarkLookup, id spec.InstrumentID) (MarkQuote, bool) {
	if marks == nil {
		return MarkQuote{}, false
	}
	return marks(id)
}

func selectMarkPriceAndTs(mq MarkQuote, mkt spec.MarketType, posSign int) (fixed.Int128, int64) {
	if mkt != spec.MarketPerp && posSign > 0 && mq.BidPrice.Sign() > 0 {
		if mq.BidTsUtcUs != 0 {
			return mq.BidPrice, mq.BidTsUtcUs
		}
		return mq.BidPrice, mq.TsUtcUs
	}
	if mkt != spec.MarketPerp && posSign < 0 && mq.AskPrice.Sign() > 0 {
		if mq.AskTsUtcUs != 0 {
			return mq.AskPrice, mq.AskTsUtcUs
		}
		return mq.AskPrice, mq.TsUtcUs
	}
	if mq.Price.Sign() > 0 {
		return mq.Price, mq.TsUtcUs
	}
	return mq.IndexPrice, mq.TsUtcUs
}

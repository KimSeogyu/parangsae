package ledger

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type GLControl struct {
	realm                 spec.Realm
	reg                   *spec.Registry
	venue                 spec.VenueSpec
	interner              spec.InstrumentInterner
	marginRule            spec.MarginRule
	minStalenessUs        int64
	balances              map[CoAKey]fixed.Int128
	openLots              []CostLot
	shortLots             []CostLot
	pendingSettlements    []PendingSettlement
	lockedQty             map[CoAKey]fixed.Int128
	entitlementSpecs      map[string]map[spec.InstrumentID]EntitlementSpec
	lastInterestAccrualUs map[spec.AssetID]int64
	lastBorrowAccrualUs   map[spec.InstrumentID]int64
	nextSeq               uint64
	nextPendingID         uint64
}

func NewGLControl(realm spec.Realm, reg *spec.Registry, interner spec.InstrumentInterner, marginRule spec.MarginRule) (*GLControl, error) {
	if err := realm.Validate(); err != nil {
		return nil, err
	}
	if reg == nil {
		return nil, fmt.Errorf("ledger: registry required")
	}
	venue, err := reg.Venue(realm.VenueID)
	if err != nil {
		return nil, err
	}
	if marginRule == nil {
		marginRule = defaultMarginRule{}
	}
	return &GLControl{
		realm: realm, reg: reg, venue: venue, interner: interner, marginRule: marginRule,
		balances: make(map[CoAKey]fixed.Int128), lockedQty: make(map[CoAKey]fixed.Int128),
		entitlementSpecs:      make(map[string]map[spec.InstrumentID]EntitlementSpec),
		lastInterestAccrualUs: make(map[spec.AssetID]int64),
		lastBorrowAccrualUs:   make(map[spec.InstrumentID]int64),
		nextSeq:               1, nextPendingID: 1,
	}, nil
}

type defaultMarginRule struct{}

func (defaultMarginRule) InitialMargin(ctx spec.MarginContext) (fixed.Int128, error) {
	if ctx.Listing.InstrumentID.MarketType == spec.MarketPerp {
		return cexPerpInitialMargin(ctx)
	}
	if ctx.Listing.AllowShort {
		return krxShortInitialMargin(ctx)
	}
	return fixed.Int128{}, nil
}

func (defaultMarginRule) MaintenanceMargin(ctx spec.MarginContext) (fixed.Int128, error) {
	if ctx.Listing.InstrumentID.MarketType == spec.MarketPerp {
		return cexPerpMaintenanceMargin(ctx)
	}
	if ctx.Listing.AllowShort {
		return krxShortMaintenanceMargin(ctx)
	}
	return fixed.Int128{}, nil
}

func (g *GLControl) SetMinStalenessDuration(d time.Duration) {
	if d <= 0 {
		g.minStalenessUs = 0
		return
	}
	g.minStalenessUs = d.Microseconds()
}

func (g *GLControl) Snapshot() (GLSnapshot, error) {
	return GLSnapshot{
		Balances: maps.Clone(g.balances), OpenLots: slices.Clone(g.openLots), ShortLots: slices.Clone(g.shortLots),
		PendingSettlements: slices.Clone(g.pendingSettlements), LockedQty: maps.Clone(g.lockedQty),
		EntitlementSpecs:      cloneEntitlementMap(g.entitlementSpecs),
		LastInterestAccrualUs: maps.Clone(g.lastInterestAccrualUs),
		LastBorrowAccrualUs:   maps.Clone(g.lastBorrowAccrualUs),
		NextSeq:               g.nextSeq,
	}, nil
}

func (g *GLControl) Restore(snap GLSnapshot) error {
	if err := validateSnapshotData(g.realm, snap); err != nil {
		return err
	}
	g.balances = cloneOrMakeMap(snap.Balances)
	g.openLots = slices.Clone(snap.OpenLots)
	g.shortLots = slices.Clone(snap.ShortLots)
	g.pendingSettlements = slices.Clone(snap.PendingSettlements)
	g.lockedQty = cloneOrMakeMap(snap.LockedQty)
	g.entitlementSpecs = cloneEntitlementMap(snap.EntitlementSpecs)
	g.lastInterestAccrualUs = cloneOrMakeMap(snap.LastInterestAccrualUs)
	g.lastBorrowAccrualUs = cloneOrMakeMap(snap.LastBorrowAccrualUs)
	g.nextSeq = max(snap.NextSeq, 1)
	var maxPID uint64
	for _, p := range g.pendingSettlements {
		maxPID = max(maxPID, p.ID)
	}
	g.nextPendingID = maxPID + 1
	return nil
}

func (g *GLControl) Balance(key CoAKey) fixed.Int128 { return g.balances[key] }

func (g *GLControl) OpenLots(sleeveID string, id spec.InstrumentID) []CostLot {
	return filterLots(g.openLots, sleeveID, id)
}

func (g *GLControl) ShortLots(sleeveID string, id spec.InstrumentID) []CostLot {
	return filterLots(g.shortLots, sleeveID, id)
}

func filterLots(lots []CostLot, sleeveID string, id spec.InstrumentID) []CostLot {
	var out []CostLot
	for _, lot := range lots {
		if lot.SleeveID == sleeveID && lot.InstrumentID == id {
			out = append(out, lot)
		}
	}
	return out
}

func (g *GLControl) ApplyFill(req FillPosting) ([]JournalEntry, error) {
	if req.Qty.Sign() <= 0 || req.Price.Sign() <= 0 || req.Fee.Sign() < 0 || req.Tax.Sign() < 0 || !req.Side.Valid() {
		return nil, fmt.Errorf("ledger: invalid fill posting")
	}
	return g.withRollback(func() ([]JournalEntry, error) {
		if req.InstrumentID.MarketType == spec.MarketPerp {
			return g.applyPerpFill(req)
		}
		return g.applyNonPerpFill(req)
	})
}

func (g *GLControl) fillFeeAsset(req FillPosting, listing spec.ListingSpec) spec.AssetID {
	if req.FeeAsset != "" {
		return req.FeeAsset
	}
	return g.defaultFeeAsset(listing)
}

func (g *GLControl) applyNonPerpFill(req FillPosting) ([]JournalEntry, error) {
	inst, err := g.instrument(req.InstrumentID)
	if err != nil {
		return nil, err
	}
	listing, err := g.listingAt(req.InstrumentID, req.AvailUs)
	if err != nil {
		return nil, err
	}
	openQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketPositionInventory})
	shortQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketShortInventory})
	if req.Side == spec.SideBuy {
		if shortQty.Sign() > 0 {
			if req.Qty.Cmp(shortQty) > 0 {
				return nil, ErrSpotZeroCrossUnsupported
			}
			return g.applyShortCover(req, inst, listing, shortQty)
		}
		return g.applySpotBuy(req, inst, listing)
	}
	if openQty.Sign() > 0 {
		if req.Qty.Cmp(openQty) > 0 {
			return nil, ErrSpotZeroCrossUnsupported
		}
		return g.applySpotSell(req, inst, listing)
	}
	return g.applyShortOpen(req, inst, listing, shortQty)
}

func (g *GLControl) applySpotBuy(req FillPosting, inst spec.InstrumentSpec, listing spec.ListingSpec) ([]JournalEntry, error) {
	notional, err := req.Qty.MulDivFloor(req.Price, fixed.ScaleInt128)
	if err != nil {
		return nil, err
	}
	feeAsset := g.fillFeeAsset(req, listing)
	if feeAsset != listing.QuoteAsset && feeAsset != inst.BaseCurrency && !g.venue.AllowThirdPartyFeeAsset {
		return nil, fmt.Errorf("ledger: third-party fee asset %s disallowed on %s", feeAsset, g.venue.VenueID)
	}
	shortEnc, err := g.netShortLiabilityEncumbrance(req.SleeveID, listing.QuoteAsset)
	if err != nil {
		return nil, err
	}
	b := newEntryBuilder(g.realm)
	lotQty, err := g.buildSpotBuyLines(b, req, feeAsset, spotBuyCtx{inst: inst, listing: listing, notional: notional, shortEnc: shortEnc})
	if err != nil {
		return nil, err
	}
	g.appendOpenLot(CostLot{SleeveID: req.SleeveID, InstrumentID: req.InstrumentID, Qty: lotQty, CostBasis: notional, OpenedAvailUs: req.AvailUs})
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "fill", corr: req.Correlation})
}

type spotBuyCtx struct {
	inst               spec.InstrumentSpec
	listing            spec.ListingSpec
	notional, shortEnc fixed.Int128
}

func (g *GLControl) buildSpotBuyLines(b *entryBuilder, req FillPosting, feeAsset spec.AssetID, ctx spotBuyCtx) (fixed.Int128, error) {
	var m errMath
	availQuote := m.sub(g.settledCash(req.SleeveID, ctx.listing.QuoteAsset), ctx.shortEnc)
	quoteOut := m.add(ctx.notional, req.Tax)
	if feeAsset == ctx.listing.QuoteAsset {
		quoteOut = m.add(quoteOut, req.Fee)
	}
	if m.err != nil {
		return fixed.Int128{}, m.err
	}
	if availQuote.Cmp(quoteOut) < 0 {
		return fixed.Int128{}, ErrInsufficientCash
	}
	b.pair(b.inst(req.SleeveID, ctx.listing.QuoteAsset, req.InstrumentID, BucketPositionCost), b.acct(req.SleeveID, ctx.listing.QuoteAsset, BucketSettledCash), ctx.notional)
	b.pair(b.inst(req.SleeveID, ctx.inst.BaseCurrency, req.InstrumentID, BucketPositionInventory), b.acct(req.SleeveID, ctx.inst.BaseCurrency, BucketTradingClearing), req.Qty)
	b.pair(b.inst(req.SleeveID, ctx.listing.QuoteAsset, req.InstrumentID, BucketTaxExpense), b.acct(req.SleeveID, ctx.listing.QuoteAsset, BucketSettledCash), req.Tax)
	if feeAsset == ctx.inst.BaseCurrency {
		if req.Qty.Cmp(req.Fee) <= 0 {
			return fixed.Int128{}, fmt.Errorf("%w: base fee >= fill qty", ErrInsufficientCash)
		}
		b.pair(b.inst(req.SleeveID, ctx.inst.BaseCurrency, req.InstrumentID, BucketFeeExpense), b.inst(req.SleeveID, ctx.inst.BaseCurrency, req.InstrumentID, BucketPositionInventory), req.Fee)
		return req.Qty.Sub(req.Fee)
	}
	if req.Fee.Sign() > 0 {
		if feeAsset != ctx.listing.QuoteAsset && g.settledCash(req.SleeveID, feeAsset).Cmp(req.Fee) < 0 {
			return fixed.Int128{}, ErrInsufficientCash
		}
		b.pair(b.inst(req.SleeveID, feeAsset, req.InstrumentID, BucketFeeExpense), b.acct(req.SleeveID, feeAsset, BucketSettledCash), req.Fee)
	}
	return req.Qty, nil
}

func (g *GLControl) applySpotSell(req FillPosting, inst spec.InstrumentSpec, listing spec.ListingSpec) ([]JournalEntry, error) {
	locked := g.lockedQtyVal(req.SleeveID, inst.BaseCurrency, req.InstrumentID)
	openQty := g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: inst.BaseCurrency, InstrumentID: req.InstrumentID, Bucket: BucketPositionInventory})
	sellable, _ := openQty.Sub(locked)
	if req.Qty.Cmp(sellable) > 0 {
		return nil, ErrSharesLocked
	}
	costBasis, err := g.consumeOpenLotsFIFO(req.SleeveID, req.InstrumentID, req.Qty)
	if err != nil {
		return nil, err
	}
	proceeds, err := req.Qty.MulDivFloor(req.Price, fixed.ScaleInt128)
	if err != nil {
		return nil, err
	}
	feeAsset := g.fillFeeAsset(req, listing)
	b := newEntryBuilder(g.realm)
	if err := g.postSaleProceeds(b, proceedsCtx{req: req, listing: listing, feeAsset: feeAsset, proceeds: proceeds, source: SettlementLongSale}); err != nil {
		return nil, err
	}
	b.cr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketPositionCost), costBasis)
	pnl, _ := proceeds.Sub(costBasis)
	b.signed(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketRealizedPnL), mustNeg(pnl))
	b.pair(b.acct(req.SleeveID, inst.BaseCurrency, BucketTradingClearing), b.inst(req.SleeveID, inst.BaseCurrency, req.InstrumentID, BucketPositionInventory), req.Qty)
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, listing.QuoteAsset); err != nil {
		return nil, err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "fill", corr: req.Correlation})
}

type proceedsCtx struct {
	req      FillPosting
	listing  spec.ListingSpec
	feeAsset spec.AssetID
	proceeds fixed.Int128
	source   SettlementSource
}

func (g *GLControl) postSaleProceeds(b *entryBuilder, ctx proceedsCtx) error {
	req, listing, proceeds := ctx.req, ctx.listing, ctx.proceeds
	if ctx.feeAsset != listing.QuoteAsset && req.Fee.Sign() > 0 {
		if g.settledCash(req.SleeveID, ctx.feeAsset).Cmp(req.Fee) < 0 {
			return ErrInsufficientCash
		}
		b.pair(b.inst(req.SleeveID, ctx.feeAsset, req.InstrumentID, BucketFeeExpense), b.acct(req.SleeveID, ctx.feeAsset, BucketSettledCash), req.Fee)
	}
	n := g.settlementDays()
	if n == 0 {
		b.dr(b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), proceeds)
		if ctx.feeAsset == listing.QuoteAsset {
			b.pair(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketFeeExpense), b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), req.Fee)
		}
		b.pair(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketTaxExpense), b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), req.Tax)
		return nil
	}
	cal, err := g.executionCalendar(listing)
	if err != nil {
		return err
	}
	matUs := cal.DayStartMicros(cal.AddTradingDays(cal.TradingDateAt(req.AvailUs), n))
	quoteOut := req.Tax
	if ctx.feeAsset == listing.QuoteAsset {
		quoteOut, _ = quoteOut.Add(req.Fee)
		b.dr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketFeeExpense), req.Fee)
	}
	b.dr(b.inst(req.SleeveID, listing.QuoteAsset, req.InstrumentID, BucketTaxExpense), req.Tax)
	unsettledNet, cashOverflow := maxInt128(fixed.Int128{}, mustSub(proceeds, quoteOut)), maxInt128(fixed.Int128{}, mustSub(quoteOut, proceeds))
	b.dr(b.acct(req.SleeveID, listing.QuoteAsset, BucketUnsettledCash), unsettledNet)
	b.cr(b.acct(req.SleeveID, listing.QuoteAsset, BucketSettledCash), cashOverflow)
	if unsettledNet.Sign() > 0 {
		g.addPendingSettlement(PendingSettlement{
			EpisodeID: req.EpisodeID, SleeveID: req.SleeveID, SourceKind: ctx.source,
			Asset: listing.QuoteAsset, InstrumentID: req.InstrumentID, MaturityAvailUs: matUs, RemainingAmount: unsettledNet,
		})
	}
	return nil
}

package ledger

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func (g *GLControl) ApplyBootstrap(req BootstrapRequest) ([]JournalEntry, error) {
	return g.withRollback(func() ([]JournalEntry, error) {
		cashSleeve := "SYSTEM"
		if len(req.SleeveAllocations) == 0 && req.DefaultSleeveID != "" {
			cashSleeve = req.DefaultSleeveID
		}
		b := newEntryBuilder(g.realm)
		crossIMByAsset, listings, err := g.resolveBootstrapListings(req)
		if err != nil {
			return nil, err
		}
		if err := g.bookBootstrapCash(b, req, cashSleeve, crossIMByAsset); err != nil {
			return nil, err
		}
		if err := g.bookBootstrapSleeveAllocs(b, req); err != nil {
			return nil, err
		}
		if err := g.bookBootstrapPositions(b, req, listings); err != nil {
			return nil, err
		}
		if len(b.lines) == 0 {
			return nil, b.err
		}
		return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "bootstrap", corr: req.Correlation})
	})
}

func (g *GLControl) resolveBootstrapListings(req BootstrapRequest) (map[spec.AssetID]fixed.Int128, []spec.ListingSpec, error) {
	var m errMath
	out := make(map[spec.AssetID]fixed.Int128)
	listings := make([]spec.ListingSpec, len(req.Positions))
	for i, pos := range req.Positions {
		if pos.SignedQty.IsZero() || pos.AvgEntry.Sign() <= 0 {
			return nil, nil, fmt.Errorf("ledger: invalid bootstrap position for %s", pos.InstrumentID)
		}
		listing, err := g.listingAt(pos.InstrumentID, req.AvailUs)
		if err != nil {
			return nil, nil, err
		}
		listings[i] = listing
		mode := pos.MarginMode
		if mode == "" {
			mode = listing.MarginMode
		}
		if pos.InstrumentID.MarketType == spec.MarketPerp && mode == spec.MarginCross {
			if pos.InitialMargin.Sign() < 0 {
				return nil, nil, fmt.Errorf("ledger: negative bootstrap initial_margin")
			}
			out[listing.MarginAsset] = m.add(out[listing.MarginAsset], pos.InitialMargin)
		}
	}
	return out, listings, m.err
}

func (g *GLControl) bookBootstrapCash(b *entryBuilder, req BootstrapRequest, cashSleeve string, crossIM map[spec.AssetID]fixed.Int128) error {
	for _, asset := range sortedKeys(req.SettledBalances) {
		amt := req.SettledBalances[asset]
		if amt.Sign() < 0 {
			return fmt.Errorf("%w: negative bootstrap balance", ErrInsufficientCash)
		}
		settledPart, err := amt.Sub(crossIM[asset])
		if err != nil {
			return err
		}
		b.signed(b.acct(cashSleeve, asset, BucketSettledCash), settledPart)
		b.signed(b.acct(cashSleeve, asset, BucketPaidInCapital), mustNeg(settledPart))
		if req.AvailUs > 0 {
			g.lastInterestAccrualUs[asset] = req.AvailUs
		}
	}
	for _, asset := range sortedKeys(req.UnsettledBalances) {
		amt := req.UnsettledBalances[asset]
		if amt.Sign() < 0 {
			return fmt.Errorf("%w: negative bootstrap unsettled", ErrInsufficientCash)
		}
		b.pair(b.acct(cashSleeve, asset, BucketUnsettledCash), b.acct(cashSleeve, asset, BucketPaidInCapital), amt)
	}
	return nil
}

func (g *GLControl) bookBootstrapSleeveAllocs(b *entryBuilder, req BootstrapRequest) error {
	for _, sleeve := range sortedKeys(req.SleeveAllocations) {
		for _, asset := range sortedKeys(req.SleeveAllocations[sleeve]) {
			amt := req.SleeveAllocations[sleeve][asset]
			if amt.Sign() < 0 {
				return fmt.Errorf("%w: negative sleeve allocation", ErrInsufficientCash)
			}
			b.pair(b.acct(sleeve, asset, BucketSettledCash), b.acct("SYSTEM", asset, BucketSettledCash), amt)
			if amt.Sign() > 0 && req.AvailUs > 0 {
				g.lastInterestAccrualUs[asset] = req.AvailUs
			}
		}
	}
	return g.verifySystemCashNonNegative(b, req.SettledBalances)
}

func (g *GLControl) verifySystemCashNonNegative(b *entryBuilder, settled map[spec.AssetID]fixed.Int128) error {
	for _, asset := range sortedKeys(settled) {
		delta, err := b.cashFlowDelta("SYSTEM", asset)
		if err != nil {
			return err
		}
		if sysCash, err := g.settledCash("SYSTEM", asset).Add(delta); err != nil || sysCash.Sign() < 0 {
			return ErrInsufficientCash
		}
	}
	return nil
}

func (g *GLControl) bookBootstrapPositions(b *entryBuilder, req BootstrapRequest, listings []spec.ListingSpec) error {
	for i, pos := range req.Positions {
		if pos.InstrumentID.MarketType == spec.MarketPerp {
			inst, err := g.instrument(pos.InstrumentID)
			if err != nil {
				return err
			}
			bookBootstrapPerp(b, pos, inst, listings[i])
			continue
		}
		if err := g.bookBootstrapSpot(b, req.AvailUs, pos, listings[i]); err != nil {
			return err
		}
	}
	return nil
}

func bookBootstrapPerp(b *entryBuilder, pos BootstrapPosition, inst spec.InstrumentSpec, listing spec.ListingSpec) {
	absQty, err := pos.SignedQty.Abs()
	if err != nil {
		b.err = err
		return
	}
	notional, err := absQty.MulDivFloor(pos.AvgEntry, fixed.ScaleInt128)
	if err != nil {
		b.err = err
		return
	}
	locked := pos.InitialMargin
	if pos.MarginMode == spec.MarginIsolated || (pos.MarginMode == "" && listing.MarginMode == spec.MarginIsolated) {
		locked = pos.IsolatedLocked
	}
	b.pair(b.inst(pos.SleeveID, listing.MarginAsset, pos.InstrumentID, BucketLockedCollateral), b.acct(pos.SleeveID, listing.MarginAsset, BucketPaidInCapital), locked)
	if pos.SignedQty.Sign() > 0 {
		b.pair(b.inst(pos.SleeveID, listing.MarginAsset, pos.InstrumentID, BucketPerpLongNotional), b.acct(pos.SleeveID, listing.MarginAsset, BucketPerpNotionalClearing), notional)
		b.pair(b.inst(pos.SleeveID, inst.BaseCurrency, pos.InstrumentID, BucketPositionInventory), b.acct(pos.SleeveID, inst.BaseCurrency, BucketTradingClearing), pos.SignedQty)
		return
	}
	b.pair(b.acct(pos.SleeveID, listing.MarginAsset, BucketPerpNotionalClearing), b.inst(pos.SleeveID, listing.MarginAsset, pos.InstrumentID, BucketPerpShortNotional), notional)
	b.pair(b.acct(pos.SleeveID, inst.BaseCurrency, BucketTradingClearing), b.inst(pos.SleeveID, inst.BaseCurrency, pos.InstrumentID, BucketShortInventory), absQty)
}

func (g *GLControl) bookBootstrapSpot(b *entryBuilder, availUs int64, pos BootstrapPosition, listing spec.ListingSpec) error {
	inst, err := g.instrument(pos.InstrumentID)
	if err != nil {
		return err
	}
	absQty, err := pos.SignedQty.Abs()
	if err != nil {
		return err
	}
	notional, err := absQty.MulDivFloor(pos.AvgEntry, fixed.ScaleInt128)
	if err != nil {
		return err
	}
	if pos.SignedQty.Sign() > 0 {
		b.pair(b.inst(pos.SleeveID, listing.QuoteAsset, pos.InstrumentID, BucketPositionCost), b.acct(pos.SleeveID, listing.QuoteAsset, BucketPaidInCapital), notional)
		b.pair(b.inst(pos.SleeveID, inst.BaseCurrency, pos.InstrumentID, BucketPositionInventory), b.acct(pos.SleeveID, inst.BaseCurrency, BucketTradingClearing), pos.SignedQty)
		appendLotTo(&g.openLots, false, CostLot{SleeveID: pos.SleeveID, InstrumentID: pos.InstrumentID, Qty: pos.SignedQty, CostBasis: notional, OpenedAvailUs: availUs})
		return nil
	}
	if !listing.AllowShort {
		return fmt.Errorf("ledger: bootstrap short disallowed for %s", pos.InstrumentID)
	}
	maturityUs, err := g.shortMaturityAvailUs(availUs, listing.ShortMaturityDays)
	if err != nil {
		return err
	}
	b.pair(b.acct(pos.SleeveID, listing.QuoteAsset, BucketPaidInCapital), b.inst(pos.SleeveID, listing.QuoteAsset, pos.InstrumentID, BucketShortLiability), notional)
	b.pair(b.acct(pos.SleeveID, inst.BaseCurrency, BucketTradingClearing), b.inst(pos.SleeveID, inst.BaseCurrency, pos.InstrumentID, BucketShortInventory), absQty)
	appendLotTo(&g.shortLots, true, CostLot{SleeveID: pos.SleeveID, InstrumentID: pos.InstrumentID, IsShort: true, Qty: absQty, CostBasis: notional, OpenedAvailUs: availUs, MaturityAvailUs: maturityUs})
	if availUs > 0 {
		g.lastBorrowAccrualUs[pos.InstrumentID] = availUs
	}
	return nil
}

func (g *GLControl) appendOpenLot(lot CostLot)  { appendLotTo(&g.openLots, false, lot) }
func (g *GLControl) appendShortLot(lot CostLot) { appendLotTo(&g.shortLots, true, lot) }

func appendLotTo(dst *[]CostLot, isShort bool, lot CostLot) {
	if lot.Qty.Sign() <= 0 {
		return
	}
	lot.IsShort, lot.UnitCost = isShort, computeUnitCost(lot.CostBasis, lot.Qty)
	*dst = append(*dst, lot)
}

func computeUnitCost(basis, qty fixed.Int128) fixed.Int128 {
	if qty.Sign() <= 0 || basis.Sign() <= 0 {
		return fixed.Int128{}
	}
	uc, _ := basis.MulDivFloor(fixed.ScaleInt128, qty)
	return uc
}

func (g *GLControl) consumeOpenLotsFIFO(sleeve string, id spec.InstrumentID, qty fixed.Int128) (fixed.Int128, error) {
	return consumeLotsFIFO(&g.openLots, sleeve, id, qty)
}
func (g *GLControl) consumeShortLotsFIFO(sleeve string, id spec.InstrumentID, qty fixed.Int128) (fixed.Int128, error) {
	return consumeLotsFIFO(&g.shortLots, sleeve, id, qty)
}

func (g *GLControl) ApplySettlement(req SettlementRequest) ([]JournalEntry, error) {
	if req.SettledOverride != nil {
		return g.withRollback(func() ([]JournalEntry, error) {
			return g.applySettlementOverride(req)
		})
	}
	return g.applyMaturedSettlements(req)
}

func (g *GLControl) applySettlementOverride(req SettlementRequest) ([]JournalEntry, error) {
	amt := *req.SettledOverride
	if amt.Sign() < 0 || req.Asset == "" {
		return nil, fmt.Errorf("ledger: invalid settlement override")
	}
	if amt.IsZero() {
		return nil, nil
	}
	if g.balance(CoAKey{Realm: g.realm, SleeveID: req.SleeveID, AssetID: req.Asset, Bucket: BucketUnsettledCash}).Cmp(amt) < 0 {
		return nil, ErrInsufficientCash
	}
	if !g.drainPendingWhere(amt, func(p PendingSettlement) bool { return p.SleeveID == req.SleeveID && p.Asset == req.Asset }).IsZero() {
		return nil, ErrInsufficientCash
	}
	b := newEntryBuilder(g.realm)
	b.pair(b.acct(req.SleeveID, req.Asset, BucketSettledCash), b.acct(req.SleeveID, req.Asset, BucketUnsettledCash), amt)
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, req.Asset); err != nil {
		return nil, err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "settlement", corr: req.Correlation})
}

type balUndo struct {
	key     CoAKey
	val     fixed.Int128
	existed bool
}

func (g *GLControl) applyMaturedSettlements(req SettlementRequest) ([]JournalEntry, error) {
	if !g.hasDueSettlement(req) {
		return nil, nil
	}
	savedSeq, savedPending := g.nextSeq, append([]PendingSettlement(nil), g.pendingSettlements...)
	var out []JournalEntry
	var undo []balUndo
	kept := g.pendingSettlements[:0]
	for _, p := range g.pendingSettlements {
		if !isDueMatch(p, req) {
			kept = append(kept, p)
			continue
		}
		if p.RemainingAmount.Sign() <= 0 {
			continue
		}
		entry, err := g.postOneMatured(p, req, &undo)
		if err != nil {
			g.rollbackBalUndo(undo, savedSeq, savedPending)
			return nil, err
		}
		out = append(out, entry)
	}
	g.pendingSettlements = kept
	return out, nil
}

func isDueMatch(p PendingSettlement, req SettlementRequest) bool {
	return (req.SleeveID == "" || p.SleeveID == req.SleeveID) && (req.Asset == "" || p.Asset == req.Asset) && p.MaturityAvailUs <= req.AvailUs
}

func (g *GLControl) rollbackBalUndo(undo []balUndo, savedSeq uint64, savedPending []PendingSettlement) {
	for i := len(undo) - 1; i >= 0; i-- {
		if undo[i].existed {
			g.balances[undo[i].key] = undo[i].val
			continue
		}
		delete(g.balances, undo[i].key)
	}
	g.nextSeq, g.pendingSettlements = savedSeq, savedPending
}

func (g *GLControl) hasDueSettlement(req SettlementRequest) bool {
	for _, p := range g.pendingSettlements {
		if isDueMatch(p, req) {
			return true
		}
	}
	return false
}

func (g *GLControl) postOneMatured(p PendingSettlement, req SettlementRequest, undo *[]balUndo) (JournalEntry, error) {
	b := newEntryBuilder(g.realm)
	b.pair(b.acct(p.SleeveID, p.Asset, BucketSettledCash), b.acct(p.SleeveID, p.Asset, BucketUnsettledCash), p.RemainingAmount)
	if err := g.appendBorrowPayableOffsets(b, p.SleeveID, p.Asset); err != nil {
		return JournalEntry{}, err
	}
	for _, l := range b.lines {
		v, ok := g.balances[l.Key]
		*undo = append(*undo, balUndo{key: l.Key, val: v, existed: ok})
	}
	return b.post(g, journalMeta{availUs: req.AvailUs, kind: "settlement", episodeID: p.EpisodeID, corr: req.Correlation})
}

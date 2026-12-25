package ledger

import (
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type equityQuery struct {
	nowUs      int64
	quoteAsset spec.AssetID
	marks      MarkLookup
	fx         FXLookup
}

type equityMode uint8

const (
	eqModeCross equityMode = iota
	eqModeCrossAccount
	eqModeAccount
)

func (g *GLControl) CrossEquity(nowUs int64, quoteAsset spec.AssetID, marks MarkLookup, fx FXLookup) (fixed.Int128, error) {
	return g.computeEquity(equityQuery{nowUs: nowUs, quoteAsset: quoteAsset, marks: marks, fx: fx}, eqModeCross)
}
func (g *GLControl) CrossAccountEquity(nowUs int64, quoteAsset spec.AssetID, marks MarkLookup, fx FXLookup) (fixed.Int128, error) {
	return g.computeEquity(equityQuery{nowUs: nowUs, quoteAsset: quoteAsset, marks: marks, fx: fx}, eqModeCrossAccount)
}
func (g *GLControl) AccountEquity(nowUs int64, quoteAsset spec.AssetID, marks MarkLookup, fx FXLookup) (fixed.Int128, error) {
	return g.computeEquity(equityQuery{nowUs: nowUs, quoteAsset: quoteAsset, marks: marks, fx: fx}, eqModeAccount)
}

func (g *GLControl) FreeMargin(req MarginQuery) (fixed.Int128, error) {
	q := equityQuery{nowUs: req.NowUs, quoteAsset: req.Asset, marks: req.Marks, fx: req.FX}
	crossEq, err := g.computeEquity(q, eqModeCross)
	if err != nil {
		return fixed.Int128{}, err
	}
	liveIM, err := g.computeLiveCrossIM(q, crossEq)
	if err != nil {
		return fixed.Int128{}, err
	}
	var m errMath
	return maxInt128(fixed.Int128{}, m.sub(m.sub(crossEq, liveIM), m.add(req.ReservedIM, req.ReservedCash))), m.err
}

type positionSummary struct {
	sleeve                                                                 string
	id                                                                     spec.InstrumentID
	listing                                                                spec.ListingSpec
	longQty, shortQty, perpLongN, perpShortN, locked, shortLiab, borrowPay fixed.Int128
}

type portfolioSnapshot struct {
	positions []positionSummary
	cash      map[spec.AssetID]fixed.Int128
	borrow    map[spec.AssetID]fixed.Int128
}

func (g *GLControl) collectPositions(nowUs int64) (portfolioSnapshot, error) {
	var m errMath
	snap := portfolioSnapshot{cash: make(map[spec.AssetID]fixed.Int128), borrow: make(map[spec.AssetID]fixed.Int128)}
	posMap := make(map[sleeveInstKey]*positionSummary)
	for k, v := range g.balances {
		if v.IsZero() {
			continue
		}
		if k.Bucket == BucketSettledCash || k.Bucket == BucketUnsettledCash {
			snap.cash[k.AssetID] = m.add(snap.cash[k.AssetID], v)
			continue
		}
		if k.InstrumentID.IsZero() {
			continue
		}
		lk := sleeveInstKey{sleeve: k.SleeveID, id: k.InstrumentID}
		ps := posMap[lk]
		if ps == nil {
			listing, err := g.listingAt(lk.id, nowUs)
			if err != nil {
				return snap, err
			}
			ps = &positionSummary{sleeve: lk.sleeve, id: lk.id, listing: listing}
			posMap[lk] = ps
		}
		accumulatePositionBucket(&m, &snap, posAccArgs{ps: ps, k: k, v: v})
	}
	if m.err != nil {
		return snap, m.err
	}
	snap.positions = sortPositionSummaries(posMap)
	return snap, nil
}

type posAccArgs struct {
	ps *positionSummary
	k  CoAKey
	v  fixed.Int128
}

func accumulatePositionBucket(m *errMath, snap *portfolioSnapshot, a posAccArgs) {
	switch a.k.Bucket {
	case BucketPositionInventory:
		a.ps.longQty = a.v
	case BucketShortInventory:
		a.ps.shortQty = a.v
	case BucketPerpLongNotional:
		a.ps.perpLongN = a.v
	case BucketPerpShortNotional:
		a.ps.perpShortN = a.v
	case BucketLockedCollateral:
		a.ps.locked = a.v
	case BucketShortLiability:
		a.ps.shortLiab = a.v
	case BucketBorrowPayable:
		a.ps.borrowPay = a.v
		snap.borrow[a.k.AssetID] = m.add(snap.borrow[a.k.AssetID], a.v)
	}
}

func sortPositionSummaries(posMap map[sleeveInstKey]*positionSummary) []positionSummary {
	out := make([]positionSummary, 0, len(posMap))
	for _, ps := range posMap {
		out = append(out, *ps)
	}
	slices.SortFunc(out, func(a, b positionSummary) int {
		if a.sleeve != b.sleeve {
			return strings.Compare(a.sleeve, b.sleeve)
		}
		return strings.Compare(a.id.String(), b.id.String())
	})
	return out
}

func (g *GLControl) computeEquity(q equityQuery, mode equityMode) (fixed.Int128, error) {
	snap, err := g.collectPositions(q.nowUs)
	if err != nil {
		return fixed.Int128{}, err
	}
	total, err := g.sumCashAndCollateral(q, snap, mode)
	if err != nil {
		return fixed.Int128{}, err
	}
	var m errMath
	for _, ps := range snap.positions {
		fn := g.spotEquityContribution
		if ps.id.MarketType == spec.MarketPerp {
			fn = g.perpEquityContribution
		}
		contrib, err := fn(q, ps, mode)
		if err != nil {
			return fixed.Int128{}, err
		}
		total = m.add(total, contrib)
	}
	for _, asset := range sortedKeys(snap.borrow) {
		if snap.borrow[asset].IsZero() {
			continue
		}
		rate, err := g.resolveAssetToQuoteFX(q, asset)
		if err != nil {
			return fixed.Int128{}, err
		}
		total = m.sub(total, m.mulCeil(snap.borrow[asset], rate, fixed.ScaleInt128))
	}
	return total, m.err
}

func (g *GLControl) sumCashAndCollateral(q equityQuery, snap portfolioSnapshot, mode equityMode) (fixed.Int128, error) {
	var m errMath
	pool := cloneOrMakeMap(snap.cash)
	for _, ps := range snap.positions {
		if ps.id.MarketType == spec.MarketPerp && ps.listing.MarginMode == spec.MarginCross && !ps.locked.IsZero() {
			pool[ps.listing.MarginAsset] = m.add(pool[ps.listing.MarginAsset], ps.locked)
		}
	}
	var sum fixed.Int128
	for _, asset := range sortedKeys(pool) {
		val := g.cashPoolAssetVal(&m, pool[asset], asset, mode)
		if val.IsZero() {
			continue
		}
		rate, err := g.resolveAssetToQuoteFX(q, asset)
		if err != nil {
			return fixed.Int128{}, err
		}
		sum = m.add(sum, m.mulFloor(val, rate, fixed.ScaleInt128))
	}
	return sum, m.err
}

func (g *GLControl) cashPoolAssetVal(m *errMath, val fixed.Int128, asset spec.AssetID, mode equityMode) fixed.Int128 {
	if val.IsZero() {
		return fixed.Int128{}
	}
	haircut := spec.HaircutOrDefault(g.venue.MarginCollateralHaircutBps, asset)
	if mode == eqModeCrossAccount && haircut == fixed.BpsFull {
		return fixed.Int128{}
	}
	if mode == eqModeCross && val.Sign() > 0 {
		return applyHaircut(m, val, haircut)
	}
	return val
}

func applyHaircut(m *errMath, val fixed.Int128, haircut fixed.Bps) fixed.Int128 {
	factor := fixed.BpsDenom - haircut.Int64()
	if factor <= 0 {
		return fixed.Int128{}
	}
	return m.mulFloor(val, fixed.Int128FromRaw(factor), fixed.Int128FromRaw(fixed.BpsDenom))
}

func (g *GLControl) perpEquityContribution(q equityQuery, ps positionSummary, mode equityMode) (fixed.Int128, error) {
	if (mode == eqModeCrossAccount || mode == eqModeCross) && ps.listing.MarginMode == spec.MarginIsolated {
		return fixed.Int128{}, nil
	}
	var m errMath
	var val fixed.Int128
	if ps.longQty.Sign() > 0 || ps.shortQty.Sign() > 0 {
		markPx, err := g.resolvePositionMark(q, ps.sleeve, ps.id, ps.longQty.Cmp(ps.shortQty))
		if err != nil {
			return fixed.Int128{}, err
		}
		if ps.longQty.Sign() > 0 {
			val = m.sub(m.mulFloor(ps.longQty, markPx, fixed.ScaleInt128), ps.perpLongN)
		} else {
			val = m.sub(ps.perpShortN, m.mulFloor(ps.shortQty, markPx, fixed.ScaleInt128))
		}
	}
	if ps.listing.MarginMode == spec.MarginIsolated {
		if val = m.add(ps.locked, val); val.Sign() <= 0 {
			return fixed.Int128{}, m.err
		}
	}
	if val.IsZero() {
		return fixed.Int128{}, m.err
	}
	rate, err := g.resolveAssetToQuoteFX(q, ps.listing.MarginAsset)
	if err != nil {
		return fixed.Int128{}, err
	}
	return m.mulFloor(val, rate, fixed.ScaleInt128), m.err
}

func (g *GLControl) spotEquityContribution(q equityQuery, ps positionSummary, mode equityMode) (fixed.Int128, error) {
	var m errMath
	var net fixed.Int128
	if ps.longQty.Sign() > 0 {
		markPx, err := g.resolvePositionMark(q, ps.sleeve, ps.id, 1)
		if err != nil {
			return fixed.Int128{}, err
		}
		net = m.mulFloor(ps.longQty, markPx, fixed.ScaleInt128)
		if mode == eqModeCross {
			net = applyHaircut(&m, net, ps.listing.CollateralHaircutBps)
		}
	}
	if ps.shortQty.Sign() > 0 {
		markPx, err := g.resolvePositionMark(q, ps.sleeve, ps.id, -1)
		if err != nil {
			return fixed.Int128{}, err
		}
		net = m.sub(net, m.mulCeil(ps.shortQty, markPx, fixed.ScaleInt128))
	}
	if net.IsZero() {
		return fixed.Int128{}, m.err
	}
	rate, err := g.resolveAssetToQuoteFX(q, ps.listing.QuoteAsset)
	if err != nil {
		return fixed.Int128{}, err
	}
	return m.mulFloor(net, rate, fixed.ScaleInt128), m.err
}

func (g *GLControl) computeLiveCrossIM(q equityQuery, crossEq fixed.Int128) (fixed.Int128, error) {
	snap, err := g.collectPositions(q.nowUs)
	if err != nil {
		return fixed.Int128{}, err
	}
	var m errMath
	var totalIM fixed.Int128
	for _, ps := range snap.positions {
		if ps.id.MarketType == spec.MarketPerp && ps.listing.MarginMode == spec.MarginIsolated {
			continue
		}
		signedQty, _ := ps.longQty.Sub(ps.shortQty)
		if signedQty.IsZero() || (ps.id.MarketType != spec.MarketPerp && signedQty.Sign() > 0) {
			continue
		}
		imConv, err := g.liveCrossPosIM(q, ps, crossEq, signedQty)
		if err != nil {
			return fixed.Int128{}, err
		}
		totalIM = m.add(totalIM, imConv)
	}
	return totalIM, m.err
}

func (g *GLControl) liveCrossPosIM(q equityQuery, ps positionSummary, crossEq, signedQty fixed.Int128) (fixed.Int128, error) {
	markPx, err := g.resolvePositionMark(q, ps.sleeve, ps.id, ps.longQty.Cmp(ps.shortQty))
	if err != nil {
		return fixed.Int128{}, err
	}
	im, err := g.marginRule.InitialMargin(spec.MarginContext{
		Realm: g.realm, Venue: g.venue, Listing: ps.listing, MarginMode: ps.listing.MarginMode,
		AccountEquity: crossEq, CrossEquity: crossEq, PositionQty: signedQty, MarkPrice: markPx,
		BorrowPayable: ps.borrowPay, ShortLiability: ps.shortLiab,
	})
	if err != nil {
		return fixed.Int128{}, err
	}
	rate, err := g.resolveAssetToQuoteFX(q, ps.listing.MarginAsset)
	if err != nil {
		return fixed.Int128{}, err
	}
	return im.MulDivCeil(rate, fixed.ScaleInt128)
}

package ledger

import (
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type InterestPosting struct {
	AvailUs         int64
	SleeveID        string
	Asset           spec.AssetID
	Marks           MarkLookup
	FX              FXLookup
	SettledOverride *fixed.Int128
	Correlation     spec.CorrelationEnvelope
}

func AccrueDailyCompoundFloor(principal fixed.Int128, rateBps fixed.Bps, days int64) (fixed.Int128, error) {
	if principal.Sign() < 0 || days < 0 {
		return fixed.Int128{}, fixed.ErrNegative
	}
	if rateBps.Int64() < 0 || rateBps.Int64() > fixed.BpsDenom {
		return fixed.Int128{}, fixed.ErrInvalidBps
	}
	if principal.IsZero() || rateBps.Int64() == 0 || days == 0 {
		return fixed.Int128{}, nil
	}
	var m errMath
	denom := fixed.Int128FromRaw(fixed.BpsDenom * 365)
	rate := fixed.Int128FromRaw(rateBps.Int64())
	acc := principal
	for range days {
		acc = m.add(acc, m.mulFloor(acc, rate, denom))
	}
	return m.sub(acc, principal), m.err
}

func (g *GLControl) ApplyInterest(req InterestPosting) ([]JournalEntry, error) {
	if req.Asset == "" {
		return nil, fmt.Errorf("ledger: asset required for interest")
	}
	return g.withRollback(func() ([]JournalEntry, error) {
		return g.applyInterestInner(req)
	})
}

func (g *GLControl) applyInterestInner(req InterestPosting) ([]JournalEntry, error) {
	if req.SettledOverride != nil {
		return g.applyInterestOverride(req)
	}
	lastUs := g.lastInterestAccrualUs[req.Asset]
	if lastUs == 0 {
		if req.AvailUs > 0 {
			g.lastInterestAccrualUs[req.Asset] = req.AvailUs
		}
		return nil, nil
	}
	if req.AvailUs <= lastUs {
		return nil, nil
	}
	cal, err := spec.CalendarByName(g.venue.ExecutionCalendar)
	if err != nil {
		return nil, err
	}
	days := cal.TradingDateAt(req.AvailUs).DaysSince(cal.TradingDateAt(lastUs))
	if days <= 0 {
		return nil, nil
	}
	rateBps := g.venue.RiskFreeRateBpsByCurrency[req.Asset]
	g.lastInterestAccrualUs[req.Asset] = req.AvailUs
	if rateBps.Int64() == 0 {
		return nil, nil
	}
	freeCash, err := g.interestFreeCash(req)
	if err != nil || freeCash.Sign() <= 0 {
		return nil, err
	}
	interest, err := AccrueDailyCompoundFloor(freeCash, rateBps, days)
	if err != nil || interest.Sign() <= 0 {
		return nil, err
	}
	return g.postInterestEntry(req, interest)
}

func (g *GLControl) applyInterestOverride(req InterestPosting) ([]JournalEntry, error) {
	amt := *req.SettledOverride
	if amt.Sign() < 0 {
		return nil, fixed.ErrNegative
	}
	if prev := g.lastInterestAccrualUs[req.Asset]; req.AvailUs > prev {
		g.lastInterestAccrualUs[req.Asset] = req.AvailUs
	}
	if amt.IsZero() {
		return nil, nil
	}
	return g.postInterestEntry(req, amt)
}

func (g *GLControl) postInterestEntry(req InterestPosting, interest fixed.Int128) ([]JournalEntry, error) {
	b := newEntryBuilder(g.realm)
	b.pair(b.acct(req.SleeveID, req.Asset, BucketSettledCash), b.acct(req.SleeveID, req.Asset, BucketInterestIncome), interest)
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, req.Asset); err != nil {
		return nil, err
	}
	return b.postSlice(g, journalMeta{availUs: req.AvailUs, kind: "interest", corr: req.Correlation})
}

func (g *GLControl) interestFreeCash(req InterestPosting) (fixed.Int128, error) {
	settled := g.settledCash(req.SleeveID, req.Asset)
	if settled.Sign() <= 0 {
		return fixed.Int128{}, nil
	}
	shortEnc, err := g.netShortEncumbrance(req.SleeveID, req.Asset, req.AvailUs, req.Marks)
	if err != nil {
		return fixed.Int128{}, err
	}
	deficitEnc, err := g.crossDeficitEncumbrance(req)
	if err != nil {
		return fixed.Int128{}, err
	}
	var m errMath
	free := m.sub(m.sub(settled, shortEnc), deficitEnc)
	if free.Sign() < 0 {
		return fixed.Int128{}, m.err
	}
	return free, m.err
}

func (g *GLControl) netShortEncumbrance(sleeve string, asset spec.AssetID, nowUs int64, marks MarkLookup) (fixed.Int128, error) {
	snap, err := g.collectPositions(nowUs)
	if err != nil {
		return fixed.Int128{}, err
	}
	var m errMath
	var shortReq fixed.Int128
	q := equityQuery{nowUs: nowUs, quoteAsset: asset, marks: marks}
	for _, ps := range snap.positions {
		if ps.sleeve != sleeve || ps.id.MarketType == spec.MarketPerp || ps.shortQty.IsZero() || ps.listing.QuoteAsset != asset {
			continue
		}
		markPx, err := g.resolvePositionMark(q, sleeve, ps.id, -1)
		if err != nil {
			return fixed.Int128{}, err
		}
		mv := m.mulCeil(ps.shortQty, markPx, fixed.ScaleInt128)
		shortReq = m.add(shortReq, maxInt128(ps.shortLiab, mv))
	}
	if m.err != nil {
		return fixed.Int128{}, m.err
	}
	return g.subtractShortUnsettled(sleeve, asset, shortReq)
}

func (g *GLControl) netShortLiabilityEncumbrance(sleeve string, asset spec.AssetID) (fixed.Int128, error) {
	var m errMath
	var shortReq fixed.Int128
	for k, v := range g.balances {
		if k.SleeveID == sleeve && k.AssetID == asset && k.Bucket == BucketShortLiability && k.InstrumentID.MarketType != spec.MarketPerp {
			shortReq = m.add(shortReq, v)
		}
	}
	if m.err != nil {
		return fixed.Int128{}, m.err
	}
	return g.subtractShortUnsettled(sleeve, asset, shortReq)
}

func (g *GLControl) subtractShortUnsettled(sleeve string, asset spec.AssetID, shortReq fixed.Int128) (fixed.Int128, error) {
	if shortReq.Sign() <= 0 {
		return fixed.Int128{}, nil
	}
	unsettledShort, err := g.shortSaleUnsettledTotal(sleeve, asset, 0)
	if err != nil {
		return fixed.Int128{}, err
	}
	net, err := shortReq.Sub(unsettledShort)
	if err != nil || net.Sign() < 0 {
		return fixed.Int128{}, err
	}
	return net, nil
}

func (g *GLControl) crossDeficitEncumbrance(req InterestPosting) (fixed.Int128, error) {
	snap, err := g.collectPositions(req.AvailUs)
	if err != nil {
		return fixed.Int128{}, err
	}
	var m errMath
	netCross := cloneOrMakeMap(snap.cash)
	for _, ps := range snap.positions {
		if ps.id.MarketType == spec.MarketPerp && ps.listing.MarginMode == spec.MarginCross && !ps.locked.IsZero() {
			netCross[ps.listing.MarginAsset] = m.add(netCross[ps.listing.MarginAsset], ps.locked)
		}
	}
	remDeficit := make(map[spec.AssetID]fixed.Int128)
	for asset, v := range netCross {
		if v.Sign() < 0 {
			remDeficit[asset] = mustNeg(v)
		}
	}
	if m.err != nil || len(remDeficit) == 0 {
		return fixed.Int128{}, m.err
	}
	return g.absorbCrossDeficits(req, remDeficit)
}

func (g *GLControl) absorbCrossDeficits(req InterestPosting, remDeficit map[spec.AssetID]fixed.Int128) (fixed.Int128, error) {
	defAssets := sortedKeys(remDeficit)
	for _, a := range g.positiveSettledAssets(req.SleeveID) {
		absorbedA, err := g.absorbCurrencyAcrossDeficits(req, a, defAssets, remDeficit)
		if err != nil {
			return fixed.Int128{}, err
		}
		if a == req.Asset {
			return absorbedA, nil
		}
	}
	return fixed.Int128{}, nil
}

func (g *GLControl) absorbCurrencyAcrossDeficits(req InterestPosting, a spec.AssetID, defAssets []spec.AssetID, remDeficit map[spec.AssetID]fixed.Int128) (fixed.Int128, error) {
	var m errMath
	availA := g.settledCash(req.SleeveID, a)
	var absorbedA fixed.Int128
	for _, b := range defAssets {
		if remDeficit[b].IsZero() || availA.IsZero() {
			continue
		}
		takeA, err := g.absorbOneDeficit(req, deficitStep{from: b, to: a, avail: availA}, remDeficit)
		if err != nil {
			return fixed.Int128{}, err
		}
		absorbedA = m.add(absorbedA, takeA)
		availA = m.sub(availA, takeA)
	}
	return absorbedA, m.err
}

type deficitStep struct {
	from, to spec.AssetID
	avail    fixed.Int128
}

func (g *GLControl) absorbOneDeficit(req InterestPosting, step deficitStep, remDeficit map[spec.AssetID]fixed.Int128) (fixed.Int128, error) {
	rateBtoA, err := g.resolveFX(req.AvailUs, step.from, step.to, req.FX)
	if err != nil {
		return fixed.Int128{}, err
	}
	needA, err := remDeficit[step.from].MulDivCeil(rateBtoA, fixed.ScaleInt128)
	if err != nil {
		return fixed.Int128{}, err
	}
	if step.avail.Cmp(needA) >= 0 {
		remDeficit[step.from] = fixed.Int128{}
		return needA, nil
	}
	rateAtoB, err := g.resolveFX(req.AvailUs, step.to, step.from, req.FX)
	if err != nil {
		return fixed.Int128{}, err
	}
	var m errMath
	reducedB := m.mulFloor(step.avail, rateAtoB, fixed.ScaleInt128)
	remDeficit[step.from] = maxInt128(fixed.Int128{}, m.sub(remDeficit[step.from], reducedB))
	return step.avail, m.err
}

func (g *GLControl) positiveSettledAssets(sleeve string) []spec.AssetID {
	var assets []spec.AssetID
	for k, v := range g.balances {
		if k.SleeveID == sleeve && k.Bucket == BucketSettledCash && v.Sign() > 0 {
			assets = append(assets, k.AssetID)
		}
	}
	slices.Sort(assets)
	return assets
}

func (g *GLControl) ApplyFX(req FXPosting) (JournalEntry, error) {
	if req.FromAsset == "" || req.ToAsset == "" || req.FromAsset == req.ToAsset || req.FromAmount.Sign() <= 0 || req.Rate.Sign() <= 0 || req.Fee.Sign() < 0 {
		return JournalEntry{}, fmt.Errorf("ledger: invalid fx posting")
	}
	return g.withRollbackEntry(func() (JournalEntry, error) {
		return g.applyFXInner(req)
	})
}

func (g *GLControl) applyFXInner(req FXPosting) (JournalEntry, error) {
	toAmount, err := req.FromAmount.MulDivFloor(req.Rate, fixed.ScaleInt128)
	if err != nil {
		return JournalEntry{}, err
	}
	feeAsset := req.FeeAsset
	if feeAsset == "" {
		feeAsset = req.FromAsset
	}
	if g.settledCash(req.SleeveID, req.FromAsset).Cmp(req.FromAmount) < 0 {
		return JournalEntry{}, ErrInsufficientCash
	}
	b := newEntryBuilder(g.realm)
	b.pair(b.acct(req.SleeveID, req.FromAsset, BucketFXTranslation), b.acct(req.SleeveID, req.FromAsset, BucketSettledCash), req.FromAmount)
	b.pair(b.acct(req.SleeveID, req.ToAsset, BucketSettledCash), b.acct(req.SleeveID, req.ToAsset, BucketFXTranslation), toAmount)
	if req.Fee.Sign() > 0 {
		delta, err := b.cashFlowDelta(req.SleeveID, feeAsset)
		if err != nil {
			return JournalEntry{}, err
		}
		if feeAvail, err := g.settledCash(req.SleeveID, feeAsset).Add(delta); err != nil || feeAvail.Cmp(req.Fee) < 0 {
			return JournalEntry{}, ErrInsufficientCash
		}
		b.pair(b.acct(req.SleeveID, feeAsset, BucketFeeExpense), b.acct(req.SleeveID, feeAsset, BucketSettledCash), req.Fee)
	}
	if err := g.appendBorrowPayableOffsets(b, req.SleeveID, req.ToAsset); err != nil {
		return JournalEntry{}, err
	}
	return b.post(g, journalMeta{availUs: req.AvailUs, kind: "fx", corr: req.Correlation})
}

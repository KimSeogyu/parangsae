package runtime

import (
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type stateView struct{ st *RuntimeState }

func (v stateView) InstrumentByKey(k uint32) (spec.InstrumentID, bool) {
	return v.st.interner.InstrumentByKey(k)
}
func (v stateView) KeyFor(id spec.InstrumentID) (uint32, bool) { return v.st.interner.KeyFor(id) }
func (v stateView) BoardFor(id spec.InstrumentID) (spec.Board, bool) {
	return v.st.interner.BoardFor(id)
}
func (v stateView) Entries() []spec.InternedInstrument { return v.st.interner.Entries() }
func (v stateView) DefaultRealm() spec.Realm           { return v.st.cfg.DefaultRealm }
func (v stateView) Realms() []spec.Realm               { return slices.Clone(v.st.realms) }
func (v stateView) RealmForInstrument(id spec.InstrumentID) (spec.Realm, bool) {
	return v.st.realmForInstrument(id)
}
func (v stateView) Cash(r spec.Realm, a spec.AssetID) fixed.Int128 {
	return v.bucket(r, a, ledger.BucketSettledCash)
}
func (v stateView) UnsettledCash(r spec.Realm, a spec.AssetID) fixed.Int128 {
	return v.bucket(r, a, ledger.BucketUnsettledCash)
}
func (v stateView) LockedCollateral(r spec.Realm, a spec.AssetID) fixed.Int128 {
	gl := v.st.accounts[r]
	if gl == nil {
		return fixed.Int128{}
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return fixed.Int128{}
	}
	var sum fixed.Int128
	for k, val := range snap.Balances {
		if k.Realm == r && k.SleeveID == v.st.cfg.DefaultSleeveID && k.AssetID == a && k.Bucket == ledger.BucketLockedCollateral {
			sum, _ = sum.Add(val)
		}
	}
	return sum
}
func (v stateView) bucket(r spec.Realm, a spec.AssetID, b ledger.Bucket) fixed.Int128 {
	if gl := v.st.accounts[r]; gl != nil {
		return gl.Balance(ledger.CoAKey{Realm: r, SleeveID: v.st.cfg.DefaultSleeveID, AssetID: a, Bucket: b})
	}
	return fixed.Int128{}
}
func (v stateView) MarkPrice(id spec.InstrumentID) (fixed.Int128, int64, bool) {
	mq, ok := v.st.markLookup(id)
	return mq.Price, mq.TsUtcUs, ok
}
func (v stateView) WorkingOrders(r spec.Realm, id spec.InstrumentID) []WorkingOrderView {
	var out []WorkingOrderView
	for _, wo := range v.st.WorkingOrders() {
		if wo.Realm == r && (id.IsZero() || wo.InstrumentID == id) {
			out = append(out, wo)
		}
	}
	return out
}
func (v stateView) Equity(r spec.Realm, quoteAsset spec.AssetID) (fixed.Int128, error) {
	gl := v.st.accounts[r]
	if gl == nil {
		return fixed.Int128{}, nil
	}
	return gl.AccountEquity(v.st.lastAvailUs, quoteAsset, v.st.markLookup, v.st.fxLookup)
}
func (v stateView) FreeMargin(r spec.Realm, quoteAsset spec.AssetID) (fixed.Int128, error) {
	gl := v.st.accounts[r]
	if gl == nil {
		return fixed.Int128{}, nil
	}
	res := v.st.calcOpenOrderReserves(r, quoteAsset)
	return gl.FreeMargin(ledger.MarginQuery{
		NowUs: v.st.lastAvailUs, Asset: quoteAsset, ReservedCash: res.marginCash, ReservedIM: res.marginIM, Marks: v.st.markLookup, FX: v.st.fxLookup,
	})
}
func (v stateView) HeldInstruments(r spec.Realm) []spec.InstrumentID {
	gl := v.st.accounts[r]
	if gl == nil {
		return nil
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return nil
	}
	seen := make(map[spec.InstrumentID]bool)
	for k, val := range snap.Balances {
		if !k.InstrumentID.IsZero() && val.Sign() > 0 && (k.Bucket == ledger.BucketPositionInventory || k.Bucket == ledger.BucketShortInventory) {
			seen[k.InstrumentID] = true
		}
	}
	out := make([]spec.InstrumentID, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	slices.SortFunc(out, func(a, b spec.InstrumentID) int { return strings.Compare(a.String(), b.String()) })
	return out
}
func (v stateView) Position(r spec.Realm, id spec.InstrumentID) PositionSnapshot {
	pos := PositionSnapshot{Realm: r, InstrumentID: id}
	gl := v.st.accounts[r]
	if gl == nil {
		return pos
	}
	qc := v.positionQtyAndCost(gl, r, id)
	pos.NetQty, _ = qc.longQ.Sub(qc.shortQ)
	mq, hasMark := v.st.markLookup(id)
	if pos.NetQty.Sign() > 0 && qc.longQ.Sign() > 0 {
		pos.AvgEntry, _ = qc.longC.MulDivFloor(fixed.ScaleInt128, qc.longQ)
		if hasMark && mq.Price.Sign() > 0 {
			mv, _ := qc.longQ.MulDivFloor(mq.Price, fixed.ScaleInt128)
			pos.Unrealized, _ = mv.Sub(qc.longC)
		}
	} else if pos.NetQty.Sign() < 0 && qc.shortQ.Sign() > 0 {
		pos.AvgEntry, _ = qc.shortC.MulDivFloor(fixed.ScaleInt128, qc.shortQ)
		if hasMark && mq.Price.Sign() > 0 {
			mv, _ := qc.shortQ.MulDivCeil(mq.Price, fixed.ScaleInt128)
			pos.Unrealized, _ = qc.shortC.Sub(mv)
		}
	}
	return pos
}

type posQtyCost struct{ longQ, longC, shortQ, shortC fixed.Int128 }

func (v stateView) positionQtyAndCost(gl *ledger.GLControl, r spec.Realm, id spec.InstrumentID) posQtyCost {
	sleeve := v.st.cfg.DefaultSleeveID
	if id.MarketType == spec.MarketPerp {
		board, _ := v.st.cfg.Interner.BoardFor(id)
		inst, iErr := v.st.cfg.Registry.Instrument(id, board)
		listing, lErr := v.st.listingAt(id, v.st.lastAvailUs)
		if iErr != nil || lErr != nil {
			return posQtyCost{}
		}
		return posQtyCost{
			longQ:  gl.Balance(ledger.CoAKey{Realm: r, SleeveID: sleeve, AssetID: inst.BaseCurrency, InstrumentID: id, Bucket: ledger.BucketPositionInventory}),
			longC:  gl.Balance(ledger.CoAKey{Realm: r, SleeveID: sleeve, AssetID: listing.MarginAsset, InstrumentID: id, Bucket: ledger.BucketPerpLongNotional}),
			shortQ: gl.Balance(ledger.CoAKey{Realm: r, SleeveID: sleeve, AssetID: inst.BaseCurrency, InstrumentID: id, Bucket: ledger.BucketShortInventory}),
			shortC: gl.Balance(ledger.CoAKey{Realm: r, SleeveID: sleeve, AssetID: listing.MarginAsset, InstrumentID: id, Bucket: ledger.BucketPerpShortNotional}),
		}
	}
	lq, lc := sumLots(gl.OpenLots(sleeve, id))
	sq, sc := sumLots(gl.ShortLots(sleeve, id))
	return posQtyCost{longQ: lq, longC: lc, shortQ: sq, shortC: sc}
}

func sumLots(lots []ledger.CostLot) (fixed.Int128, fixed.Int128) {
	var q, c fixed.Int128
	for _, lot := range lots {
		if lot.Qty.Sign() > 0 {
			q, _ = q.Add(lot.Qty)
			c, _ = c.Add(lot.CostBasis)
		}
	}
	return q, c
}

type orderReserves struct {
	fullCash, marginCash, marginIM fixed.Int128
}

func (st *RuntimeState) calcOpenOrderReserves(r spec.Realm, quoteAsset spec.AssetID) orderReserves {
	var out orderReserves
	for _, wo := range st.workingOrders {
		if wo.Realm != r || wo.ReduceOnly {
			continue
		}
		d := st.singleOrderReserve(wo, quoteAsset)
		out.fullCash, _ = out.fullCash.Add(d.fullCash)
		out.marginCash, _ = out.marginCash.Add(d.marginCash)
		out.marginIM, _ = out.marginIM.Add(d.marginIM)
	}
	return out
}

func (st *RuntimeState) singleOrderReserve(wo WorkingOrderView, quoteAsset spec.AssetID) orderReserves {
	rem, _ := wo.Qty.Sub(wo.FilledQty)
	px := wo.LimitPrice
	if px.Sign() <= 0 {
		if mq, ok := st.markLookup(wo.InstrumentID); ok {
			px = mq.Price
		}
	}
	listing, err := st.listingAt(wo.InstrumentID, st.lastAvailUs)
	if rem.Sign() <= 0 || px.Sign() <= 0 || err != nil {
		return orderReserves{}
	}
	notional, _ := rem.MulDivCeil(px, fixed.ScaleInt128)
	if wo.InstrumentID.MarketType == spec.MarketPerp {
		rate := resolveReportingRate(st, listing.MarginAsset, quoteAsset)
		imBps := fixed.MustBps(1000)
		if len(listing.MarginTiers) > 0 {
			imBps = listing.MarginTiers[0].IMRBps
		}
		imReq, _ := notional.FeeCeil(imBps)
		imConv, _ := imReq.MulDivCeil(rate, fixed.ScaleInt128)
		return orderReserves{marginIM: imConv}
	}
	if wo.Side == spec.SideBuy {
		conv, _ := notional.MulDivCeil(resolveReportingRate(st, listing.QuoteAsset, quoteAsset), fixed.ScaleInt128)
		hc, _ := conv.FeeCeil(listing.CollateralHaircutBps)
		return orderReserves{fullCash: conv, marginCash: hc}
	}
	return orderReserves{}
}

func updateMarkAndFXFromFact(st *RuntimeState, f timeline.Fact, id spec.InstrumentID, availUs int64) {
	switch f.Kind {
	case timeline.FactFXRate:
		if rate, ok := f.FXRate(); ok && rate.Sign() > 0 {
			st.lastFX[normalizeFXPair(id.NativeSymbol)] = FXSnapshot{Rate: rate, TsUtcUs: availUs}
		}
	case timeline.FactBar, timeline.FactTradeTick, timeline.FactMarkIndex:
		updateScalarMark(st, f, id, availUs)
	case timeline.FactQuoteL1:
		if q, ok := f.QuoteL1(); ok {
			applyQuoteToMark(st, quoteMarkReq{id: id, key: f.InstrumentKey, bid: q.BidPrice, ask: q.AskPrice, ts: availUs})
		}
	case timeline.FactBookL2Snapshot, timeline.FactBookL2Delta:
		applyQuoteToMark(st, quoteMarkReq{id: id, key: f.InstrumentKey, bid: f.BidAt(0).Price, ask: f.AskAt(0).Price, ts: availUs})
	}
}

func updateScalarMark(st *RuntimeState, f timeline.Fact, id spec.InstrumentID, availUs int64) {
	mq := st.lastMarks[id]
	switch f.Kind {
	case timeline.FactBar:
		b, ok := f.Bar()
		if !ok || id.MarketType == spec.MarketPerp || b.Close.Sign() <= 0 {
			return
		}
		mq.Price, mq.TsUtcUs = b.Close, availUs
	case timeline.FactTradeTick:
		tt, ok := f.TradeTick()
		if !ok || id.MarketType == spec.MarketPerp || tt.Price.Sign() <= 0 {
			return
		}
		mq.Price, mq.TsUtcUs = tt.Price, availUs
	case timeline.FactMarkIndex:
		mi, ok := f.MarkIndex()
		if !ok {
			return
		}
		mq.Price, mq.IndexPrice, mq.UnderlyingRefClose, mq.TsUtcUs = mi.Mark, mi.Index, mi.UnderlyingRefClose, availUs
	}
	st.setMark(id, f.InstrumentKey, mq)
}

type quoteMarkReq struct {
	id       spec.InstrumentID
	key      uint32
	bid, ask fixed.Int128
	ts       int64
}

func applyQuoteToMark(st *RuntimeState, q quoteMarkReq) {
	if q.bid.Sign() <= 0 && q.ask.Sign() <= 0 {
		return
	}
	mq := st.lastMarks[q.id]
	applyBidQuote(&mq, q)
	applyAskQuote(&mq, q)
	if q.bid.Sign() > 0 && q.ask.Sign() > 0 && q.id.MarketType != spec.MarketPerp {
		sum, _ := q.bid.Add(q.ask)
		mq.Price, _ = sum.MulDivFloor(fixed.Int128FromRaw(1), fixed.Int128FromRaw(2))
		mq.TsUtcUs = q.ts
	}
	st.setMark(q.id, q.key, mq)
}

func applyBidQuote(mq *ledger.MarkQuote, q quoteMarkReq) {
	if q.bid.Sign() <= 0 {
		return
	}
	mq.BidPrice, mq.BidTsUtcUs, mq.HasBid = q.bid, q.ts, true
	if q.ask.Sign() <= 0 && mq.HasAsk && mq.AskPrice.Sign() > 0 && mq.AskPrice.Cmp(q.bid) < 0 {
		mq.AskPrice = q.bid
	}
}

func applyAskQuote(mq *ledger.MarkQuote, q quoteMarkReq) {
	if q.ask.Sign() <= 0 {
		return
	}
	mq.AskPrice, mq.AskTsUtcUs, mq.HasAsk = q.ask, q.ts, true
	if q.bid.Sign() <= 0 && mq.HasBid && mq.BidPrice.Sign() > 0 && mq.BidPrice.Cmp(q.ask) > 0 {
		mq.BidPrice = q.ask
	}
}

func normalizeFXPair(sym string) string {
	if strings.ContainsRune(sym, '/') || len(sym) != 6 {
		return sym
	}
	return sym[:3] + "/" + sym[3:]
}

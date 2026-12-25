package runtime

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func (acc *runAcc) enforcePositionRiskRules(ts int64, intents []BoundIntent) []BoundIntent {
	if len(acc.st.positionRiskRules) == 0 {
		return intents
	}
	limits := acc.collectPositionLimits(ts)
	out := acc.filterOverLimitIntents(ts, intents)
	return acc.appendPositionTrimIntents(limits, out)
}

func (acc *runAcc) collectPositionLimits(ts int64) map[spec.InstrumentID]fixed.Int128 {
	limits := make(map[spec.InstrumentID]fixed.Int128)
	for _, r := range acc.st.realms {
		for _, id := range acc.st.View().HeldInstruments(r) {
			if capQty, has := minPositionLimit(acc.st, r, id, ts); has {
				limits[id] = capQty
			}
		}
	}
	return limits
}

func (acc *runAcc) filterOverLimitIntents(ts int64, intents []BoundIntent) []BoundIntent {
	var out []BoundIntent
	for _, bi := range intents {
		if bi.Intent.Action == IntentSubmit && !bi.Intent.ReduceOnly {
			if capQty, has := minPositionLimit(acc.st, bi.Intent.Realm, bi.Intent.InstrumentID, ts); has {
				pos := acc.st.View().Position(bi.Intent.Realm, bi.Intent.InstrumentID).NetQty
				delta := bi.Intent.Qty
				if bi.Intent.Side == spec.SideSell {
					delta, _ = delta.Neg()
				}
				if proj, _ := pos.Add(delta); absCmp(proj, capQty) > 0 {
					continue
				}
			}
		}
		out = append(out, bi)
	}
	return out
}

func absCmp(v, capQty fixed.Int128) int {
	a, _ := v.Abs()
	return a.Cmp(capQty)
}

type trimOverrideReq struct {
	out  []BoundIntent
	r    spec.Realm
	id   spec.InstrumentID
	side spec.Side
	qty  fixed.Int128
}

func (acc *runAcc) appendPositionTrimIntents(limits map[spec.InstrumentID]fixed.Int128, out []BoundIntent) []BoundIntent {
	for _, id := range sortedInstrumentKeys(limits) {
		r, _ := acc.st.realmForInstrument(id)
		pos := acc.st.View().Position(r, id).NetQty
		absPos, _ := pos.Abs()
		if absPos.Cmp(limits[id]) <= 0 {
			continue
		}
		side := trimSideForPos(pos)
		workingTrim, cancels := cancelNonTrimOrders(acc.st, r, id, side)
		out = append(out, cancels...)
		excess, _ := absPos.Sub(limits[id])
		trimQty, _ := excess.Sub(workingTrim)
		if trimQty.Sign() <= 0 || overrideTrimIntent(trimOverrideReq{out: out, r: r, id: id, side: side, qty: trimQty}) {
			continue
		}
		acc.st.externalOrderSeq++
		out = append(out, BoundIntent{
			ClientOrderID: DeriveExternalClientOrderID(r, acc.st.cfg.DefaultSleeveID, acc.st.externalOrderSeq),
			Intent: Intent{
				Action: IntentSubmit, Realm: r, SleeveID: acc.st.cfg.DefaultSleeveID, InstrumentID: id,
				Side: side, OrderType: spec.OrderMarket, TIF: spec.TIFIOC, Qty: trimQty, ReduceOnly: true,
			},
		})
	}
	return out
}

func trimSideForPos(pos fixed.Int128) spec.Side {
	if pos.Sign() < 0 {
		return spec.SideBuy
	}
	return spec.SideSell
}

func cancelNonTrimOrders(st *RuntimeState, r spec.Realm, id spec.InstrumentID, trimSide spec.Side) (fixed.Int128, []BoundIntent) {
	var workingTrim fixed.Int128
	var cancels []BoundIntent
	for _, wo := range st.WorkingOrders() {
		if wo.Realm != r || wo.InstrumentID != id {
			continue
		}
		if wo.ReduceOnly && wo.Side == trimSide && (wo.TIF == spec.TIFIOC || wo.OrderType == spec.OrderMarket) {
			rem, _ := wo.Qty.Sub(wo.FilledQty)
			if rem.Sign() > 0 {
				workingTrim, _ = workingTrim.Add(rem)
			}
			continue
		}
		cancels = append(cancels, BoundIntent{ClientOrderID: wo.ClientOrderID, Intent: Intent{Action: IntentCancel, TargetClientOrderID: wo.ClientOrderID, Realm: r}})
	}
	return workingTrim, cancels
}

func overrideTrimIntent(req trimOverrideReq) bool {
	for i := range req.out {
		bi := &req.out[i]
		if bi.Intent.Action == IntentSubmit && bi.Intent.Realm == req.r && bi.Intent.InstrumentID == req.id && bi.Intent.Side == req.side && bi.Intent.ReduceOnly {
			if bi.Intent.Qty.Cmp(req.qty) < 0 {
				bi.Intent.Qty, bi.Intent.OrderType, bi.Intent.TIF, bi.Intent.LimitPrice = req.qty, spec.OrderMarket, spec.TIFIOC, fixed.Int128{}
			}
			return true
		}
	}
	return false
}

func minPositionLimit(st *RuntimeState, realm spec.Realm, id spec.InstrumentID, ts int64) (fixed.Int128, bool) {
	board, _ := st.cfg.Interner.BoardFor(id)
	inst, iErr := st.cfg.Registry.Instrument(id, board)
	listing, lErr := st.listingAt(id, ts)
	venue, vErr := st.cfg.Registry.Venue(realm.VenueID)
	if iErr != nil || lErr != nil || vErr != nil {
		return fixed.Int128{}, false
	}
	mq, _ := st.markLookup(id)
	eq, _ := st.View().Equity(realm, venue.AccountBaseCurrency)
	ctx := spec.PositionRiskContext{
		Realm: realm, Instrument: inst, Venue: venue, Listing: listing, AvailUs: ts,
		MarkPrice: mq.Price, IndexPrice: mq.IndexPrice, UnderlyingRefClose: mq.UnderlyingRefClose, AccountEquity: eq,
		CurrentPositionQty: st.View().Position(realm, id).NetQty, OtherPositionsGrossNotional: otherGrossNotional(st, realm, id, venue.AccountBaseCurrency),
	}
	var best fixed.Int128
	has := false
	for _, rule := range st.positionRiskRules {
		lim, err := rule.MaxPositionAbsQty(ctx)
		if err != nil || lim == nil {
			continue
		}
		if !has || lim.Cmp(best) < 0 {
			best, has = *lim, true
		}
	}
	return best, has
}

func otherGrossNotional(st *RuntimeState, realm spec.Realm, skip spec.InstrumentID, rep spec.AssetID) fixed.Int128 {
	var sum fixed.Int128
	for _, id := range st.View().HeldInstruments(realm) {
		if id == skip {
			continue
		}
		pos := st.View().Position(realm, id)
		absQ, _ := pos.NetQty.Abs()
		mq, ok := st.markLookup(id)
		listing, err := st.listingAt(id, st.lastAvailUs)
		if !ok || err != nil || absQ.IsZero() {
			continue
		}
		n, _ := absQ.MulDivFloor(mq.Price, fixed.ScaleInt128)
		rate := resolveReportingRate(st, listing.QuoteAsset, rep)
		conv, _ := n.MulDivFloor(rate, fixed.ScaleInt128)
		sum, _ = sum.Add(conv)
	}
	return sum
}

package runtime

import (
	"maps"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (a *stepAcc) enforcePositionRiskRules(ts int64) {
	if len(a.st.positionRiskRules) == 0 {
		return
	}
	limits := collectPositionLimits(a.st, ts)
	out := a.filterOverLimitIntents(ts, a.out.Intents)
	a.out.Intents = appendPositionTrimIntents(a.st, limits, out)
}

func collectPositionLimits(st *RuntimeState, ts int64) map[spec.InstrumentID]fixed.Int128 {
	limits := make(map[spec.InstrumentID]fixed.Int128)
	for _, r := range st.realms {
		for _, id := range st.View().HeldInstruments(r) {
			if capQty, has := minPositionLimit(st, r, id, ts); has {
				limits[id] = capQty
			}
		}
	}
	return limits
}

func (a *stepAcc) filterOverLimitIntents(ts int64, intents []BoundIntent) []BoundIntent {
	var out []BoundIntent
	for _, bi := range intents {
		if bi.Intent.Action == IntentSubmit && !bi.Intent.ReduceOnly {
			if capQty, has := minPositionLimit(a.st, bi.Intent.Realm, bi.Intent.InstrumentID, ts); has {
				pos := a.st.View().Position(bi.Intent.Realm, bi.Intent.InstrumentID).NetQty
				delta := bi.Intent.Qty
				if bi.Intent.Side == spec.SideSell {
					delta, _ = delta.Neg()
				}
				if proj, _ := pos.Add(delta); absCmp(proj, capQty) > 0 {
					a.emitReject("position_risk_limit", bi.Intent, bi.ClientOrderID)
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

func appendPositionTrimIntents(st *RuntimeState, limits map[spec.InstrumentID]fixed.Int128, out []BoundIntent) []BoundIntent {
	for _, id := range sortedInstrumentKeys(limits) {
		r, _ := st.realmForInstrument(id)
		pos := st.View().Position(r, id).NetQty
		absPos, _ := pos.Abs()
		if absPos.Cmp(limits[id]) <= 0 {
			continue
		}
		side := trimSideForPos(pos)
		workingTrim, cancels := cancelNonTrimOrders(st, r, id, side)
		out = append(out, cancels...)
		excess, _ := absPos.Sub(limits[id])
		trimQty, _ := excess.Sub(workingTrim)
		if trimQty.Sign() <= 0 || overrideTrimIntent(trimOverrideReq{out: out, r: r, id: id, side: side, qty: trimQty}) {
			continue
		}
		st.externalOrderSeq++
		out = append(out, BoundIntent{
			ClientOrderID: DeriveExternalClientOrderID(r, st.cfg.DefaultSleeveID, st.externalOrderSeq),
			Intent: Intent{
				Action: IntentSubmit, Realm: r, SleeveID: st.cfg.DefaultSleeveID, InstrumentID: id,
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
		cancels = append(cancels, BoundIntent{ClientOrderID: wo.ClientOrderID, Intent: Intent{Action: IntentCancel, TargetClientOrderID: wo.ClientOrderID, Realm: r, CancelSticky: true}})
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

func shouldAutoEmitCancel(prev spec.OrderState, ev OrderFSMEvent, next spec.OrderState) bool {
	if next != spec.StateAcked && next != spec.StatePartialFill {
		return false
	}
	switch prev {
	case spec.StateDispatching, spec.StateUnknownSubmit, spec.StateSigned, spec.StateSubmitted:
		return ev == FSMEvOrderAck || ev == FSMEvPartialFill || ev == FSMEvQueryWorking
	case spec.StateCancelPending, spec.StateCancelSigned, spec.StateUnknownCancel:
		return ev == FSMEvQueryWorking || ev == FSMEvPartialFill
	default:
		return false
	}
}

func cloneOrEmpty[K comparable, V any](src map[K]V) map[K]V {
	if src == nil {
		return make(map[K]V)
	}
	return maps.Clone(src)
}
func cloneFillRecords(src map[string]AppliedFillRecord) map[string]AppliedFillRecord {
	out := make(map[string]AppliedFillRecord, len(src))
	for k, v := range src {
		v.FillIDs = slices.Clone(v.FillIDs)
		out[k] = v
	}
	return out
}
func cloneRealmEventMap(src map[spec.Realm]map[string]int64) map[spec.Realm]map[string]int64 {
	out := make(map[spec.Realm]map[string]int64, len(src))
	for r, m := range src {
		out[r] = maps.Clone(m)
	}
	return out
}
func cloneWatermarkMap(src map[spec.InstrumentID]map[timeline.FactKind]FactWatermark) map[spec.InstrumentID]map[timeline.FactKind]FactWatermark {
	out := make(map[spec.InstrumentID]map[timeline.FactKind]FactWatermark, len(src))
	for id, m := range src {
		inner := make(map[timeline.FactKind]FactWatermark, len(m))
		for k, fw := range m {
			fw.SeenDiscriminators = slices.Clone(fw.SeenDiscriminators)
			inner[k] = fw
		}
		out[id] = inner
	}
	return out
}

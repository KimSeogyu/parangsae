package execution

import (
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type underlyingMetrics struct {
	Underlying               string
	Legs                     []HedgeGroupLegConfig
	NetDelta                 fixed.Int128
	GrossTargetQty           fixed.Int128
	KnownDust                fixed.Int128
	EffectiveDelta           fixed.Int128
	EffectiveNotional        fixed.Int128
	MinTradeableDustNotional fixed.Int128
	MarkPrice                fixed.Int128
	QuoteAsset               spec.AssetID
}

func groupUnderlyings(doc HedgeGroupConfigDoc, reg *spec.Registry) (map[string][]HedgeGroupLegConfig, []string) {
	byU := make(map[string][]HedgeGroupLegConfig)
	var keys []string
	for _, leg := range doc.Legs {
		u := leg.InstrumentID.String()
		if reg != nil {
			if inst, err := reg.Instrument(leg.InstrumentID, leg.Board); err == nil && inst.UnderlyingCode != "" {
				u = inst.UnderlyingCode
			}
		}
		if _, exists := byU[u]; !exists {
			keys = append(keys, u)
		}
		byU[u] = append(byU[u], leg)
	}
	slices.Sort(keys)
	return byU, keys
}

func (h *groupHost) computeUnderlyingMetrics(u string, legs []HedgeGroupLegConfig, nowUs int64) underlyingMetrics {
	m := underlyingMetrics{Underlying: u, Legs: legs, KnownDust: h.coord.KnownBaseFeeDust[u]}
	var netDelta, grossMax fixed.Int128
	for _, leg := range legs {
		signed := legSignedQty(h.legNetQty(leg))
		scaled, err := signed.MulDivFloor(leg.HedgeRatio, fixed.ScaleInt128)
		if err != nil {
			scaled = signed
		}
		netDelta, _ = netDelta.Add(scaled)
		absScaled, _ := scaled.Abs()
		if absScaled.Cmp(grossMax) > 0 {
			grossMax = absScaled
		}
	}
	m.NetDelta, m.GrossTargetQty = netDelta, grossMax
	absNet, _ := netDelta.Abs()
	effDelta, _ := absNet.Sub(m.KnownDust)
	if effDelta.Sign() < 0 {
		effDelta = fixed.Int128{}
	}
	m.EffectiveDelta = effDelta
	h.populateUnderlyingNotional(&m, nowUs)
	return m
}

func legSignedQty(q fixed.Int128) fixed.Int128 { return q }

func (h *groupHost) populateUnderlyingNotional(m *underlyingMetrics, nowUs int64) {
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	markPx, quote := h.selectHealthyUnderlyingMark(m.Legs, nowUs)
	m.MarkPrice, m.QuoteAsset = markPx, quote
	targetAsset := h.doc.MaxUnhedgedNotional.Asset
	if m.EffectiveDelta.Sign() > 0 && markPx.Sign() > 0 && quote != "" {
		rawNotional, _ := m.EffectiveDelta.MulDivFloor(markPx, fixed.ScaleInt128)
		if conv, err := ConvertViaFX(rawNotional, quote, targetAsset, fx); err == nil {
			m.EffectiveNotional = conv
		} else {
			m.EffectiveNotional = rawNotional
		}
	}
	m.MinTradeableDustNotional = h.computeMinTradeableDustNotional(m.Legs, fx, targetAsset, nowUs)
}

func (h *groupHost) selectHealthyUnderlyingMark(legs []HedgeGroupLegConfig, nowUs int64) (fixed.Int128, spec.AssetID) {
	marks := h.state.LastMarks()
	var fallbackPx fixed.Int128
	var fallbackQuote spec.AssetID
	for _, leg := range legs {
		l, err := h.reg.ListingAt(leg.InstrumentID, leg.Board, nowUs)
		if err != nil {
			continue
		}
		mq, has := marks[leg.InstrumentID]
		if !has || mq.Price.Sign() <= 0 {
			continue
		}
		if fallbackPx.Sign() <= 0 {
			fallbackPx, fallbackQuote = mq.Price, l.QuoteAsset
		}
		if leg.Realm.String() != h.coord.FailingRealm && !h.state.IsHalted(leg.Realm) {
			return mq.Price, l.QuoteAsset
		}
	}
	return fallbackPx, fallbackQuote
}

type dustNotionalArgs struct {
	leg         HedgeGroupLegConfig
	marks       map[spec.InstrumentID]ledger.MarkQuote
	fx          ledger.FXLookup
	targetAsset spec.AssetID
	nowUs       int64
}

func (h *groupHost) computeMinTradeableDustNotional(legs []HedgeGroupLegConfig, fx ledger.FXLookup, targetAsset spec.AssetID, nowUs int64) fixed.Int128 {
	marks := h.state.LastMarks()
	var best fixed.Int128
	for _, leg := range legs {
		cand := h.legMinTradeableNotional(dustNotionalArgs{
			leg: leg, marks: marks, fx: fx, targetAsset: targetAsset, nowUs: nowUs,
		})
		if cand.Cmp(best) > 0 {
			best = cand
		}
	}
	return best
}

func (h *groupHost) legMinTradeableNotional(a dustNotionalArgs) fixed.Int128 {
	l, err := h.reg.ListingAt(a.leg.InstrumentID, a.leg.Board, a.nowUs)
	if err != nil {
		return fixed.Int128{}
	}
	cand := l.MinNotional
	if mq, ok := a.marks[a.leg.InstrumentID]; ok && mq.Price.Sign() > 0 && l.LotStep.Sign() > 0 {
		if lotN, err := l.LotStep.MulDivCeil(mq.Price, fixed.ScaleInt128); err == nil && lotN.Cmp(cand) > 0 {
			cand = lotN
		}
	}
	if cand.Sign() <= 0 {
		return fixed.Int128{}
	}
	if conv, err := ConvertViaFX(cand, l.QuoteAsset, a.targetAsset, a.fx); err == nil {
		return conv
	}
	return cand
}

func (h *groupHost) isUnderlyingImbalanced(m underlyingMetrics) bool {
	if m.EffectiveNotional.Cmp(h.doc.MaxUnhedgedNotional.Amount) > 0 {
		return true
	}
	if m.EffectiveNotional.Cmp(m.MinTradeableDustNotional) >= 0 && m.GrossTargetQty.Sign() > 0 {
		bps, err := m.EffectiveDelta.MulDivFloor(fixed.Int128FromRaw(fixed.BpsDenom), m.GrossTargetQty)
		if err == nil && bps.Cmp(fixed.Int128FromRaw(h.doc.MaxDeltaImbalanceBps.Int64())) > 0 {
			return true
		}
	}
	return false
}

type spotDustFillArgs struct {
	leg       HedgeGroupLegConfig
	filledQty fixed.Int128
	fee       fixed.Int128
	feeAsset  spec.AssetID
	nowUs     int64
}

func (h *groupHost) recordSpotBaseFeeDust(a spotDustFillArgs) {
	if a.leg.InstrumentID.MarketType != spec.MarketSpot || a.fee.Sign() <= 0 {
		return
	}
	inst, err := h.reg.Instrument(a.leg.InstrumentID, a.leg.Board)
	if err != nil || a.feeAsset != inst.BaseCurrency {
		return
	}
	u := a.leg.InstrumentID.String()
	if inst.UnderlyingCode != "" {
		u = inst.UnderlyingCode
	}
	cur := h.coord.KnownBaseFeeDust[u]
	added, _ := cur.Add(a.fee)
	capVal := h.spotDustCap(a.leg, inst, a.filledQty, a.nowUs)
	if capVal.Sign() > 0 && added.Cmp(capVal) > 0 {
		added = capVal
	}
	if h.coord.KnownBaseFeeDust == nil {
		h.coord.KnownBaseFeeDust = make(map[string]fixed.Int128)
	}
	h.coord.KnownBaseFeeDust[u] = added
}

func (h *groupHost) spotDustCap(leg HedgeGroupLegConfig, inst spec.InstrumentSpec, filledQty fixed.Int128, nowUs int64) fixed.Int128 {
	l, err := h.reg.ListingAt(leg.InstrumentID, leg.Board, nowUs)
	if err != nil {
		return fixed.Int128{}
	}
	feeEst, _ := filledQty.FeeCeil(l.TakerFeeBps)
	capA := l.LotStep
	if feeEst.Cmp(capA) > 0 {
		capA = feeEst
	}
	markPx, quote := h.selectHealthyUnderlyingMark([]HedgeGroupLegConfig{leg}, nowUs)
	if markPx.Sign() <= 0 {
		return capA
	}
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	unhedgedInQuote, err := ConvertViaFX(h.doc.MaxUnhedgedNotional.Amount, h.doc.MaxUnhedgedNotional.Asset, quote, fx)
	if err != nil {
		return capA
	}
	capB, err := unhedgedInQuote.MulDivFloor(fixed.ScaleInt128, markPx)
	if err != nil || capB.Sign() <= 0 {
		return capA
	}
	if capB.Cmp(capA) < 0 {
		return capB
	}
	_ = inst
	return capA
}

func (h *groupHost) syncSpotDustAfterPositionChange(u string, legs []HedgeGroupLegConfig) {
	var curAbsSpot fixed.Int128
	hasSpot := false
	for _, leg := range legs {
		if leg.InstrumentID.MarketType != spec.MarketSpot {
			continue
		}
		hasSpot = true
		absQ, _ := h.legNetQty(leg).Abs()
		curAbsSpot, _ = curAbsSpot.Add(absQ)
	}
	if !hasSpot {
		return
	}
	prev := h.prevSpotQty[u]
	h.prevSpotQty[u] = curAbsSpot
	dust := h.coord.KnownBaseFeeDust[u]
	if curAbsSpot.IsZero() {
		delete(h.coord.KnownBaseFeeDust, u)
		return
	}
	if prev.Sign() > 0 && curAbsSpot.Cmp(prev) < 0 && dust.Sign() > 0 {
		scaled, err := dust.MulDivFloor(curAbsSpot, prev)
		if err == nil {
			h.coord.KnownBaseFeeDust[u] = scaled
		}
	}
}

func stepSlippageBps(maxBps fixed.Bps, steps, stepIdx int) fixed.Bps {
	if steps <= 1 {
		return maxBps
	}
	if stepIdx < 0 {
		stepIdx = 0
	}
	if stepIdx >= steps {
		stepIdx = steps - 1
	}
	val := (maxBps.Int64() * int64(stepIdx)) / int64(steps-1)
	if val < 0 {
		val = 0
	}
	if val > fixed.BpsDenom {
		val = fixed.BpsDenom
	}
	return fixed.MustBps(val)
}

func quantizeToLotStep(qty, step fixed.Int128) fixed.Int128 {
	if step.Sign() <= 0 || qty.Sign() <= 0 {
		return qty
	}
	k, err := qty.MulDivFloor(fixed.Int128FromRaw(1), step)
	if err != nil || k.Sign() <= 0 {
		return fixed.Int128{}
	}
	out, err := k.MulDivFloor(step, fixed.Int128FromRaw(1))
	if err != nil {
		return fixed.Int128{}
	}
	return out
}

func (h *groupHost) groupRealmFreeMargin(realm spec.Realm, quoteAsset spec.AssetID, nowUs int64) (fixed.Int128, error) {
	if h.state.LastAvailUs() > 0 {
		return h.state.View().FreeMargin(realm, quoteAsset)
	}
	gl, ok := h.state.Account(realm)
	if !ok || gl == nil {
		return fixed.Int128{}, nil
	}
	marks := h.state.LastMarks()
	markFn := func(id spec.InstrumentID) (ledger.MarkQuote, bool) {
		mq, has := marks[id]
		return mq, has
	}
	fx := NewFXLookup(h.state.LastFX(), nowUs)
	return gl.FreeMargin(ledger.MarginQuery{
		NowUs: nowUs, Asset: quoteAsset, Marks: markFn, FX: fx,
	})
}

func (h *groupHost) underlyingForLeg(leg HedgeGroupLegConfig) string {
	if inst, err := h.reg.Instrument(leg.InstrumentID, leg.Board); err == nil && inst.UnderlyingCode != "" {
		return inst.UnderlyingCode
	}
	return leg.InstrumentID.String()
}

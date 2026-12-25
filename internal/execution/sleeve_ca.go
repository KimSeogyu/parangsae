package execution

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func glInstrumentBucketSum(gl *ledger.GLControl, target ledger.CoAKey) fixed.Int128 {
	if gl == nil {
		return fixed.Int128{}
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return fixed.Int128{}
	}
	var sum fixed.Int128
	for k, v := range snap.Balances {
		if k.Realm == target.Realm && k.SleeveID == target.SleeveID && k.Bucket == target.Bucket && k.InstrumentID == target.InstrumentID {
			sum, _ = sum.Add(v)
		}
	}
	return sum
}

func (h *MultiSleeveHost) cashWeights(asset spec.AssetID, negative bool) (map[string]fixed.Int128, fixed.Int128) {
	bucket := ledger.BucketSettledCash
	if negative {
		bucket = ledger.BucketBorrowPayable
	}
	w := make(map[string]fixed.Int128)
	var total fixed.Int128
	for _, sid := range h.SortedSleeveIDs() {
		q := h.PhysicalGL.Balance(ledger.CoAKey{
			Realm: h.Realm, SleeveID: sid, Bucket: bucket, AssetID: asset,
		})
		if q.Sign() > 0 {
			w[sid] = q
			total, _ = total.Add(q)
		}
	}
	sysQ := h.PhysicalGL.Balance(ledger.CoAKey{
		Realm: h.Realm, SleeveID: SystemSleeveID, Bucket: bucket, AssetID: asset,
	})
	if sysQ.Sign() > 0 {
		total, _ = total.Add(sysQ)
	}
	return w, total
}

func allocateProRataFloor(total fixed.Int128, weights map[string]fixed.Int128, totalW fixed.Int128, sortedIDs []string) (map[string]fixed.Int128, fixed.Int128) {
	out := make(map[string]fixed.Int128)
	if totalW.Sign() <= 0 || total.IsZero() {
		return out, total
	}
	sign := total.Sign()
	absTotal := total
	if sign < 0 {
		absTotal, _ = total.Abs()
	}
	var cumW, prevAlloc fixed.Int128
	for _, sid := range sortedIDs {
		w := weights[sid]
		if w.Sign() <= 0 {
			continue
		}
		cumW, _ = cumW.Add(w)
		cumAlloc, _ := absTotal.MulDivFloor(cumW, totalW)
		delta, _ := cumAlloc.Sub(prevAlloc)
		if sign < 0 {
			delta, _ = delta.Neg()
		}
		out[sid] = delta
		prevAlloc = cumAlloc
	}
	signedPrev := prevAlloc
	if sign < 0 {
		signedPrev, _ = prevAlloc.Neg()
	}
	rem, _ := total.Sub(signedPrev)
	return out, rem
}

func (h *MultiSleeveHost) applyCorpActionMultiSleeve(f timeline.Fact) error {
	meta, _ := f.ControlMeta()
	if _, seen := h.AppliedEventIDs[meta.VenueEventID]; meta.VenueEventID != "" && seen {
		return nil
	}
	ca, ok := f.CorpActionData()
	if !ok {
		return UsageError("missing CorpActionData on FactSettledCorpAction")
	}
	id, ok := h.Interner.InstrumentByKey(f.InstrumentKey)
	if !ok || id.IsZero() {
		return UsageError("missing instrument key on multi-sleeve corp action")
	}
	qtys, sysQty, totalQ := h.longQuantitiesInclusive(id)
	if totalQ.Sign() <= 0 {
		h.recordAppliedEvent(meta.VenueEventID, f.TS.SourceAvailable)
		return nil
	}
	var err error
	switch ca.Kind {
	case timeline.CorpActionCashDividend:
		err = h.applyCashDividendMultiSleeve(caArgs{f: f, meta: meta, ca: ca, id: id, qtys: qtys, sysQty: sysQty, totalQ: totalQ})
	case timeline.CorpActionSpinoff:
		err = h.applySpinoffMultiSleeve(caArgs{f: f, meta: meta, ca: ca, id: id, qtys: qtys, sysQty: sysQty, totalQ: totalQ})
	case timeline.CorpActionStockDividend, timeline.CorpActionSplit, timeline.CorpActionReverseSplit, timeline.CorpActionCapitalReduction,
		timeline.CorpActionRightsEntitlement, timeline.CorpActionRightsExercise, timeline.CorpActionDelist, timeline.CorpActionTenderProRata:
		err = h.applyShareCorpActionMultiSleeve(caArgs{f: f, meta: meta, ca: ca, id: id, qtys: qtys, sysQty: sysQty, totalQ: totalQ})
	default:
		return UsageError(fmt.Sprintf("unsupported multi-sleeve corp action kind %d", ca.Kind))
	}
	if err != nil {
		return err
	}
	h.recordAppliedEvent(meta.VenueEventID, f.TS.SourceAvailable)
	return nil
}

type caArgs struct {
	f      timeline.Fact
	meta   timeline.ControlMeta
	ca     timeline.CorpActionPayload
	id     spec.InstrumentID
	qtys   map[string]fixed.Int128
	sysQty fixed.Int128
	totalQ fixed.Int128
}

func (h *MultiSleeveHost) longQuantitiesInclusive(id spec.InstrumentID) (map[string]fixed.Int128, fixed.Int128, fixed.Int128) {
	qtys := make(map[string]fixed.Int128)
	var total fixed.Int128
	for _, sid := range h.SortedSleeveIDs() {
		q := glInstrumentBucketSum(h.PhysicalGL, ledger.CoAKey{Realm: h.Realm, SleeveID: sid, Bucket: ledger.BucketPositionInventory, InstrumentID: id})
		if q.Sign() > 0 {
			qtys[sid] = q
			total, _ = total.Add(q)
		}
	}
	sysQ := glInstrumentBucketSum(h.PhysicalGL, ledger.CoAKey{Realm: h.Realm, SleeveID: SystemSleeveID, Bucket: ledger.BucketPositionInventory, InstrumentID: id})
	if sysQ.Sign() > 0 {
		total, _ = total.Add(sysQ)
	}
	return qtys, sysQ, total
}

func (h *MultiSleeveHost) applyCashDividendMultiSleeve(a caArgs) error {
	grossTotal, taxTotal := resolveTotalDividend(a.ca, a.totalQ)
	var sumG, sumT fixed.Int128
	sids := h.SortedSleeveIDs()
	allocG := make(map[string]fixed.Int128, len(sids))
	allocT := make(map[string]fixed.Int128, len(sids))
	for _, sid := range sids {
		q := a.qtys[sid]
		if q.Sign() <= 0 {
			continue
		}
		g, _ := grossTotal.MulDivFloor(q, a.totalQ)
		t := computeSleeveDividendTax(divTaxArgs{g: g, q: q, totalQ: a.totalQ, taxBps: a.ca.TaxBps, taxTotal: taxTotal})
		allocG[sid] = g
		allocT[sid] = t
		sumG, _ = sumG.Add(g)
		sumT, _ = sumT.Add(t)
	}
	clampExcessTax(sids, allocT, &sumT, taxTotal)
	for _, sid := range sids {
		if a.qtys[sid].Sign() <= 0 {
			continue
		}
		ov := &timeline.CorpActionAllocationOverride{GrossCashOverride: allocG[sid], WithholdingTax: allocT[sid]}
		if err := h.postCorpActionForSleeve(a, sid, ov); err != nil {
			return err
		}
	}
	remG, _ := grossTotal.Sub(sumG)
	remT, _ := taxTotal.Sub(sumT)
	if !remG.IsZero() || !remT.IsZero() {
		return h.postCorpActionToSystem(a, &timeline.CorpActionAllocationOverride{GrossCashOverride: remG, WithholdingTax: remT})
	}
	return nil
}

func resolveTotalDividend(ca timeline.CorpActionPayload, totalQ fixed.Int128) (fixed.Int128, fixed.Int128) {
	if ca.Override != nil && (ca.Override.GrossCashOverride.Sign() > 0 || ca.Override.WithholdingTax.Sign() > 0) {
		t := ca.Override.WithholdingTax
		if t.IsZero() && ca.TaxBps.Int64() > 0 {
			t, _ = ca.Override.GrossCashOverride.FeeCeil(ca.TaxBps)
		}
		return ca.Override.GrossCashOverride, t
	}
	gross, _ := totalQ.MulDivFloor(ca.CashPerShare, fixed.ScaleInt128)
	tax, _ := gross.FeeCeil(ca.TaxBps)
	return gross, tax
}

type divTaxArgs struct {
	g, q, totalQ fixed.Int128
	taxBps       fixed.Bps
	taxTotal     fixed.Int128
}

func computeSleeveDividendTax(a divTaxArgs) fixed.Int128 {
	if a.taxTotal.Sign() <= 0 {
		return fixed.Int128{}
	}
	if a.taxBps.Int64() > 0 {
		t, _ := a.g.FeeCeil(a.taxBps)
		return t
	}
	t, _ := a.taxTotal.MulDivCeil(a.q, a.totalQ)
	return t
}

func clampExcessTax(sids []string, allocT map[string]fixed.Int128, sumT *fixed.Int128, taxTotal fixed.Int128) {
	if sumT.Cmp(taxTotal) <= 0 {
		return
	}
	excess, _ := sumT.Sub(taxTotal)
	for i := len(sids) - 1; i >= 0 && excess.Sign() > 0; i-- {
		sid := sids[i]
		t := allocT[sid]
		if t.Sign() <= 0 {
			continue
		}
		cut := t
		if excess.Cmp(cut) < 0 {
			cut = excess
		}
		allocT[sid], _ = t.Sub(cut)
		*sumT, _ = sumT.Sub(cut)
		excess, _ = excess.Sub(cut)
	}
}

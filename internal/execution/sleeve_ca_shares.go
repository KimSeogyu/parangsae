package execution

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type shareTotals struct {
	NewShares fixed.Int128
	CILCash   fixed.Int128
	CILCost   fixed.Int128
	DeltaCost fixed.Int128
}

func (h *MultiSleeveHost) applyShareCorpActionMultiSleeve(a caArgs) error {
	tot := resolveShareTotals(a)
	var sumNew, sumCIL, sumCILCost, sumDelta fixed.Int128
	sids := h.SortedSleeveIDs()
	for _, sid := range sids {
		q := a.qtys[sid]
		if q.Sign() <= 0 {
			continue
		}
		ns := floorWholeShares(tot.NewShares, q, a.totalQ)
		cil, _ := tot.CILCash.MulDivFloor(q, a.totalQ)
		cilCost, _ := tot.CILCost.MulDivFloor(q, a.totalQ)
		delta, _ := tot.DeltaCost.MulDivFloor(q, a.totalQ)
		if a.ca.Override == nil {
			oldCost := glInstrumentBucketSum(h.PhysicalGL, ledger.CoAKey{Realm: h.Realm, SleeveID: sid, Bucket: ledger.BucketPositionCost, InstrumentID: a.id})
			delta = residualShareCostTransfer(resCostReq{oldCost: oldCost, totNew: tot.NewShares, q: q, totalQ: a.totalQ, allocNew: ns})
		}
		sumNew, _ = sumNew.Add(ns)
		sumCIL, _ = sumCIL.Add(cil)
		sumCILCost, _ = sumCILCost.Add(cilCost)
		sumDelta, _ = sumDelta.Add(delta)
		ov := &timeline.CorpActionAllocationOverride{NewShares: ns, CILCash: cil, CILCostBasis: cilCost, CostBasisDelta: delta, GrossCashOverride: cil}
		if err := h.postCorpActionForSleeve(a, sid, ov); err != nil {
			return err
		}
	}
	remNew, _ := tot.NewShares.Sub(sumNew)
	remCIL, _ := tot.CILCash.Sub(sumCIL)
	remCILCost, _ := tot.CILCost.Sub(sumCILCost)
	remDelta, _ := tot.DeltaCost.Sub(sumDelta)
	if a.sysQty.Sign() > 0 || !remNew.IsZero() || !remCIL.IsZero() || !remCILCost.IsZero() || !remDelta.IsZero() {
		ov := &timeline.CorpActionAllocationOverride{NewShares: remNew, CILCash: remCIL, CILCostBasis: remCILCost, CostBasisDelta: remDelta, GrossCashOverride: remCIL}
		return h.postCorpActionToSystem(a, ov)
	}
	return nil
}

type resCostReq struct {
	oldCost  fixed.Int128
	totNew   fixed.Int128
	q        fixed.Int128
	totalQ   fixed.Int128
	allocNew fixed.Int128
}

func residualShareCostTransfer(r resCostReq) fixed.Int128 {
	if r.oldCost.Sign() <= 0 || r.totNew.Sign() <= 0 || r.q.Sign() <= 0 || r.totalQ.Sign() <= 0 {
		return fixed.Int128{}
	}
	num := new(big.Int).Mul(r.totNew.BigInt(), r.q.BigInt())
	sub := new(big.Int).Mul(r.allocNew.BigInt(), r.totalQ.BigInt())
	diff := new(big.Int).Sub(num, sub)
	if diff.Sign() <= 0 {
		return fixed.Int128{}
	}
	val := new(big.Int).Quo(new(big.Int).Mul(r.oldCost.BigInt(), diff), num)
	if val.Sign() <= 0 {
		return fixed.Int128{}
	}
	var b [16]byte
	if len(val.Bytes()) > len(b) {
		return fixed.Int128{}
	}
	val.FillBytes(b[:])
	res := fixed.Int128FromBytes16(b)
	neg, _ := res.Neg()
	return neg
}

func resolveShareTotals(a caArgs) shareTotals {
	if a.ca.Override != nil {
		cil := a.ca.Override.CILCash
		if cil.IsZero() {
			cil = a.ca.Override.GrossCashOverride
		}
		return shareTotals{
			NewShares: a.ca.Override.NewShares, CILCash: cil,
			CILCost: a.ca.Override.CILCostBasis, DeltaCost: a.ca.Override.CostBasisDelta,
		}
	}
	var newS fixed.Int128
	if a.ca.Den > 0 {
		newS = floorWholeShares(a.totalQ, fixed.Int128FromRaw(a.ca.Num), fixed.Int128FromRaw(a.ca.Den))
	}
	return shareTotals{NewShares: newS}
}

func floorWholeShares(total, num, den fixed.Int128) fixed.Int128 {
	raw, _ := total.MulDivFloor(num, den)
	w, err := raw.WholeInt64()
	if err != nil || w <= 0 {
		return fixed.Int128{}
	}
	res, _ := fixed.Int128FromInt(w)
	return res
}

type spinoffTargets struct {
	pNew, cNew, pDelta, cDelta fixed.Int128
}

func resolveSpinoffTargets(a caArgs) spinoffTargets {
	var t spinoffTargets
	if a.ca.Override != nil {
		if a.ca.Override.ParentNewShares != nil {
			t.pNew = *a.ca.Override.ParentNewShares
		}
		t.cNew = a.ca.Override.NewShares
		t.pDelta = a.ca.Override.ParentCostBasisDelta
		t.cDelta = a.ca.Override.CostBasisDelta
		return t
	}
	if a.ca.Den > 0 {
		t.pNew = a.totalQ
		t.cNew = floorWholeShares(a.totalQ, fixed.Int128FromRaw(a.ca.Num), fixed.Int128FromRaw(a.ca.Den))
	}
	return t
}

func (h *MultiSleeveHost) applySpinoffMultiSleeve(a caArgs) error {
	t := resolveSpinoffTargets(a)
	totAll, _ := t.pNew.Add(t.cNew)
	var sum spinoffTargets
	for _, sid := range h.SortedSleeveIDs() {
		q := a.qtys[sid]
		if q.Sign() <= 0 {
			continue
		}
		ov := h.buildSpinoffSleeveOverride(spinoffSleeveReq{a: a, sid: sid, q: q, t: t, totAll: totAll})
		sum.pNew, _ = sum.pNew.Add(*ov.ParentNewShares)
		sum.cNew, _ = sum.cNew.Add(ov.NewShares)
		sum.pDelta, _ = sum.pDelta.Add(ov.ParentCostBasisDelta)
		sum.cDelta, _ = sum.cDelta.Add(ov.CostBasisDelta)
		if err := h.postCorpActionForSleeve(a, sid, ov); err != nil {
			return err
		}
	}
	return h.postSpinoffResidual(a, t, sum)
}

type spinoffSleeveReq struct {
	a      caArgs
	sid    string
	q      fixed.Int128
	t      spinoffTargets
	totAll fixed.Int128
}

func (h *MultiSleeveHost) buildSpinoffSleeveOverride(r spinoffSleeveReq) *timeline.CorpActionAllocationOverride {
	sp := floorWholeShares(r.t.pNew, r.q, r.a.totalQ)
	sc := floorWholeShares(r.t.cNew, r.q, r.a.totalQ)
	spd, _ := r.t.pDelta.MulDivFloor(r.q, r.a.totalQ)
	scd, _ := r.t.cDelta.MulDivFloor(r.q, r.a.totalQ)
	if r.a.ca.Override == nil {
		oldCost := glInstrumentBucketSum(h.PhysicalGL, ledger.CoAKey{Realm: h.Realm, SleeveID: r.sid, Bucket: ledger.BucketPositionCost, InstrumentID: r.a.id})
		sTot, _ := sp.Add(sc)
		negDelta := residualShareCostTransfer(resCostReq{oldCost: oldCost, totNew: r.totAll, q: r.q, totalQ: r.a.totalQ, allocNew: sTot})
		spd, scd = splitSpinoffDelta(negDelta, sp, sTot)
	}
	return &timeline.CorpActionAllocationOverride{ParentNewShares: &sp, NewShares: sc, ParentCostBasisDelta: spd, CostBasisDelta: scd}
}

func (h *MultiSleeveHost) postSpinoffResidual(a caArgs, t, sum spinoffTargets) error {
	rp, _ := t.pNew.Sub(sum.pNew)
	rc, _ := t.cNew.Sub(sum.cNew)
	rpd, _ := t.pDelta.Sub(sum.pDelta)
	rcd, _ := t.cDelta.Sub(sum.cDelta)
	if a.ca.Override == nil && (!rpd.IsZero() || !rcd.IsZero()) {
		sysDelta, _ := rpd.Add(rcd)
		rTot, _ := rp.Add(rc)
		rpd, rcd = splitSpinoffDelta(sysDelta, rp, rTot)
	}
	if a.sysQty.Sign() > 0 || !rp.IsZero() || !rc.IsZero() || !rpd.IsZero() || !rcd.IsZero() {
		ov := &timeline.CorpActionAllocationOverride{ParentNewShares: &rp, NewShares: rc, ParentCostBasisDelta: rpd, CostBasisDelta: rcd}
		return h.postCorpActionToSystem(a, ov)
	}
	return nil
}

func splitSpinoffDelta(delta, pShares, totShares fixed.Int128) (fixed.Int128, fixed.Int128) {
	if delta.IsZero() || totShares.Sign() <= 0 {
		return delta, fixed.Int128{}
	}
	pDelta, _ := delta.MulDivFloor(pShares, totShares)
	cDelta, _ := delta.Sub(pDelta)
	return pDelta, cDelta
}

func (h *MultiSleeveHost) postCorpActionForSleeve(a caArgs, sid string, ov *timeline.CorpActionAllocationOverride) error {
	entID, _ := spec.ParseInstrumentID(a.ca.EntitlementInstrumentID)
	if _, err := h.PhysicalGL.ApplyCorpAction(ledger.CorpActionPosting{
		AvailUs: a.f.TS.SourceAvailable, SleeveID: sid, InstrumentID: a.id, Kind: a.ca.Kind,
		EntitlementInstrumentID: entID, CashPerShare: a.ca.CashPerShare, Num: a.ca.Num, Den: a.ca.Den, TaxBps: a.ca.TaxBps,
		AllocationOverride: ov, Correlation: spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: sid, JournalEntryID: a.meta.VenueEventID},
	}); err != nil {
		return err
	}
	sleeveCA := a.ca
	sleeveCA.Override = ov
	sleeveMeta := a.meta
	sleeveMeta.SleeveID = sid
	sleeveMeta.VenueEventID = a.meta.VenueEventID + ":" + sid
	sf := timeline.NewSettledCorpActionFact(a.f.TS, a.f.InstrumentKey, sleeveCA, sleeveMeta)
	_, err := runtime.Step(h.Sleeves[sid].State, sf)
	return err
}

func (h *MultiSleeveHost) postCorpActionToSystem(a caArgs, ov *timeline.CorpActionAllocationOverride) error {
	entID, _ := spec.ParseInstrumentID(a.ca.EntitlementInstrumentID)
	_, err := h.PhysicalGL.ApplyCorpAction(ledger.CorpActionPosting{
		AvailUs: a.f.TS.SourceAvailable, SleeveID: SystemSleeveID, InstrumentID: a.id, Kind: a.ca.Kind,
		EntitlementInstrumentID: entID, CashPerShare: a.ca.CashPerShare, Num: a.ca.Num, Den: a.ca.Den, TaxBps: a.ca.TaxBps,
		AllocationOverride: ov, Correlation: spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: SystemSleeveID, JournalEntryID: a.meta.VenueEventID},
	})
	return err
}

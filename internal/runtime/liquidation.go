package runtime

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liqRealmCtx struct {
	gl    *ledger.GLControl
	r     spec.Realm
	venue spec.VenueSpec
	rule  spec.MarginRule
	held  []spec.InstrumentID
	ts    int64
}

func (acc *runAcc) evaluateLiquidation(vm *VenueMechanics, ts int64) error {
	for _, r := range acc.st.realms {
		if err := acc.liquidateRealm(vm, r, ts); err != nil {
			return err
		}
	}
	return nil
}

func (acc *runAcc) liquidateRealm(vm *VenueMechanics, r spec.Realm, ts int64) error {
	gl := acc.st.accounts[r]
	venue, err := acc.st.cfg.Registry.Venue(r.VenueID)
	if err != nil {
		return err
	}
	held := acc.st.View().HeldInstruments(r)
	if len(held) == 0 {
		return nil
	}
	lctx := liqRealmCtx{gl: gl, r: r, venue: venue, rule: acc.st.marginRules[r.VenueID], held: held, ts: ts}
	liquidated, err := acc.liquidateUnderMargined(lctx)
	if err != nil {
		return err
	}
	accEq, eqErr := gl.CrossAccountEquity(ts, venue.AccountBaseCurrency, acc.st.markLookup, acc.st.fxLookup)
	if eqErr == nil && accEq.Sign() < 0 {
		liquidated = true
		if err := acc.clearBankruptcy(lctx); err != nil {
			return err
		}
	}
	if !liquidated {
		return nil
	}
	return acc.haltAndCancelRealm(vm, r, ts)
}

func (acc *runAcc) haltAndCancelRealm(vm *VenueMechanics, r spec.Realm, ts int64) error {
	acc.st.liquidationCount++
	acc.st.haltedRealms[r] = true
	acc.st.haltReasons[r] |= HaltLiquidation
	acc.st.haltEpoch++
	acc.st.rollingHash = computeRollingHash(acc.st.rollingHash, ts, StepOutput{Halted: true}, nil)
	for _, wo := range acc.st.WorkingOrders() {
		if wo.Realm != r {
			continue
		}
		var outs []StepOutput
		if err := vm.cancelImmediate(cancelReq{st: acc.st, availUs: ts, cid: wo.ClientOrderID, reason: CancelReasonLiquidation, outs: &outs}); err != nil {
			return err
		}
		for _, o := range outs {
			acc.ingestStepOutput(ts, timeline.Fact{}, o)
		}
	}
	return nil
}

func (acc *runAcc) liquidateUnderMargined(c liqRealmCtx) (bool, error) {
	crossEq, err := c.gl.CrossEquity(c.ts, c.venue.AccountBaseCurrency, acc.st.markLookup, acc.st.fxLookup)
	if err != nil {
		return false, nil
	}
	var crossMM fixed.Int128
	var crossCands, isoCands []spec.InstrumentID
	for _, id := range c.held {
		isIso, isCross, mm := acc.evalPosLiqMargin(c, id, crossEq)
		if isIso {
			isoCands = append(isoCands, id)
		} else if isCross {
			crossMM, _ = crossMM.Add(mm)
			crossCands = append(crossCands, id)
		}
	}
	return acc.executeLiqLists(c, liqCandidates{crossEq: crossEq, crossMM: crossMM, iso: isoCands, cross: crossCands})
}

type liqCandidates struct {
	crossEq, crossMM fixed.Int128
	iso, cross       []spec.InstrumentID
}

func (acc *runAcc) evalPosLiqMargin(c liqRealmCtx, id spec.InstrumentID, crossEq fixed.Int128) (bool, bool, fixed.Int128) {
	listing, lErr := acc.st.listingAt(id, c.ts)
	pos := acc.st.View().Position(c.r, id)
	mq, hasMark := acc.st.markLookup(id)
	if lErr != nil || !hasMark || pos.NetQty.IsZero() {
		return false, false, fixed.Int128{}
	}
	ctx := spec.MarginContext{
		Realm: c.r, Venue: c.venue, Listing: listing, MarginMode: listing.MarginMode,
		AccountEquity: crossEq, CrossEquity: crossEq, PositionQty: pos.NetQty, MarkPrice: mq.Price,
	}
	if id.MarketType != spec.MarketPerp && pos.NetQty.Sign() < 0 {
		ctx.ShortLiability = c.gl.Balance(ledger.CoAKey{Realm: c.r, SleeveID: acc.st.cfg.DefaultSleeveID, AssetID: listing.QuoteAsset, InstrumentID: id, Bucket: ledger.BucketShortLiability})
		ctx.BorrowPayable = c.gl.Balance(ledger.CoAKey{Realm: c.r, SleeveID: acc.st.cfg.DefaultSleeveID, AssetID: listing.QuoteAsset, InstrumentID: id, Bucket: ledger.BucketBorrowPayable})
	}
	if id.MarketType == spec.MarketPerp && listing.MarginMode == spec.MarginIsolated {
		locked := c.gl.Balance(ledger.CoAKey{Realm: c.r, SleeveID: acc.st.cfg.DefaultSleeveID, AssetID: listing.MarginAsset, InstrumentID: id, Bucket: ledger.BucketLockedCollateral})
		mm, mmErr := evalMaintenanceMargin(c.rule, ctx)
		isoEq, _ := locked.Add(pos.Unrealized)
		return locked.Sign() < 0 || (mmErr == nil && isoEq.Cmp(mm) < 0), false, fixed.Int128{}
	}
	if id.MarketType == spec.MarketPerp || pos.NetQty.Sign() < 0 {
		if mm, mmErr := evalMaintenanceMargin(c.rule, ctx); mmErr == nil {
			conv, _ := mm.MulDivCeil(resolveReportingRate(acc.st, listing.MarginAsset, c.venue.AccountBaseCurrency), fixed.ScaleInt128)
			return false, true, conv
		}
	}
	return false, false, fixed.Int128{}
}

func (acc *runAcc) executeLiqLists(c liqRealmCtx, cand liqCandidates) (bool, error) {
	didLiq := false
	for _, id := range cand.iso {
		if err := acc.postLiqClose(c.gl, c.r, id, c.ts); err != nil {
			return didLiq, err
		}
		didLiq = true
	}
	if cand.crossMM.Sign() > 0 && cand.crossEq.Cmp(cand.crossMM) < 0 {
		for _, id := range cand.cross {
			if err := acc.postLiqClose(c.gl, c.r, id, c.ts); err != nil {
				return didLiq, err
			}
			didLiq = true
		}
	}
	return didLiq, nil
}

func (acc *runAcc) postLiqClose(gl *ledger.GLControl, r spec.Realm, id spec.InstrumentID, ts int64) error {
	pos := acc.st.View().Position(r, id)
	absQ, _ := pos.NetQty.Abs()
	mq, _ := acc.st.markLookup(id)
	listing, err := acc.st.listingAt(id, ts)
	if err != nil || absQ.IsZero() || mq.Price.Sign() <= 0 {
		return nil
	}
	feeAsset := listing.MarginAsset
	if feeAsset == "" {
		feeAsset = listing.QuoteAsset
	}
	je, err := gl.ApplyLiquidation(ledger.LiquidationPosting{
		AvailUs: ts, SleeveID: acc.st.cfg.DefaultSleeveID, InstrumentID: id, CloseQty: absQ,
		ExecPrice: mq.Price, MarkPrice: mq.Price, FeeAsset: feeAsset,
		Correlation: spec.CorrelationEnvelope{Realm: r, SleeveID: acc.st.cfg.DefaultSleeveID, InstrumentID: id, DecisionTimeUs: ts},
	})
	if err != nil {
		return err
	}
	acc.ingestStepOutput(ts, timeline.Fact{}, StepOutput{Journal: []ledger.JournalEntry{je}})
	return nil
}

func (acc *runAcc) clearBankruptcy(c liqRealmCtx) error {
	for _, id := range c.held {
		pos := acc.st.View().Position(c.r, id)
		listing, err := acc.st.listingAt(id, c.ts)
		mq, hasMark := acc.st.markLookup(id)
		if err != nil || !hasMark || id.MarketType == spec.MarketPerp || pos.NetQty.Sign() <= 0 {
			continue
		}
		entries, fErr := c.gl.ApplyFill(ledger.FillPosting{
			AvailUs: c.ts, SleeveID: acc.st.cfg.DefaultSleeveID, InstrumentID: id, Side: spec.SideSell,
			Qty: pos.NetQty, Price: mq.Price, MarkPrice: mq.Price, FeeAsset: listing.QuoteAsset,
			Correlation: spec.CorrelationEnvelope{Realm: c.r, SleeveID: acc.st.cfg.DefaultSleeveID, InstrumentID: id, DecisionTimeUs: c.ts},
		})
		if fErr == nil {
			acc.ingestStepOutput(c.ts, timeline.Fact{}, StepOutput{Journal: entries})
		}
	}
	base := c.venue.AccountBaseCurrency
	accEq, err := c.gl.CrossAccountEquity(c.ts, base, acc.st.markLookup, acc.st.fxLookup)
	if err == nil && accEq.Sign() < 0 {
		amt, _ := accEq.Neg()
		je, cErr := c.gl.ApplyInsuranceClearance(ledger.InsuranceClearancePosting{
			AvailUs: c.ts, SleeveID: acc.st.cfg.DefaultSleeveID, Asset: base, Amount: amt,
			Correlation: spec.CorrelationEnvelope{Realm: c.r, SleeveID: acc.st.cfg.DefaultSleeveID, DecisionTimeUs: c.ts},
		})
		if cErr != nil {
			return cErr
		}
		acc.st.bankruptRealms[c.r] = true
		acc.ingestStepOutput(c.ts, timeline.Fact{}, StepOutput{Journal: []ledger.JournalEntry{je}})
	}
	return nil
}

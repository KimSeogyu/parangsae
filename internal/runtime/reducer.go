package runtime

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type stepAcc struct {
	st      *RuntimeState
	availUs int64
	out     StepOutput
	ctrlMut *controlMutation
}

func Step(st *RuntimeState, f timeline.Fact) (StepOutput, error) {
	if st == nil {
		return StepOutput{}, fmt.Errorf("runtime: nil RuntimeState")
	}
	res := stepAcc{st: st, availUs: f.TS.SourceAvailable}
	if err := res.dispatch(f); err != nil {
		return StepOutput{}, err
	}
	isDec := f.Kind == timeline.FactHorizonWatermark && f.Flags&timeline.FactFlagDecisionBarrier != 0 && f.Flags&timeline.FactFlagWarmup == 0
	if len(res.out.Intents) > 0 || len(res.out.Journal) > 0 || len(res.out.Rejects) > 0 || res.out.Halted || res.ctrlMut != nil {
		st.rollingHash = computeRollingHash(st.rollingHash, res.availUs, res.out, res.ctrlMut)
	}
	res.out.RollingHash = st.rollingHash
	if sink := st.cfg.TelemetrySink; sink != nil {
		for _, je := range res.out.Journal {
			sink.OnJournal(je)
		}
		for _, rej := range res.out.Rejects {
			sink.OnReject(rej.ReasonCode, rej.Correlation)
		}
		sink.OnStep(res.availUs, res.out.RollingHash, isDec, len(res.out.Intents) > 0 || len(res.out.Journal) > 0 || res.out.Halted)
	}
	return res.out, nil
}

func (a *stepAcc) dispatch(f timeline.Fact) error {
	switch {
	case f.Kind >= timeline.FactUniverseStatus && f.Kind <= timeline.FactDisclosure:
		if (f.Kind == timeline.FactFundingRate && f.Flags&timeline.FactFlagFundingSettledOverride != 0) ||
			(f.Kind == timeline.FactCorpAction && f.Flags&timeline.FactFlagCorpActionSettled != 0) {
			return a.applySettledOverrideFact(f)
		}
		return a.applyMarketFact(f)
	case f.Kind == timeline.FactHorizonWatermark:
		return a.applyHorizonFact(f)
	case (f.Kind >= timeline.FactOrderDispatched && f.Kind <= timeline.FactOrderUnknown) || f.Kind == timeline.FactExternalOrderSubmitted:
		return a.applyExecFact(f)
	case f.Kind == timeline.FactLiquidationOrADL:
		return a.applyLiquidationFact(f)
	case f.Kind == timeline.FactRiskControlEvent:
		return a.applyRiskControlFact(f)
	default:
		return fmt.Errorf("runtime: unsupported fact kind %d", f.Kind)
	}
}

func (a *stepAcc) applySettledOverrideFact(f timeline.Fact) error {
	meta, hasMeta := f.ControlMeta()
	realm := a.resolveRealm(meta.RealmKey)
	gl := a.st.accounts[realm]
	if gl == nil {
		return fmt.Errorf("runtime: unknown realm %s", realm)
	}
	if hasMeta && a.isDuplicateLedgerEvent(realm, meta.VenueEventID, f.TS.SourceAvailable) {
		return nil
	}
	id, _ := a.st.cfg.Interner.InstrumentByKey(f.InstrumentKey)
	if err := a.postFundingOrCA(fundingCAReq{gl: gl, f: f, id: id, sleeve: a.sleeveOrDefault(meta.SleeveID), corr: a.corrFromMeta(realm, meta, id), isOverride: true}); err != nil {
		return err
	}
	if hasMeta {
		a.recordLedgerEvent(realm, meta.VenueEventID, f.TS.SourceAvailable)
	}
	return nil
}

type fundingCAReq struct {
	gl         *ledger.GLControl
	f          timeline.Fact
	id         spec.InstrumentID
	sleeve     string
	corr       spec.CorrelationEnvelope
	isOverride bool
}

func (a *stepAcc) postFundingOrCA(req fundingCAReq) error {
	if req.f.Kind == timeline.FactFundingRate {
		rate, ov, _ := req.f.FundingRate()
		fp := ledger.FundingPosting{AvailUs: req.f.TS.SourceAvailable, SleeveID: req.sleeve, InstrumentID: req.id, Correlation: req.corr}
		if req.isOverride {
			fp.SettledOverride = &ov
		} else if mq, ok := a.st.markLookup(req.id); ok {
			fp.Rate, fp.MarkPrice = rate, mq.Price
		} else {
			return nil
		}
		je, err := req.gl.ApplyFunding(fp)
		if err == nil && len(je.Lines) > 0 {
			a.out.Journal = append(a.out.Journal, je)
		}
		return err
	}
	p, _ := req.f.CorpActionData()
	entID, _ := spec.ParseInstrumentID(p.EntitlementInstrumentID)
	entries, err := req.gl.ApplyCorpAction(ledger.CorpActionPosting{
		AvailUs: req.f.TS.SourceAvailable, SleeveID: req.sleeve, InstrumentID: req.id, Kind: p.Kind, EntitlementInstrumentID: entID,
		CashPerShare: p.CashPerShare, Num: p.Num, Den: p.Den, TaxBps: p.TaxBps, AllocationOverride: p.Override, Correlation: req.corr,
	})
	a.out.Journal = append(a.out.Journal, entries...)
	return err
}

func (a *stepAcc) applyMarketFact(f timeline.Fact) error {
	id, _ := a.st.cfg.Interner.InstrumentByKey(f.InstrumentKey)
	if a.st.dedupMarketFact(id, f) {
		return nil
	}
	a.st.interner.observeKey(f.InstrumentKey)
	a.availUs = a.st.advanceCausalHorizon(id.VenueID, f.TS.SourceAvailable)
	a.st.lastAvailUs = max(a.st.lastAvailUs, a.availUs)
	a.st.lastIngestSeq = max(a.st.lastIngestSeq, f.TS.IngestSeq)
	updateMarkAndFXFromFact(a.st, f, id, a.availUs)
	if a.st.cfg.Mode == RunModeSimulatedBacktest && f.Flags&timeline.FactFlagWarmup == 0 && (f.Kind == timeline.FactFundingRate || f.Kind == timeline.FactCorpAction) {
		if realm, ok := a.st.realmForInstrument(id); ok {
			corr := spec.CorrelationEnvelope{Realm: realm, SleeveID: a.st.cfg.DefaultSleeveID, InstrumentID: id, DecisionTimeUs: a.availUs}
			if err := a.postFundingOrCA(fundingCAReq{gl: a.st.accounts[realm], f: f, id: id, sleeve: a.st.cfg.DefaultSleeveID, corr: corr}); err != nil {
				return err
			}
		}
	}
	ev := timeline.SealFact(a.availUs, f)
	if f.Flags&timeline.FactFlagWarmup != 0 {
		return a.st.strategy.OnWarmupFact(ev, a.st.View())
	}
	return a.st.strategy.OnFact(ev, a.st.View())
}

func (a *stepAcc) applyHorizonFact(f timeline.Fact) error {
	var venue spec.VenueID
	if id, ok := a.st.cfg.Interner.InstrumentByKey(f.InstrumentKey); ok && f.InstrumentKey != 0 {
		venue = id.VenueID
	}
	a.availUs = a.st.advanceCausalHorizon(venue, f.TS.SourceAvailable)
	a.st.lastAvailUs = max(a.st.lastAvailUs, a.availUs)
	if f.Flags&timeline.FactFlagDecisionBarrier == 0 || f.Flags&timeline.FactFlagWarmup != 0 {
		return nil
	}
	a.st.decisionSeq++
	rawIntents, err := a.st.strategy.OnDecision(a.availUs, a.st.View())
	if err != nil {
		return err
	}
	a.bindDecisionIntents(rawIntents)
	a.enforcePositionRiskRules(a.availUs)
	return nil
}

func (a *stepAcc) applyLiquidationFact(f timeline.Fact) error {
	meta, ok := f.ControlMeta()
	if !ok {
		return fmt.Errorf("runtime: missing control meta on liquidation fact")
	}
	realm := a.resolveRealm(meta.RealmKey)
	gl := a.st.accounts[realm]
	if gl == nil {
		return fmt.Errorf("runtime: unknown realm %s", realm)
	}
	if a.isDuplicateLedgerEvent(realm, meta.VenueEventID, f.TS.SourceAvailable) {
		return nil
	}
	id, _ := a.st.cfg.Interner.InstrumentByKey(f.InstrumentKey)
	je, err := gl.ApplyLiquidation(ledger.LiquidationPosting{
		AvailUs: f.TS.SourceAvailable, SleeveID: a.sleeveOrDefault(meta.SleeveID), InstrumentID: id,
		CloseQty: meta.Qty, ExecPrice: meta.Price, MarkPrice: a.markPriceOr(id, meta.Price),
		Fee: meta.Fee, InsuranceCredit: meta.InsuranceCredit, FeeAsset: spec.AssetID(meta.FeeAsset),
		PostFillIsolatedLocked: optInt128(meta.HasPostFillIsolatedLocked, meta.PostFillIsolatedLocked),
		Correlation:            a.corrFromMeta(realm, meta, id),
	})
	if err != nil {
		return err
	}
	a.out.Journal = append(a.out.Journal, je)
	a.st.liquidationCount++
	a.latchHalt(realm, HaltLiquidation)
	a.recordLedgerEvent(realm, meta.VenueEventID, f.TS.SourceAvailable)
	return nil
}

func (a *stepAcc) applyRiskControlFact(f timeline.Fact) error {
	meta, ok := f.ControlMeta()
	if !ok {
		return ErrUnknownRiskControlReason
	}
	realm := a.resolveRealm(meta.RealmKey)
	if a.isDuplicateLedgerEvent(realm, meta.VenueEventID, f.TS.SourceAvailable) {
		return nil
	}
	a.ctrlMut = &controlMutation{reasonCode: meta.ReasonCode, controlSource: meta.ControlSource, realmKey: meta.RealmKey, sleeveID: meta.SleeveID, rawJSON: meta.RawJSON}
	if err := a.dispatchRiskControl(realm, f.TS.SourceAvailable, meta); err != nil {
		return err
	}
	a.recordLedgerEvent(realm, meta.VenueEventID, f.TS.SourceAvailable)
	return nil
}

func (a *stepAcc) dispatchRiskControl(realm spec.Realm, availUs int64, meta timeline.ControlMeta) error {
	switch meta.ReasonCode {
	case "bootstrap", "external_cashflow", "interest_settled", "borrow_fee_settled", "settlement_matured", "isolated_collateral_adjusted", "insurance_clearance":
		return a.dispatchRiskLedger(realm, availUs, meta)
	case "reconcile_mark_snapshot", "baseline_cashflow_adjust", "daily_rollover", "compaction_prune",
		"halt_triggered", "daily_loss_breached", "venue_protocol_anomaly", "halt_cleared":
		return a.st.dispatchRiskMeta(realm, meta, a.latchHalt)
	case "sleeve_guard_reject", "outbound_queue_full", "warmup_start", "warmup_end":
		return nil
	case "schedule_cancel_dispatched":
		return nil
	default:
		return ErrUnknownRiskControlReason
	}
}

func optInt128(ok bool, v fixed.Int128) *fixed.Int128 {
	if !ok {
		return nil
	}
	c := v
	return &c
}
func (a *stepAcc) resolveRealm(k string) spec.Realm {
	if r, err := spec.ParseRealm(k); k != "" && err == nil {
		return r
	}
	return a.st.cfg.DefaultRealm
}
func (a *stepAcc) sleeveOrDefault(s string) string {
	if s != "" {
		return s
	}
	return a.st.cfg.DefaultSleeveID
}
func (a *stepAcc) markPriceOr(id spec.InstrumentID, fallback fixed.Int128) fixed.Int128 {
	if mq, ok := a.st.markLookup(id); ok && mq.Price.Sign() > 0 {
		return mq.Price
	}
	return fallback
}
func (a *stepAcc) corrFromMeta(r spec.Realm, meta timeline.ControlMeta, id spec.InstrumentID) spec.CorrelationEnvelope {
	return spec.CorrelationEnvelope{
		Realm: r, SleeveID: a.sleeveOrDefault(meta.SleeveID), InstrumentID: id,
		DecisionTimeUs: meta.DecisionTimeUs, IntentID: meta.IntentID, ClientOrderID: meta.ClientOrderID,
		VenueOrderID: meta.VenueOrderID, VenueFillID: meta.VenueFillID,
	}
}
func (a *stepAcc) isDuplicateLedgerEvent(r spec.Realm, id string, availUs int64) bool {
	if id == "" {
		return false
	}
	if wm := a.st.ledgerPruneWatermarkUs[r]; wm > 0 && availUs > 0 && availUs < wm {
		return true
	}
	return a.st.HasAppliedLedgerEvent(r, id)
}
func (a *stepAcc) recordLedgerEvent(r spec.Realm, id string, availUs int64) {
	if id != "" {
		if a.st.appliedLedgerEventIDs[r] == nil {
			a.st.appliedLedgerEventIDs[r] = make(map[string]int64)
		}
		a.st.appliedLedgerEventIDs[r][id] = availUs
	}
}
func (a *stepAcc) latchHalt(r spec.Realm, mask HaltReasonMask) {
	a.st.haltReasons[r] |= mask
	a.st.haltedRealms[r] = true
	a.st.haltEpoch++
	a.out.Halted = true
}

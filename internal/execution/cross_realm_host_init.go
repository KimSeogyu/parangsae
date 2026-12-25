package execution

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type groupStep1Args struct {
	snap  RealmSnapshot
	recs  []WALRecord
	fresh bool
	nowUs int64
}

func (h *groupHost) buildGroupRuntimeAndWatchdogs(a groupStep1Args) error {
	marginRules := make(map[spec.VenueID]spec.MarginRule, len(h.realms))
	for _, r := range h.realms {
		marginRules[r.VenueID] = lookupMarginRule(h.cfg.AssetSpecProvider, r.VenueID)
	}
	rcfg := runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: h.reg, Interner: h.interner,
		DefaultRealm: h.primary, DefaultSleeveID: h.doc.Legs[0].SleeveID,
		InstrumentRealms:  groupInstrumentRealms(h.doc),
		ReportingCurrency: h.doc.ReportingCurrency, BarInterval: h.doc.BarInterval,
		AssetSpecProvider: h.cfg.AssetSpecProvider, MarginRules: marginRules,
	}
	st, err := runtime.NewRuntimeState(rcfg, h.cfg.StrategyFactory())
	if err != nil {
		return err
	}
	if !a.fresh {
		if err := h.restoreExistingGroupState(st, a.snap); err != nil {
			return err
		}
	}
	h.state = st
	if err := h.replayGroupStep1(a.snap, a.recs); err != nil {
		return err
	}
	return h.initGroupBookkeeping(a.snap, a.recs, a.nowUs)
}

func (h *groupHost) restoreExistingGroupState(st *runtime.RuntimeState, snap RealmSnapshot) error {
	stSnap := stateSnapshotFromRealmSnapshot(snap)
	if len(stSnap.StrategySnapshot) == 0 && snap.SnapshotWALSeq == 0 {
		if cur, err := st.Snapshot(); err == nil {
			stSnap.StrategySnapshot = cur.StrategySnapshot
		}
	}
	if err := st.Restore(stSnap); err != nil {
		return err
	}
	RestoreInternerFromEntries(h.interner, snap.InternedInstruments)
	return nil
}

func (h *groupHost) replayGroupStep1(snap RealmSnapshot, recs []WALRecord) error {
	coord, err := unmarshalCoordinatorRaw(snap.Coordinator, h.doc.HedgeGroupID)
	if err != nil {
		return err
	}
	lastCoordIdx := findLastCoordRecordIdx(recs)
	if lastCoordIdx < 0 {
		h.seedPrevSpotQtyFromState()
	}
	for i, rec := range recs {
		if rec.IngestSeq > h.ingestSeq {
			h.ingestSeq = rec.IngestSeq
		}
		if rec.Kind == WALKindCoord {
			if err := h.applyGroupCoordWALRecord(rec, &coord, i == lastCoordIdx); err != nil {
				return err
			}
			continue
		}
		if err := h.replaySingleWALRecord(rec, i > lastCoordIdx); err != nil {
			return err
		}
	}
	h.coord = coord
	if raw, err := marshalCoordinatorRaw(h.coord); err == nil {
		h.lastCoordBytes = string(raw)
	}
	return nil
}

func findLastCoordRecordIdx(recs []WALRecord) int {
	last := -1
	for i, rec := range recs {
		if rec.Kind == WALKindCoord {
			last = i
		}
	}
	return last
}

func (h *groupHost) replaySingleWALRecord(rec WALRecord, postCoord bool) error {
	f, isFact, err := DecodeWALRecordToFact(rec, h.interner)
	if err != nil || !isFact {
		return err
	}
	if _, err := runtime.Step(h.state, f); err != nil {
		return err
	}
	if postCoord {
		h.observeFactSideEffects(f)
	}
	return nil
}

func (h *groupHost) initGroupBookkeeping(snap RealmSnapshot, recs []WALRecord, nowUs int64) error {
	h.nonces = maxGroupSeqFromSnapshot(snap)
	for _, r := range h.realms {
		if err := h.initOneMemberWatchdog(r, recs); err != nil {
			return err
		}
	}
	h.lastReconcile = restoreLastReconciledLedgerUs(snap, h.state)
	h.lastCompactUs = nowUs
	h.startAvailUs = snap.LastAvailUs
	return nil
}

func (h *groupHost) initOneMemberWatchdog(r spec.Realm, recs []WALRecord) error {
	if n := maxNonceFromWAL(recs, r.VenueID, h.nonces[r.VenueID]); n > h.nonces[r.VenueID] {
		h.nonces[r.VenueID] = n
	}
	venue, err := h.reg.Venue(r.VenueID)
	if err != nil {
		return err
	}
	var maxLoss *MoneyLimit
	for _, leg := range legsByRealm(h.doc)[r] {
		if leg.MaxDailyLoss.Amount.Sign() <= 0 {
			continue
		}
		ml := leg.MaxDailyLoss
		if maxLoss == nil || isStricterMoneyLimit(ml, *maxLoss, h.state.LastFX(), h.nowFn()) {
			maxLoss = &ml
		}
	}
	wd, err := NewWatchdog(venue, maxLoss)
	if err != nil {
		return err
	}
	h.watchdogs[r] = wd
	if h.cfg.SelectsByFilings && h.receipt != nil {
		h.metaCaches[r] = NewSessionMetaCache(h.ports[r].Exec, h.reg, h.interner, h.receipt.Payload.CostModel.JudgedTemplateFloors)
	}
	return nil
}

type groupSnapLoadReq struct {
	groupDir   string
	strategyID string
	groupID    string
	strat      runtime.Strategy
	nowUs      int64
}

func loadOrCreateFreshGroupSnap(r groupSnapLoadReq) (RealmSnapshot, bool, error) {
	snapPath := RealmSnapshotPath(r.groupDir)
	if _, err := os.Lstat(snapPath); errors.Is(err, os.ErrNotExist) {
		var stratSnap []byte
		if r.strat != nil {
			b, err := r.strat.Snapshot()
			if err != nil {
				return RealmSnapshot{}, false, err
			}
			stratSnap = b
		}
		coordRaw, err := marshalCoordinatorRaw(CoordinatorSnapshot{HedgeGroupID: r.groupID, State: CoordIdle})
		if err != nil {
			return RealmSnapshot{}, false, err
		}
		return RealmSnapshot{
			SavedAtUtcUs: r.nowUs, StrategyID: r.strategyID, SnapshotWALSeq: 0,
			StrategySnapshot: stratSnap, Accounts: make(map[spec.Realm]ledger.GLSnapshot), Coordinator: coordRaw,
		}, true, nil
	} else if err != nil {
		return RealmSnapshot{}, false, err
	}
	snap, err := LoadAndVerifySnapshot(snapPath)
	return snap, false, err
}

func (h *groupHost) observeFactSideEffects(f timeline.Fact) {
	switch f.Kind {
	case timeline.FactLiquidationOrADL:
		h.observeLiquidationFact(f)
	case timeline.FactRiskControlEvent:
		h.observeExternalCashflowFact(f)
	case timeline.FactOrderFill:
		h.observeFillDustFact(f)
	}
}

func (h *groupHost) observeLiquidationFact(f timeline.Fact) {
	id, ok := h.interner.InstrumentByKey(f.InstrumentKey)
	if !ok {
		return
	}
	for _, leg := range h.doc.Legs {
		if leg.InstrumentID == id {
			h.pendingLiqU[h.underlyingForLeg(leg)] = "liquidation_or_adl"
		}
	}
}

func (h *groupHost) observeExternalCashflowFact(f timeline.Fact) {
	meta, _ := f.ControlMeta()
	if meta.ReasonCode != "external_cashflow" {
		return
	}
	var p runtime.CashFlowEventPayload
	if err := json.Unmarshal(meta.RawJSON, &p); err != nil {
		return
	}
	fx := NewFXLookup(h.state.LastFX(), f.TS.SourceAvailable)
	if deltaRep, err := ConvertViaFX(p.Delta, p.Asset, h.doc.ReportingCurrency, fx); err == nil {
		h.coord.GroupDailyBaseline.NetExternalCashFlowToday, _ = h.coord.GroupDailyBaseline.NetExternalCashFlowToday.Add(deltaRep)
	}
}

func (h *groupHost) observeFillDustFact(f timeline.Fact) {
	meta, _ := f.ControlMeta()
	id, ok := h.interner.InstrumentByKey(f.InstrumentKey)
	if !ok {
		return
	}
	byU, _ := groupUnderlyings(h.doc, h.reg)
	for _, leg := range h.doc.Legs {
		if leg.InstrumentID == id && leg.Realm.String() == meta.RealmKey {
			h.recordSpotBaseFeeDust(spotDustFillArgs{
				leg: leg, filledQty: meta.Qty, fee: meta.Fee, feeAsset: spec.AssetID(meta.FeeAsset), nowUs: f.TS.SourceAvailable,
			})
			u := h.underlyingForLeg(leg)
			h.syncSpotDustAfterPositionChange(u, byU[u])
		}
	}
}

func (h *groupHost) seedPrevSpotQtyFromState() {
	byU, keys := groupUnderlyings(h.doc, h.reg)
	for _, u := range keys {
		var absSpot fixed.Int128
		for _, leg := range byU[u] {
			if leg.InstrumentID.MarketType != spec.MarketSpot {
				continue
			}
			absQ, _ := h.legNetQty(leg).Abs()
			absSpot, _ = absSpot.Add(absQ)
		}
		h.prevSpotQty[u] = absSpot
	}
}

func isStricterMoneyLimit(cand, cur MoneyLimit, fxMap map[string]runtime.FXSnapshot, nowUs int64) bool {
	if cand.Asset == cur.Asset {
		return cand.Amount.Cmp(cur.Amount) < 0
	}
	fx := NewFXLookup(fxMap, nowUs)
	cConv, err1 := ConvertViaFX(cand.Amount, cand.Asset, cur.Asset, fx)
	if err1 != nil {
		return false
	}
	return cConv.Cmp(cur.Amount) < 0
}

func (h *groupHost) commitAndStepControlFact(f timeline.Fact, walKind string, stateAfter spec.OrderState) error {
	h.ingestSeq++
	f.TS.IngestSeq = h.ingestSeq
	if err := prevalidateStateFact(h.state, f); err != nil {
		return err
	}
	rec, err := EncodeFactWALRecord(f, WALTransition{Kind: walKind, After: stateAfter}, h.interner)
	if err != nil {
		return err
	}
	if _, err := h.wal.AppendAndSync(rec); err != nil {
		return err
	}
	if _, err := runtime.Step(h.state, f); err != nil {
		return err
	}
	h.observeFactSideEffects(f)
	return nil
}

func (h *groupHost) newStep2CtxForRealm(r spec.Realm) *Step2Context {
	return &Step2Context{
		Realm: r, State: h.state, WAL: h.wal, Interner: h.interner, Registry: h.reg,
		Exec: h.ports[r].Exec, AlertSink: h.cfg.AlertSink, Universe: legIDs(legsByRealm(h.doc)[r]),
		CashTolerance: h.cfg.CashTolerance, LastReconciledLedgerUs: h.lastReconcile,
		PollTimeout: h.cfg.PollTimeout, ClockOffsetUs: h.cfg.ClockOffsetUs,
		PositionRules: h.cfg.PositionRiskRules, NowFn: h.nowFn, OnLedgerFact: h.observeFactSideEffects,
	}
}

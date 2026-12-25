package execution

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type replayHostDeps struct {
	realm    spec.Realm
	reg      *spec.Registry
	interner spec.MutableInterner
	fac      func() runtime.Strategy
}

func initReplaySleeveHost(snap RealmSnapshot, entry SleeveConfigEntry, deps replayHostDeps) (*SleeveHost, error) {
	if deps.fac == nil {
		return nil, UsageError(fmt.Sprintf("missing strategy factory for sleeve %q", entry.SleeveID))
	}
	_, hasSnap := snap.Sleeves[entry.SleeveID]
	rcfg := runtime.RunConfig{
		Mode:              runtime.RunModeOnline,
		Registry:          deps.reg,
		Interner:          deps.interner,
		DefaultRealm:      deps.realm,
		DefaultSleeveID:   entry.SleeveID,
		ReportingCurrency: entry.ReportingCurrency,
		BarInterval:       entry.BarInterval,
	}
	if !hasSnap && entry.AllocatedCapital.Amount.Sign() > 0 {
		rcfg.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{
			deps.realm: {entry.AllocatedCapital.Asset: entry.AllocatedCapital.Amount},
		}
	}
	st, err := runtime.NewRuntimeState(rcfg, deps.fac())
	if err != nil {
		return nil, err
	}
	if hasSnap {
		if err := restoreSleeveSnapshot(st, snap, entry.SleeveID); err != nil {
			return nil, err
		}
	}
	boards := parseBoardMap(entry.Boards)
	return &SleeveHost{
		SleeveID: entry.SleeveID, StrategyID: entry.StrategyID, State: st,
		Universe: entry.Universe, Boards: boards,
		AllocatedCapital: entry.AllocatedCapital, MaxOrderNotional: entry.MaxOrderNotional,
		MaxDailyLoss: entry.MaxDailyLoss, MaxSlippageBps: entry.MaxSlippageBps,
	}, nil
}

func restoreSleeveSnapshot(st *runtime.RuntimeState, snap RealmSnapshot, sleeveID string) error {
	ss, ok := snap.Sleeves[sleeveID]
	if !ok {
		return nil
	}
	stSnap := ss.RuntimeState
	if len(stSnap.StrategySnapshot) == 0 && snap.SnapshotWALSeq == 0 {
		if curSnap, err := st.Snapshot(); err == nil {
			stSnap.StrategySnapshot = curSnap.StrategySnapshot
		}
	}
	return st.Restore(stSnap)
}

func replayMultiSleeveRecord(host *MultiSleeveHost, rec WALRecord) error {
	f, isFact, err := DecodeWALRecordToFact(rec, host.Interner)
	if err != nil || !isFact {
		return err
	}
	meta, _ := f.ControlMeta()
	if meta.SleeveID != "" {
		if sl, ok := host.Sleeves[meta.SleeveID]; ok {
			return host.stepFactIntoSleeve(sl, f)
		}
	}
	return host.stepFactIntoAccount(f)
}

func snapshotMultiSleeveResult(host *MultiSleeveHost, finalSeq uint64) (MultiSleeveReplayResult, error) {
	physSnap, err := host.PhysicalGL.Snapshot()
	if err != nil {
		return MultiSleeveReplayResult{}, err
	}
	sleeveStates := make(map[string]runtime.StateSnapshot, len(host.Sleeves))
	var combined runtime.Hash32
	for _, sid := range host.SortedSleeveIDs() {
		ss, err := host.Sleeves[sid].State.Snapshot()
		if err != nil {
			return MultiSleeveReplayResult{}, err
		}
		sleeveStates[sid] = ss
		for i := range combined {
			combined[i] ^= ss.RollingHash[i]
		}
	}
	return MultiSleeveReplayResult{
		PhysicalGL: physSnap, SleeveStates: sleeveStates,
		FinalWALSeq: finalSeq, RollingHash: combined,
	}, nil
}

type fillReq struct {
	wo        runtime.WorkingOrderView
	f         timeline.Fact
	episodeID uint64
}

func (h *MultiSleeveHost) mirrorFillToPhysicalGL(sl *SleeveHost, req fillReq) error {
	wo, f := req.wo, req.f
	meta, _ := f.ControlMeta()
	markPx := meta.Price
	if m, ok := sl.State.LastMarks()[wo.InstrumentID]; ok && m.Price.Sign() > 0 {
		markPx = m.Price
	}
	_, err := h.PhysicalGL.ApplyFill(ledger.FillPosting{
		AvailUs:                f.TS.SourceAvailable,
		SleeveID:               sl.SleeveID,
		InstrumentID:           wo.InstrumentID,
		Side:                   wo.Side,
		Qty:                    meta.Qty,
		Price:                  meta.Price,
		MarkPrice:              markPx,
		Fee:                    meta.Fee,
		Tax:                    meta.Tax,
		FeeAsset:               spec.AssetID(meta.FeeAsset),
		EpisodeID:              req.episodeID,
		LocateID:               wo.LocateID,
		PostFillIsolatedLocked: optInt128(meta.HasPostFillIsolatedLocked, meta.PostFillIsolatedLocked),
		Correlation:            spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: sl.SleeveID, ClientOrderID: wo.ClientOrderID, VenueOrderID: wo.VenueOrderID, VenueFillID: meta.VenueFillID},
	})
	return err
}

func optInt128(ok bool, v fixed.Int128) *fixed.Int128 {
	if !ok {
		return nil
	}
	cp := v
	return &cp
}

func (h *MultiSleeveHost) applyMultiSleeveBootstrap(f timeline.Fact, meta timeline.ControlMeta) error {
	if _, seen := h.AppliedEventIDs[meta.VenueEventID]; seen {
		return nil
	}
	var req ledger.BootstrapRequest
	if err := json.Unmarshal(meta.RawJSON, &req); err != nil {
		return err
	}
	if _, err := h.PhysicalGL.ApplyBootstrap(req); err != nil {
		return err
	}
	for _, sid := range h.SortedSleeveIDs() {
		sl := h.Sleeves[sid]
		subReq := ledger.BootstrapRequest{
			AvailUs:         req.AvailUs,
			DefaultSleeveID: sid,
			SettledBalances: maps.Clone(req.SleeveAllocations[sid]),
			Correlation:     spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: sid},
		}
		if subReq.SettledBalances == nil {
			subReq.SettledBalances = make(map[spec.AssetID]fixed.Int128)
		}
		subFact, err := buildBootstrapLedgerFact(subReq, f.TS.SourceAvailable, meta.VenueEventID+":"+sid)
		if err != nil {
			return err
		}
		if _, err := runtime.Step(sl.State, subFact); err != nil {
			return err
		}
	}
	h.recordAppliedEvent(meta.VenueEventID, f.TS.SourceAvailable)
	return nil
}

func (h *MultiSleeveHost) recordAppliedEvent(evID string, tsUs int64) {
	if evID == "" {
		return
	}
	if tsUs <= 0 {
		tsUs = 1
	}
	h.AppliedEventIDs[evID] = tsUs
}

func (h *MultiSleeveHost) applyAccountLedgerFact(f timeline.Fact, meta timeline.ControlMeta) error {
	if meta.VenueEventID != "" {
		if _, seen := h.AppliedEventIDs[meta.VenueEventID]; seen {
			return nil
		}
	}
	var err error
	switch meta.ReasonCode {
	case "external_cashflow":
		err = h.applyExternalCashflowToSystem(f, meta)
	case "settlement_matured":
		err = h.applySettlementMaturedMultiSleeve(f, meta)
	case "borrow_fee_settled":
		err = h.applyBorrowFeeMultiSleeve(f, meta)
	case "interest_settled":
		err = h.applyInterestMultiSleeve(f, meta)
	default:
		return UsageError(fmt.Sprintf("unsupported multi-sleeve ledger event %q", meta.ReasonCode))
	}
	if err != nil {
		return err
	}
	h.recordAppliedEvent(meta.VenueEventID, f.TS.SourceAvailable)
	return nil
}

func (h *MultiSleeveHost) applyExternalCashflowToSystem(f timeline.Fact, meta timeline.ControlMeta) error {
	var p runtime.CashFlowEventPayload
	if len(meta.RawJSON) > 0 {
		if err := json.Unmarshal(meta.RawJSON, &p); err != nil {
			return err
		}
	}
	_, err := h.PhysicalGL.ApplyExternalCashFlow(ledger.CashFlowPosting{
		AvailUs:     f.TS.SourceAvailable,
		SleeveID:    SystemSleeveID,
		Asset:       p.Asset,
		Delta:       p.Delta,
		ReasonCode:  "external_cashflow",
		Correlation: spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: SystemSleeveID, JournalEntryID: meta.VenueEventID},
	})
	return err
}

func (h *MultiSleeveHost) applySettlementMaturedMultiSleeve(f timeline.Fact, meta timeline.ControlMeta) error {
	var p runtime.SettlementMaturedPayload
	if err := json.Unmarshal(meta.RawJSON, &p); err != nil {
		return err
	}
	snap, err := h.PhysicalGL.Snapshot()
	if err != nil {
		return err
	}
	allocs, sysAmt := allocateSettlementFIFO(snap.PendingSettlements, p.Asset, p.Amount, f.TS.SourceAvailable)
	for _, sid := range h.SortedSleeveIDs() {
		amt := allocs[sid]
		if amt.Sign() <= 0 {
			continue
		}
		if _, err := h.PhysicalGL.ApplySettlement(ledger.SettlementRequest{
			AvailUs: f.TS.SourceAvailable, SleeveID: sid, Asset: p.Asset, SettledOverride: &amt,
			Correlation: spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: sid, JournalEntryID: meta.VenueEventID},
		}); err != nil {
			return err
		}
		if err := h.stepSleeveSettlementFact(h.Sleeves[sid], f, runtime.SettlementMaturedPayload{
			SleeveID: sid, Asset: p.Asset, Amount: amt,
		}, meta.VenueEventID); err != nil {
			return err
		}
	}
	if sysAmt.Sign() > 0 {
		if _, err := h.PhysicalGL.ApplySettlement(ledger.SettlementRequest{
			AvailUs: f.TS.SourceAvailable, SleeveID: SystemSleeveID, Asset: p.Asset, SettledOverride: &sysAmt,
			Correlation: spec.CorrelationEnvelope{Realm: h.Realm, SleeveID: SystemSleeveID, JournalEntryID: meta.VenueEventID},
		}); err != nil {
			return err
		}
	}
	return nil
}

func allocateSettlementFIFO(pending []ledger.PendingSettlement, asset spec.AssetID, total fixed.Int128, nowUs int64) (map[string]fixed.Int128, fixed.Int128) {
	out := make(map[string]fixed.Int128)
	rem := total
	for _, ps := range pending {
		if rem.Sign() <= 0 {
			break
		}
		if ps.Asset != asset || ps.MaturityAvailUs > nowUs || ps.RemainingAmount.Sign() <= 0 {
			continue
		}
		take := ps.RemainingAmount
		if rem.Cmp(take) < 0 {
			take = rem
		}
		if ps.SleeveID == "" || ps.SleeveID == SystemSleeveID {
			rem, _ = rem.Sub(take)
			continue
		}
		out[ps.SleeveID], _ = out[ps.SleeveID].Add(take)
		rem, _ = rem.Sub(take)
	}
	return out, rem
}

func (h *MultiSleeveHost) stepSleeveSettlementFact(sl *SleeveHost, f timeline.Fact, p runtime.SettlementMaturedPayload, evID string) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	sf := timeline.NewControlFact(f.TS, timeline.FactRiskControlEvent, 0, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceReconcile, ReasonCode: "settlement_matured",
		RealmKey: h.Realm.String(), SleeveID: sl.SleeveID, VenueEventID: evID + ":" + sl.SleeveID, RawJSON: raw,
	})
	_, err = runtime.Step(sl.State, sf)
	return err
}

package execution

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func ReplayMultiRealmForensic(dir string, cfg MultiRealmReplayConfig) (MultiRealmReplayResult, error) {
	if dir == "" {
		return MultiRealmReplayResult{}, UsageError("hedge group directory required")
	}
	if cfg.StrategyFactory == nil {
		return MultiRealmReplayResult{}, UsageError("StrategyFactory required for ReplayMultiRealmForensic")
	}
	snapPath := cfg.BaseSnapshotPath
	if snapPath == "" {
		snapPath = RealmSnapshotPath(dir)
	}
	snap, err := LoadAndVerifySnapshot(snapPath)
	if err != nil {
		return MultiRealmReplayResult{}, err
	}
	rcfg, groupID, err := buildGroupReplayRunConfig(snap, cfg)
	if err != nil {
		return MultiRealmReplayResult{}, err
	}
	return replayGroupFromSnap(groupReplayArgs{
		dir: dir, snap: snap, rcfg: rcfg, groupID: groupID, fac: cfg.StrategyFactory,
	})
}

func buildGroupReplayRunConfig(snap RealmSnapshot, cfg MultiRealmReplayConfig) (runtime.RunConfig, string, error) {
	interner := spec.NewMutableInternerFrom(nil)
	RestoreInternerFromEntries(interner, snap.InternedInstruments)
	rcfg := runtime.RunConfig{
		Mode: runtime.RunModeForensicReplay, Registry: cfg.Registry, Interner: interner,
		DefaultSleeveID: "DEFAULT", AssetSpecProvider: cfg.AssetSpecProvider,
		MarginRules: make(map[spec.VenueID]spec.MarginRule),
	}
	if cfg.HedgeGroupPath != "" {
		doc, err := ParseHedgeGroupConfig(cfg.HedgeGroupPath, "")
		if err != nil {
			return runtime.RunConfig{}, "", err
		}
		realms := groupSortedRealms(doc)
		rcfg.DefaultRealm = realms[0]
		rcfg.DefaultSleeveID = doc.Legs[0].SleeveID
		rcfg.InstrumentRealms = groupInstrumentRealms(doc)
		rcfg.ReportingCurrency = doc.ReportingCurrency
		rcfg.BarInterval = doc.BarInterval
		for _, r := range realms {
			rcfg.MarginRules[r.VenueID] = lookupMarginRule(cfg.AssetSpecProvider, r.VenueID)
		}
		return rcfg, doc.HedgeGroupID, nil
	}
	for _, r := range sortedRealmsFromSnapshot(snap) {
		if rcfg.DefaultRealm == (spec.Realm{}) {
			rcfg.DefaultRealm = r
		}
		rcfg.MarginRules[r.VenueID] = lookupMarginRule(cfg.AssetSpecProvider, r.VenueID)
	}
	populateReplayFromAccounts(snap, &rcfg)
	return rcfg, "", nil
}

func populateReplayFromAccounts(snap RealmSnapshot, rcfg *runtime.RunConfig) {
	instRealms := make(map[spec.InstrumentID]spec.Realm)
	for r, gl := range snap.Accounts {
		for k := range gl.Balances {
			assignSleeveIfDefault(rcfg, k.SleeveID)
			assignInstRealm(instRealms, k.InstrumentID, r)
		}
	}
	for _, wo := range snap.WorkingOrders {
		assignInstRealm(instRealms, wo.InstrumentID, wo.Realm)
		assignSleeveIfDefault(rcfg, wo.SleeveID)
	}
	if len(instRealms) > 0 {
		rcfg.InstrumentRealms = instRealms
	}
}

func assignSleeveIfDefault(rcfg *runtime.RunConfig, sid string) {
	if sid != "" && sid != SystemSleeveID && rcfg.DefaultSleeveID == "DEFAULT" {
		rcfg.DefaultSleeveID = sid
	}
}

func assignInstRealm(m map[spec.InstrumentID]spec.Realm, id spec.InstrumentID, r spec.Realm) {
	if !id.IsZero() && r != (spec.Realm{}) {
		m[id] = r
	}
}

func sortedRealmsFromSnapshot(snap RealmSnapshot) []spec.Realm {
	seen := make(map[spec.Realm]bool, len(snap.Accounts))
	var out []spec.Realm
	for r := range snap.Accounts {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for r := range snap.DailyBaselines {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b spec.Realm) int { return strings.Compare(a.String(), b.String()) })
	return out
}

type groupReplayArgs struct {
	dir     string
	snap    RealmSnapshot
	rcfg    runtime.RunConfig
	groupID string
	fac     func() runtime.Strategy
}

func replayGroupFromSnap(a groupReplayArgs) (MultiRealmReplayResult, error) {
	st, err := runtime.NewRuntimeState(a.rcfg, a.fac())
	if err != nil {
		return MultiRealmReplayResult{}, err
	}
	if err := st.Restore(stateSnapshotFromRealmSnapshot(a.snap)); err != nil {
		return MultiRealmReplayResult{}, err
	}
	coord, err := unmarshalCoordinatorRaw(a.snap.Coordinator, a.groupID)
	if err != nil {
		return MultiRealmReplayResult{}, err
	}
	recs, err := readWALRecordsAfterWithPrefix(a.dir, "group", HedgeGroupWALPath(a.dir), a.snap.SnapshotWALSeq)
	if err != nil {
		return MultiRealmReplayResult{}, err
	}
	finalSeq, err := applyReplayGroupRecords(replayRecArgs{
		st: st, mut: a.rcfg.Interner.(spec.MutableInterner), coord: &coord, baseSeq: a.snap.SnapshotWALSeq, recs: recs,
	})
	if err != nil {
		return MultiRealmReplayResult{}, err
	}
	stSnap, err := st.Snapshot()
	if err != nil {
		return MultiRealmReplayResult{}, err
	}
	return MultiRealmReplayResult{
		State: stSnap, CoordinatorState: coord, FinalWALSeq: finalSeq, RollingHash: stSnap.RollingHash,
	}, nil
}

type replayRecArgs struct {
	st      *runtime.RuntimeState
	mut     spec.MutableInterner
	coord   *CoordinatorSnapshot
	baseSeq uint64
	recs    []WALRecord
}

func applyReplayGroupRecords(a replayRecArgs) (uint64, error) {
	finalSeq := a.baseSeq
	for _, rec := range a.recs {
		finalSeq = rec.WALSeq
		if rec.Kind == WALKindCoord {
			*a.coord = CoordinatorSnapshot{}
			if err := json.Unmarshal(rec.PayloadJSON, a.coord); err != nil {
				return 0, err
			}
			ensureCoordinatorMaps(a.coord)
			continue
		}
		f, isFact, err := DecodeWALRecordToFact(rec, a.mut)
		if err != nil {
			return 0, err
		}
		if isFact {
			if _, err := runtime.Step(a.st, f); err != nil {
				return 0, err
			}
		}
	}
	return finalSeq, nil
}

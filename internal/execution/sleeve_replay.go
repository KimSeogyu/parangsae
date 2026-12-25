package execution

import (
	"maps"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

func ReplayMultiSleeveForensic(dir string, cfg MultiSleeveReplayConfig) (MultiSleeveReplayResult, error) {
	snapPath := cfg.BaseSnapshotPath
	if snapPath == "" {
		snapPath = RealmSnapshotPath(dir)
	}
	snap, err := LoadAndVerifySnapshot(snapPath)
	if err != nil {
		return MultiSleeveReplayResult{}, err
	}
	doc, err := ParseSleevesConfig(cfg.SleevesConfigPath, spec.Realm{})
	if err != nil {
		return MultiSleeveReplayResult{}, err
	}
	host, err := buildReplayMultiSleeveHost(snap, doc, cfg)
	if err != nil {
		return MultiSleeveReplayResult{}, err
	}
	recs, err := readWALRecordsAfter(dir, snap.SnapshotWALSeq)
	if err != nil {
		return MultiSleeveReplayResult{}, err
	}
	finalSeq := snap.SnapshotWALSeq
	for _, rec := range recs {
		if rec.Kind == WALKindSleeveQueue {
			if err := host.Queue.ReplayRecord(rec); err != nil {
				return MultiSleeveReplayResult{}, err
			}
			finalSeq = rec.WALSeq
			continue
		}
		if err := replayMultiSleeveRecord(host, rec); err != nil {
			return MultiSleeveReplayResult{}, err
		}
		finalSeq = rec.WALSeq
	}
	return snapshotMultiSleeveResult(host, finalSeq)
}

func buildReplayMultiSleeveHost(snap RealmSnapshot, doc SleevesConfigDoc, cfg MultiSleeveReplayConfig) (*MultiSleeveHost, error) {
	interner := spec.NewMutableInternerFrom(nil)
	RestoreInternerFromEntries(interner, snap.InternedInstruments)
	host, err := NewMultiSleeveHost(doc.Realm, cfg.Registry, interner, nil)
	if err != nil {
		return nil, err
	}
	if glSnap, ok := snap.Accounts[doc.Realm]; ok && len(snap.Accounts) > 0 {
		if err := host.PhysicalGL.Restore(glSnap); err != nil {
			return nil, err
		}
	}
	if ids := snap.AppliedLedgerEventIDs[doc.Realm]; ids != nil {
		host.AppliedEventIDs = maps.Clone(ids)
	}
	host.Queue = NewPendingDispatchQueue()
	host.Queue.items = append(host.Queue.items, snap.PendingDispatchQueue...)
	for _, entry := range doc.Sleeves {
		fac := cfg.StrategyFactories[entry.SleeveID]
		if fac == nil {
			fac = cfg.StrategyFactories[entry.StrategyID]
		}
		sl, err := initReplaySleeveHost(snap, entry, replayHostDeps{
			realm: doc.Realm, reg: cfg.Registry, interner: interner, fac: fac,
		})
		if err != nil {
			return nil, err
		}
		host.Sleeves[entry.SleeveID] = sl
	}
	return host, nil
}

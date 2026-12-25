package execution

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func loadOrInitRealmWAL(realmDir string, snap RealmSnapshot, expectedHdr WALHeader) (*FramedLog, []WALRecord, error) {
	walDir := RealmWALDir(realmDir)
	activePath := RealmActiveWALPath(realmDir)
	segs, err := ListRotatedSegments(walDir, "realm")
	if err != nil {
		return nil, nil, err
	}
	_, statErr := os.Lstat(activePath)
	if errors.Is(statErr, os.ErrNotExist) {
		return recoverMissingActiveWAL(activePath, segs, snap, expectedHdr)
	}
	if statErr != nil {
		return nil, nil, statErr
	}
	wal, activeRecs, err := OpenFramedLog(activePath)
	if err != nil {
		return nil, nil, err
	}
	if wal.BaseSeq() > snap.SnapshotWALSeq {
		_ = wal.Close()
		return nil, nil, UsageError(fmt.Sprintf("WAL base_seq %d > snapshot_wal_seq %d", wal.BaseSeq(), snap.SnapshotWALSeq))
	}
	if err := checkHeaderRealmMatch(wal.Header(), expectedHdr); err != nil {
		_ = wal.Close()
		return nil, nil, err
	}
	recs, err := collectReplayRecords(segs, activeRecs, snap.SnapshotWALSeq, wal.BaseSeq())
	if err != nil {
		_ = wal.Close()
		return nil, nil, err
	}
	return wal, recs, nil
}

func recoverMissingActiveWAL(activePath string, segs []RotatedSegment, snap RealmSnapshot, expectedHdr WALHeader) (*FramedLog, []WALRecord, error) {
	if len(segs) == 0 {
		return nil, nil, UsageError("missing active WAL and no rotated segments")
	}
	lastSeg := segs[len(segs)-1]
	segHdr, segRecs, err := ReadFramedLogReadOnly(lastSeg.Path)
	if err != nil {
		return nil, nil, err
	}
	if err := checkHeaderRealmMatch(segHdr, expectedHdr); err != nil {
		return nil, nil, err
	}
	tipSeq := segHdr.BaseSeq
	if len(segRecs) > 0 {
		tipSeq = segRecs[len(segRecs)-1].WALSeq
	}
	if tipSeq != snap.SnapshotWALSeq {
		return nil, nil, UsageError(fmt.Sprintf("missing active WAL: rotated tip %d != snapshot_wal_seq %d", tipSeq, snap.SnapshotWALSeq))
	}
	expectedHdr.BaseSeq = snap.SnapshotWALSeq
	wal, err := CreateFramedLog(activePath, expectedHdr)
	if err != nil {
		return nil, nil, err
	}
	return wal, nil, nil
}

func collectReplayRecords(segs []RotatedSegment, activeRecs []WALRecord, snapSeq, activeBase uint64) ([]WALRecord, error) {
	var out []WALRecord
	if snapSeq < activeBase {
		for _, seg := range segs {
			_, segRecs, err := ReadFramedLogReadOnly(seg.Path)
			if err != nil {
				return nil, err
			}
			out = appendRecordsAfter(out, segRecs, snapSeq)
		}
	}
	return appendRecordsAfter(out, activeRecs, snapSeq), nil
}

func appendRecordsAfter(out, recs []WALRecord, afterSeq uint64) []WALRecord {
	for _, r := range recs {
		if r.WALSeq > afterSeq {
			out = append(out, r)
		}
	}
	return out
}

func checkHeaderRealmMatch(got, want WALHeader) error {
	if got.Magic == walMagicGroup || want.Magic == walMagicGroup {
		if got.Magic != want.Magic || got.Env != want.Env || got.HedgeGroupID != want.HedgeGroupID {
			return UsageError(fmt.Sprintf("group WAL %s/%s mismatch expected %s/%s",
				got.Env, got.HedgeGroupID, want.Env, want.HedgeGroupID))
		}
		return nil
	}
	if got.Env != want.Env || got.Venue != want.Venue || got.Account != want.Account {
		return UsageError(fmt.Sprintf("WAL realm %s/%s/%s mismatch expected %s/%s/%s",
			got.Env, got.Venue, got.Account, want.Env, want.Venue, want.Account))
	}
	return nil
}

func validateIdentityMatch(snap RealmSnapshot, hdr WALHeader, want WALHeader) error {
	if len(want.Sleeves) > 0 {
		return validateMultiSleeveIdentity(snap, hdr, want.Sleeves)
	}
	if snap.StrategyID == want.StrategyID &&
		snap.CanonicalSpecSHA256 == want.CanonicalSpecSHA256 &&
		snap.StrategyCodeSHA256 == want.StrategyCodeSHA256 &&
		hdr.StrategyID == want.StrategyID &&
		hdr.CanonicalSpecSHA256 == want.CanonicalSpecSHA256 &&
		hdr.StrategyCodeSHA256 == want.StrategyCodeSHA256 {
		return nil
	}
	if isSnapshotFlat(snap) {
		return nil
	}
	return UsageError("strategy/spec/code version mismatch on non-flat realm")
}

func validateMultiSleeveIdentity(snap RealmSnapshot, hdr WALHeader, want map[string]WALSleeveHeader) error {
	matched := len(snap.Sleeves) == len(want) && len(hdr.Sleeves) == len(want)
	if matched {
		for sid, w := range want {
			ss, ok1 := snap.Sleeves[sid]
			hs, ok2 := hdr.Sleeves[sid]
			if !ok1 || !ok2 || ss.StrategyID != w.StrategyID || ss.CanonicalSpecSHA256 != w.CanonicalSpecSHA256 ||
				ss.StrategyCodeSHA256 != w.StrategyCodeSHA256 || hs != w {
				matched = false
				break
			}
		}
	}
	if matched || isSnapshotFlat(snap) {
		return nil
	}
	return UsageError("multi-sleeve strategy/spec/code mismatch on non-flat realm")
}

func isSnapshotFlat(snap RealmSnapshot) bool {
	if len(snap.WorkingOrders) > 0 {
		return false
	}
	for _, gl := range snap.Accounts {
		for k, v := range gl.Balances {
			if (k.Bucket == ledger.BucketPositionInventory || k.Bucket == ledger.BucketShortInventory) && !v.IsZero() {
				return false
			}
		}
	}
	for _, sl := range snap.Sleeves {
		if len(sl.RuntimeState.WorkingOrders) > 0 {
			return false
		}
	}
	return true
}

func stateSnapshotFromRealmSnapshot(snap RealmSnapshot) runtime.StateSnapshot {
	return runtime.StateSnapshot{
		InternedInstruments:         slices.Clone(snap.InternedInstruments),
		Accounts:                    maps.Clone(snap.Accounts),
		WorkingOrders:               maps.Clone(snap.WorkingOrders),
		RecentlyTerminalOrders:      maps.Clone(snap.RecentlyTerminalOrders),
		AppliedFillIDs:              maps.Clone(snap.AppliedFillIDs),
		AppliedLedgerEventIDs:       maps.Clone(snap.AppliedLedgerEventIDs),
		LedgerPruneWatermarkUs:      maps.Clone(snap.LedgerPruneWatermarkUs),
		DailyBaselines:              maps.Clone(snap.DailyBaselines),
		DecisionSeq:                 snap.DecisionSeq,
		ExternalOrderSeq:            snap.ExternalOrderSeq,
		LastIngestSeq:               snap.LastIngestSeq,
		LastAvailUs:                 snap.LastAvailUs,
		LastFactAvailUsByInstrument: maps.Clone(snap.LastFactAvailUsByInstrument),
		LastCausalHorizonUs:         maps.Clone(snap.LastCausalHorizonUs),
		LastMarks:                   maps.Clone(snap.LastMarks),
		LastFX:                      maps.Clone(snap.LastFX),
		StrategySnapshot:            slices.Clone(snap.StrategySnapshot),
		HaltedRealms:                maps.Clone(snap.HaltedRealms),
		HaltReasons:                 maps.Clone(snap.HaltReasons),
		HaltEpoch:                   snap.HaltEpoch,
		RollingHash:                 snap.RollingHash,
	}
}

func applyRuntimeSnapshotToRealm(dst *RealmSnapshot, st runtime.StateSnapshot) {
	dst.InternedInstruments = st.InternedInstruments
	dst.Accounts = st.Accounts
	dst.WorkingOrders = st.WorkingOrders
	dst.RecentlyTerminalOrders = st.RecentlyTerminalOrders
	dst.AppliedFillIDs = st.AppliedFillIDs
	dst.AppliedLedgerEventIDs = st.AppliedLedgerEventIDs
	dst.LedgerPruneWatermarkUs = st.LedgerPruneWatermarkUs
	dst.DailyBaselines = st.DailyBaselines
	dst.DecisionSeq = st.DecisionSeq
	dst.ExternalOrderSeq = st.ExternalOrderSeq
	dst.LastIngestSeq = st.LastIngestSeq
	dst.LastAvailUs = st.LastAvailUs
	dst.LastFactAvailUsByInstrument = st.LastFactAvailUsByInstrument
	dst.LastCausalHorizonUs = st.LastCausalHorizonUs
	dst.LastMarks = st.LastMarks
	dst.LastFX = st.LastFX
	dst.StrategySnapshot = st.StrategySnapshot
	dst.HaltedRealms = st.HaltedRealms
	dst.HaltReasons = st.HaltReasons
	dst.HaltEpoch = st.HaltEpoch
	dst.RollingHash = st.RollingHash
}

func restoreLastReconciledLedgerUs(snap RealmSnapshot, st *runtime.RuntimeState) map[spec.Realm]int64 {
	out := maps.Clone(snap.LastReconciledLedgerUs)
	if out == nil {
		out = make(map[spec.Realm]int64)
	}
	stSnap, err := st.Snapshot()
	if err != nil {
		return out
	}
	for r, wm := range stSnap.LedgerPruneWatermarkUs {
		if wm > 0 && wm+pruneWindowUs > out[r] {
			out[r] = wm + pruneWindowUs
		}
	}
	return out
}

func maxNonceFromWAL(recs []WALRecord, venue spec.VenueID, base uint64) uint64 {
	best := base
	for _, rec := range recs {
		if rec.Kind != WALKindPreSubmit && rec.Kind != WALKindHalt && rec.Kind != WALKindEvent {
			continue
		}
		var p walControlPayload
		if err := jsonUnmarshalPayload(rec.PayloadJSON, &p); err == nil && p.Nonce > best {
			if r, err := spec.ParseRealm(p.RealmKey); err == nil && r.VenueID == venue {
				best = p.Nonce
			}
		}
	}
	return best
}

func replaySingleRealmStep1(st *runtime.RuntimeState, interner spec.MutableInterner, recs []WALRecord) error {
	instCache := make(map[instBoardCacheKey]uint32, 8)
	for _, rec := range recs {
		var f timeline.Fact
		var isFact bool
		var err error
		if rec.Kind == WALKindFACT {
			f, err = decodeMarketFactPayloadCached(rec.PayloadJSON, interner, instCache)
			isFact = err == nil
		} else {
			f, isFact, err = DecodeWALRecordToFact(rec, interner)
		}
		if err != nil {
			return err
		}
		if !isFact {
			continue
		}
		if _, err := runtime.Step(st, f); err != nil {
			return err
		}
	}
	return nil
}

func walHeaderFromSnapshot(realm spec.Realm, snap RealmSnapshot) WALHeader {
	hdr := WALHeader{Env: realm.Env, Venue: realm.VenueID, Account: realm.AccountID}
	if len(snap.Sleeves) == 0 {
		return hdr
	}
	hdr.Sleeves = make(map[string]WALSleeveHeader, len(snap.Sleeves))
	for sid, ss := range snap.Sleeves {
		hdr.Sleeves[sid] = WALSleeveHeader{
			StrategyID: ss.StrategyID, CanonicalSpecSHA256: ss.CanonicalSpecSHA256,
			StrategyCodeSHA256: ss.StrategyCodeSHA256,
		}
	}
	return hdr
}

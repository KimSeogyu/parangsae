package execution

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type groupWALOpenArgs struct {
	groupDir     string
	primaryRealm spec.Realm
	snap         RealmSnapshot
	expectedHdr  WALHeader
	fresh        bool
}

func loadOrInitGroupWAL(groupDir string, primaryRealm spec.Realm, snap RealmSnapshot, expectedHdr WALHeader) (*FramedLog, []WALRecord, error) {
	return loadOrInitGroupWALWithArgs(groupWALOpenArgs{groupDir: groupDir, primaryRealm: primaryRealm, snap: snap, expectedHdr: expectedHdr})
}

func loadOrInitGroupWALWithArgs(a groupWALOpenArgs) (*FramedLog, []WALRecord, error) {
	a.expectedHdr.Magic = walMagicGroup
	walDir := RealmWALDir(a.groupDir)
	activePath := HedgeGroupWALPath(a.groupDir)
	segs, err := ListRotatedSegments(walDir, "group")
	if err != nil {
		return nil, nil, err
	}
	_, statErr := os.Lstat(activePath)
	if errors.Is(statErr, os.ErrNotExist) {
		wal, recs, err := recoverMissingActiveWAL(activePath, segs, a.snap, a.expectedHdr)
		if wal != nil {
			wal.SetDefaultCorrelationRealm(a.primaryRealm)
		}
		return wal, recs, err
	}
	if statErr != nil {
		return nil, nil, statErr
	}
	wal, activeRecs, err := OpenFramedLog(activePath)
	if err != nil {
		return nil, nil, err
	}
	wal.SetDefaultCorrelationRealm(a.primaryRealm)
	if wal.BaseSeq() > a.snap.SnapshotWALSeq {
		_ = wal.Close()
		return nil, nil, UsageError(fmt.Sprintf("group WAL base_seq %d > snapshot_wal_seq %d", wal.BaseSeq(), a.snap.SnapshotWALSeq))
	}
	if err := checkHeaderRealmMatch(wal.Header(), a.expectedHdr); err != nil {
		_ = wal.Close()
		return nil, nil, err
	}
	recs, err := collectReplayRecords(segs, activeRecs, a.snap.SnapshotWALSeq, wal.BaseSeq())
	if err != nil {
		_ = wal.Close()
		return nil, nil, err
	}
	return wal, recs, nil
}

func setupGroupWALAndState(a groupWALOpenArgs) (*FramedLog, []WALRecord, error) {
	a.expectedHdr.Magic = walMagicGroup
	if a.fresh {
		if err := SaveSnapshotAtomic(RealmSnapshotPath(a.groupDir), a.snap); err != nil {
			return nil, nil, err
		}
		wal, err := CreateFramedLog(HedgeGroupWALPath(a.groupDir), a.expectedHdr)
		if wal != nil {
			wal.SetDefaultCorrelationRealm(a.primaryRealm)
		}
		return wal, nil, err
	}
	wal, recs, err := loadOrInitGroupWALWithArgs(a)
	if err != nil {
		return nil, nil, err
	}
	if err := validateGroupIdentityMatch(a.snap, wal.Header(), a.expectedHdr); err != nil {
		_ = wal.Close()
		return nil, nil, err
	}
	return wal, recs, nil
}

func validateGroupIdentityMatch(snap RealmSnapshot, hdr, want WALHeader) error {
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
	return UsageError("group strategy/spec/code version mismatch on non-flat group")
}

type coordWALArgs struct {
	wal       *FramedLog
	coord     CoordinatorSnapshot
	primary   spec.Realm
	ingestSeq uint64
	nowUs     int64
}

func appendCoordinatorWALRecord(a coordWALArgs) error {
	if a.wal == nil {
		return nil
	}
	ensureCoordinatorMaps(&a.coord)
	raw, err := json.Marshal(a.coord)
	if err != nil {
		return err
	}
	_, err = a.wal.AppendAndSync(WALRecord{
		IngestSeq: a.ingestSeq, TsUtcUs: a.nowUs, Kind: WALKindCoord,
		Correlation: spec.CorrelationEnvelope{Realm: a.primary},
		StateAfter:  a.coord.State, PayloadJSON: raw,
	})
	return err
}

func marshalCoordinatorRaw(coord CoordinatorSnapshot) (json.RawMessage, error) {
	ensureCoordinatorMaps(&coord)
	raw, err := json.Marshal(coord)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func unmarshalCoordinatorRaw(raw json.RawMessage, groupID string) (CoordinatorSnapshot, error) {
	var coord CoordinatorSnapshot
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &coord); err != nil {
			return CoordinatorSnapshot{}, err
		}
	}
	if coord.HedgeGroupID == "" {
		coord.HedgeGroupID = groupID
	}
	ensureCoordinatorMaps(&coord)
	return coord, nil
}

type CompactGroupRequest struct {
	GroupDir               string
	PrimaryRealm           spec.Realm
	WAL                    *FramedLog
	State                  *runtime.RuntimeState
	Coordinator            CoordinatorSnapshot
	Interner               spec.InstrumentInterner
	Header                 WALHeader
	LastReconciledLedgerUs map[spec.Realm]int64
	Nonces                 map[spec.VenueID]uint64
	ScheduleCancelDate     string
	ScheduleCancelCount    int
	NowUs                  int64
	RetentionDays          int
}

func CompactHedgeGroup(req CompactGroupRequest) (*FramedLog, error) {
	singleReq := CompactSingleRequest{
		RealmDir: req.GroupDir, WAL: req.WAL, State: req.State, Interner: req.Interner,
		Realm: req.PrimaryRealm, Header: req.Header,
		LastReconciledLedgerUs: req.LastReconciledLedgerUs, Nonces: req.Nonces,
		ScheduleCancelDate: req.ScheduleCancelDate, ScheduleCancelCount: req.ScheduleCancelCount,
		NowUs: req.NowUs, RetentionDays: req.RetentionDays,
	}
	if err := appendCompactionPruneFact(singleReq); err != nil {
		return nil, err
	}
	stSnap, err := req.State.Snapshot()
	if err != nil {
		return nil, err
	}
	coordRaw, err := marshalCoordinatorRaw(req.Coordinator)
	if err != nil {
		return nil, err
	}
	snap := buildCompactedSingleSnapshot(singleReq, stSnap)
	snap.Coordinator = coordRaw
	if err := writeSnapshotAndAnchor(req.GroupDir, snap); err != nil {
		return nil, err
	}
	req.Header.Magic = walMagicGroup
	newWAL, err := rotateAndArchiveWAL(rotateWALReq{
		RealmDir: req.GroupDir, Prefix: "group", WAL: req.WAL, Header: req.Header,
		NextBaseSeq: snap.SnapshotWALSeq, RetentionDays: req.RetentionDays, NowUs: req.NowUs,
	})
	if err != nil {
		return nil, err
	}
	newWAL.SetDefaultCorrelationRealm(req.PrimaryRealm)
	return newWAL, nil
}

func ensureCoordinatorMaps(c *CoordinatorSnapshot) {
	if c.State == "" {
		c.State = CoordIdle
	}
	if c.ImbalancesByUnderlying == nil {
		c.ImbalancesByUnderlying = make(map[string]UnderlyingImbalanceState)
	}
	if c.ConfirmedDeltaByUnderlying == nil {
		c.ConfirmedDeltaByUnderlying = make(map[string]fixed.Int128)
	}
	if c.KnownBaseFeeDust == nil {
		c.KnownBaseFeeDust = make(map[string]fixed.Int128)
	}
}

func maxGroupSeqFromSnapshot(snap RealmSnapshot) map[spec.VenueID]uint64 {
	if snap.LastNonceByVenue == nil {
		return make(map[spec.VenueID]uint64)
	}
	return maps.Clone(snap.LastNonceByVenue)
}

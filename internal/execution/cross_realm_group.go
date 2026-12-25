package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

const hedgeGroupRefSchemaVersion = 2

type HedgeGroupRef struct {
	SchemaVersion  int    `json:"schema_version"`
	HedgeGroupID   string `json:"hedge_group_id"`
	CoordinatorDir string `json:"coordinator_dir"`
	BoundAtUtc     string `json:"bound_at_utc"`
}

func ReadHedgeGroupRef(realmDir string) (HedgeGroupRef, bool, error) {
	refPath := HedgeGroupRefPath(realmDir)
	raw, err := os.ReadFile(refPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return HedgeGroupRef{}, false, nil
		}
		return HedgeGroupRef{}, false, err
	}
	var ref HedgeGroupRef
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ref); err != nil {
		return HedgeGroupRef{}, true, UsageError(fmt.Sprintf("decode %s: %v", refPath, err))
	}
	if ref.SchemaVersion != hedgeGroupRefSchemaVersion || !isSafeGroupID(ref.HedgeGroupID) {
		return HedgeGroupRef{}, true, UsageError(fmt.Sprintf("invalid hedge_group.ref in %s", refPath))
	}
	return ref, true, nil
}

func WriteHedgeGroupRef(realmDir string, ref HedgeGroupRef) error {
	ref.SchemaVersion = hedgeGroupRefSchemaVersion
	raw, err := json.MarshalIndent(ref, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return forward.WriteFileAtomic(HedgeGroupRefPath(realmDir), raw, 0o600, 0o700)
}

func RemoveHedgeGroupRef(realmDir string) error {
	return forward.RemoveFile(HedgeGroupRefPath(realmDir))
}

type GroupLocks struct {
	coordLock  *forward.FileLock
	realmLocks []*forward.FileLock
}

func AcquireHedgeGroupLocks(groupDir, realmRoot string, sortedRealms []spec.Realm) (*GroupLocks, error) {
	if err := EnsureRealmDirs(groupDir); err != nil {
		return nil, err
	}
	cLock, err := forward.AcquireFileLock(HedgeGroupLockPath(groupDir), 0o700)
	if err != nil {
		return nil, err
	}
	gl := &GroupLocks{coordLock: cLock, realmLocks: make([]*forward.FileLock, 0, len(sortedRealms))}
	for _, r := range sortedRealms {
		rLock, err := AcquireRealmLock(RealmDir(realmRoot, r))
		if err != nil {
			_ = gl.Release()
			return nil, err
		}
		gl.realmLocks = append(gl.realmLocks, rLock)
	}
	return gl, nil
}

func (gl *GroupLocks) Release() error {
	if gl == nil {
		return nil
	}
	var errs []error
	for i := len(gl.realmLocks) - 1; i >= 0; i-- {
		if gl.realmLocks[i] != nil {
			errs = append(errs, gl.realmLocks[i].Release())
		}
	}
	if gl.coordLock != nil {
		errs = append(errs, gl.coordLock.Release())
	}
	return errors.Join(errs...)
}

func CheckHedgeGroupEmptyForBootstrap(groupDir string, memberDirs []string) error {
	if _, err := os.Lstat(RealmSnapshotPath(groupDir)); err == nil {
		return UsageError(fmt.Sprintf("hedge group %s already has snapshot.json; refusing --bootstrap-from-broker", groupDir))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(HedgeGroupWALPath(groupDir)); err == nil {
		return UsageError(fmt.Sprintf("hedge group %s already has group.wal.jsonl; refusing --bootstrap-from-broker", groupDir))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	segs, err := ListRotatedSegments(RealmWALDir(groupDir), "group")
	if err != nil {
		return err
	}
	if len(segs) > 0 {
		return UsageError(fmt.Sprintf("hedge group %s already has rotated WAL segments", groupDir))
	}
	for _, md := range memberDirs {
		if err := CheckRealmEmptyForBootstrap(md); err != nil {
			return err
		}
	}
	return nil
}

func verifyMemberRefsForGroup(realmRoot string, realms []spec.Realm, groupID string) error {
	for _, r := range realms {
		dir := RealmDir(realmRoot, r)
		ref, ok, err := ReadHedgeGroupRef(dir)
		if err != nil {
			return err
		}
		if ok {
			if ref.HedgeGroupID != groupID {
				return UsageError(fmt.Sprintf("realm %s bound to %q != %q", r, ref.HedgeGroupID, groupID))
			}
			continue
		}
		if err := checkStandaloneRealmFlatOrAbsent(dir); err != nil {
			return err
		}
	}
	return nil
}

type memberBindArgs struct {
	realmRoot string
	groupDir  string
	groupID   string
	realms    []spec.Realm
	nowUs     int64
}

func bindMemberRefsForGroup(a memberBindArgs) error {
	boundAt := time.UnixMicro(a.nowUs).UTC().Format(time.RFC3339)
	for _, r := range a.realms {
		dir := RealmDir(a.realmRoot, r)
		if err := WriteHedgeGroupRef(dir, HedgeGroupRef{
			SchemaVersion: hedgeGroupRefSchemaVersion, HedgeGroupID: a.groupID,
			CoordinatorDir: a.groupDir, BoundAtUtc: boundAt,
		}); err != nil {
			return err
		}
	}
	return nil
}

func checkStandaloneRealmFlatOrAbsent(realmDir string) error {
	snapPath := RealmSnapshotPath(realmDir)
	snapExists := false
	var snap RealmSnapshot
	if _, err := os.Lstat(snapPath); err == nil {
		snapExists = true
		snap, err = LoadAndVerifySnapshot(snapPath)
		if err != nil {
			return err
		}
		if !isSnapshotFlat(snap) {
			return UsageError(fmt.Sprintf("standalone realm %s has non-flat snapshot", realmDir))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return checkStandaloneWALFlat(realmDir, snapExists, snap)
}

func checkStandaloneWALFlat(realmDir string, snapExists bool, snap RealmSnapshot) error {
	walPath := RealmActiveWALPath(realmDir)
	if _, err := os.Lstat(walPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if !snapExists {
		return UsageError(fmt.Sprintf("standalone realm %s has active WAL without snapshot", realmDir))
	}
	wal, recs, err := OpenFramedLog(walPath)
	if err != nil {
		return err
	}
	_ = wal.Close()
	for _, rec := range recs {
		if rec.WALSeq > snap.SnapshotWALSeq {
			return UsageError(fmt.Sprintf("standalone realm %s has uncompacted WAL activity", realmDir))
		}
	}
	return nil
}

func DissolveHedgeGroup(ctx context.Context, cfg DissolveConfig) error {
	if !cfg.Env.Valid() || cfg.RealmRoot == "" || cfg.HedgeGroupPath == "" || cfg.PortFactory == nil {
		return UsageError("missing required DissolveConfig field")
	}
	reg, err := loadConfigRegistry(cfg.SpecDir, cfg.Registry)
	if err != nil {
		return err
	}
	doc, err := ParseHedgeGroupConfig(cfg.HedgeGroupPath, cfg.Env)
	if err != nil {
		return err
	}
	if err := validateHedgeGroupRegistryRules(doc, reg, time.Now().UTC().UnixMicro()); err != nil {
		return err
	}
	groupDir := HedgeGroupDir(cfg.RealmRoot, cfg.Env, doc.HedgeGroupID)
	realms := groupSortedRealms(doc)
	locks, err := AcquireHedgeGroupLocks(groupDir, cfg.RealmRoot, realms)
	if err != nil {
		return err
	}
	defer func() { _ = locks.Release() }()
	if err := verifyDissolveMemberRefs(cfg.RealmRoot, realms, doc.HedgeGroupID); err != nil {
		return err
	}
	if err := verifyGroupSnapshotAndBrokerFlat(ctx, groupFlatCheckArgs{
		cfg: cfg, doc: doc, groupDir: groupDir, realms: realms,
	}); err != nil {
		return err
	}
	for _, r := range realms {
		if err := RemoveHedgeGroupRef(RealmDir(cfg.RealmRoot, r)); err != nil {
			return err
		}
	}
	return nil
}

func verifyDissolveMemberRefs(realmRoot string, realms []spec.Realm, groupID string) error {
	for _, r := range realms {
		ref, ok, err := ReadHedgeGroupRef(RealmDir(realmRoot, r))
		if err != nil {
			return err
		}
		if ok && ref.HedgeGroupID != groupID {
			return UsageError(fmt.Sprintf("realm %s hedge_group.ref %q != %q", r, ref.HedgeGroupID, groupID))
		}
	}
	return nil
}

type groupFlatCheckArgs struct {
	cfg      DissolveConfig
	doc      HedgeGroupConfigDoc
	groupDir string
	realms   []spec.Realm
}

func verifyGroupSnapshotAndBrokerFlat(ctx context.Context, a groupFlatCheckArgs) error {
	var snap RealmSnapshot
	if _, err := os.Lstat(RealmSnapshotPath(a.groupDir)); err == nil {
		snap, err = LoadAndVerifySnapshot(RealmSnapshotPath(a.groupDir))
		if err != nil {
			return err
		}
		if !isSnapshotFlat(snap) {
			return UsageError(fmt.Sprintf("cannot dissolve %s: unresolved orders or positions in snapshot", a.doc.HedgeGroupID))
		}
	}
	if err := verifyGroupWALFlatForDissolve(a, snap); err != nil {
		return err
	}
	byRealm := legsByRealm(a.doc)
	for _, r := range a.realms {
		ids := legIDs(byRealm[r])
		ports, err := a.cfg.PortFactory(r, ids[0].MarketType)
		if err != nil {
			return err
		}
		if err := checkRealmBrokerFlat(ctx, r, ports.Exec, ids); err != nil {
			return err
		}
	}
	return nil
}

func checkRealmBrokerFlat(ctx context.Context, r spec.Realm, exec ExecutionPort, ids []spec.InstrumentID) error {
	open, err := exec.QueryOpenOrders(ctx, ids)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		return UsageError(fmt.Sprintf("cannot dissolve: realm %s has %d open order(s)", r, len(open)))
	}
	_, pos, err := exec.QueryAccountState(ctx, ids)
	if err != nil {
		return err
	}
	for _, p := range pos {
		if !p.SignedQty.IsZero() {
			return UsageError(fmt.Sprintf("cannot dissolve: realm %s has open position %s (%s)", r, p.InstrumentID, p.SignedQty))
		}
	}
	return nil
}

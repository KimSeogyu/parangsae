package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	snapshotSchemaVersion = 2
	defaultMinFreeBytes   = uint64(1 << 30)
	pruneWindowUs         = int64(14 * 24 * 3600 * 1_000_000)
	defaultRetentionDays  = 30
	defaultCompactRecords = 10000
	defaultCompactBytes   = int64(64 << 20)
	defaultCompactMinGap  = 5 * 60 * 1_000_000
	defaultCompactAgeUs   = int64(24 * 3600 * 1_000_000)
)

type SleeveSnapshotState struct {
	StrategyID          string                `json:"strategy_id"`
	CanonicalSpecSHA256 string                `json:"canonical_spec_sha256"`
	StrategyCodeSHA256  string                `json:"strategy_code_sha256"`
	RuntimeState        runtime.StateSnapshot `json:"runtime_state"`
}

type RealmSnapshot struct {
	SchemaVersion               int                                                               `json:"schema_version"`
	StrategyID                  string                                                            `json:"strategy_id"`
	CanonicalSpecSHA256         string                                                            `json:"canonical_spec_sha256"`
	StrategyCodeSHA256          string                                                            `json:"strategy_code_sha256"`
	SnapshotWALSeq              uint64                                                            `json:"snapshot_wal_seq"`
	SavedAtUtcUs                int64                                                             `json:"saved_at_utc_us"`
	InternedInstruments         []spec.InternedInstrument                                         `json:"interned_instruments"`
	Accounts                    map[spec.Realm]ledger.GLSnapshot                                  `json:"accounts"`
	Sleeves                     map[string]SleeveSnapshotState                                    `json:"sleeves"`
	DailyBaselines              map[spec.Realm]runtime.DailyPnLBaseline                           `json:"daily_pnl_baselines"`
	LastReconciledLedgerUs      map[spec.Realm]int64                                              `json:"last_reconciled_ledger_us"`
	LedgerPruneWatermarkUs      map[spec.Realm]int64                                              `json:"ledger_prune_watermark_us"`
	LastFactAvailUsByInstrument map[spec.InstrumentID]map[timeline.FactKind]runtime.FactWatermark `json:"last_fact_avail_us_by_instrument"`
	PendingDispatchQueue        []PendingDispatchItem                                             `json:"pending_dispatch_queue"`
	DecisionSeq                 uint64                                                            `json:"decision_seq"`
	ExternalOrderSeq            uint64                                                            `json:"external_order_seq"`
	LastIngestSeq               uint64                                                            `json:"last_ingest_seq"`
	LastAvailUs                 int64                                                             `json:"last_avail_us"`
	LastCausalHorizonUs         map[spec.VenueID]int64                                            `json:"last_causal_horizon_us"`
	LastNonceByVenue            map[spec.VenueID]uint64                                           `json:"last_nonce_by_venue"`
	ScheduleCancelDate          string                                                            `json:"schedule_cancel_date,omitempty"`
	ScheduleCancelCount         int                                                               `json:"schedule_cancel_count,omitempty"`
	LastMarks                   map[spec.InstrumentID]runtime.MarkSnapshot                        `json:"last_marks"`
	LastFX                      map[string]runtime.FXSnapshot                                     `json:"last_fx"`
	WorkingOrders               map[string]runtime.WorkingOrderView                               `json:"working_orders"`
	RecentlyTerminalOrders      map[string]runtime.WorkingOrderView                               `json:"recently_terminal_orders"`
	AppliedFillIDs              map[string]runtime.AppliedFillRecord                              `json:"applied_fill_ids"`
	AppliedLedgerEventIDs       map[spec.Realm]map[string]int64                                   `json:"applied_ledger_event_ids"`
	StrategySnapshot            []byte                                                            `json:"strategy_snapshot_b64"`
	HaltedRealms                map[spec.Realm]bool                                               `json:"halted_realms"`
	HaltReasons                 map[spec.Realm]runtime.HaltReasonMask                             `json:"halt_reasons"`
	HaltEpoch                   uint64                                                            `json:"halt_epoch"`
	RollingHash                 runtime.Hash32                                                    `json:"rolling_hash"`
	Coordinator                 json.RawMessage                                                   `json:"coordinator"`
	SHA256                      string                                                            `json:"sha256"`
}

func ComputeSnapshotSHA256(snap RealmSnapshot) (string, error) {
	snap.SHA256 = ""
	if snap.Coordinator == nil {
		snap.Coordinator = json.RawMessage("null")
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return "", err
	}
	canon, ok := forward.CanonicalJSONBytes(raw)
	if !ok {
		return "", fmt.Errorf("execution: canonicalize snapshot failed")
	}
	return forward.SHA256Bytes(canon), nil
}

func SaveSnapshotAtomic(path string, snap RealmSnapshot) error {
	if snap.SchemaVersion == 0 {
		snap.SchemaVersion = snapshotSchemaVersion
	}
	if snap.Coordinator == nil {
		snap.Coordinator = json.RawMessage("null")
	}
	ensureSnapshotNonNilMaps(&snap)
	sum, err := ComputeSnapshotSHA256(snap)
	if err != nil {
		return err
	}
	snap.SHA256 = sum
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return forward.WriteFileAtomic(path, data, 0o600, 0o700)
}

func LoadAndVerifySnapshot(path string) (RealmSnapshot, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return RealmSnapshot{}, err
	}
	var snap RealmSnapshot
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snap); err != nil {
		return RealmSnapshot{}, UsageError(fmt.Sprintf("decode snapshot %s: %v", path, err))
	}
	if snap.SchemaVersion != snapshotSchemaVersion {
		return RealmSnapshot{}, UsageError(fmt.Sprintf("unsupported snapshot schema_version %d", snap.SchemaVersion))
	}
	want, err := ComputeSnapshotSHA256(snap)
	if err != nil {
		return RealmSnapshot{}, err
	}
	if snap.SHA256 == "" || snap.SHA256 != want {
		return RealmSnapshot{}, UsageError(fmt.Sprintf("snapshot sha256 mismatch in %s", path))
	}
	ensureSnapshotNonNilMaps(&snap)
	return snap, nil
}

func ensureSnapshotNonNilMaps(snap *RealmSnapshot) {
	if snap.InternedInstruments == nil {
		snap.InternedInstruments = []spec.InternedInstrument{}
	}
	if snap.Accounts == nil {
		snap.Accounts = make(map[spec.Realm]ledger.GLSnapshot)
	}
	if snap.Sleeves == nil {
		snap.Sleeves = make(map[string]SleeveSnapshotState)
	}
	if snap.DailyBaselines == nil {
		snap.DailyBaselines = make(map[spec.Realm]runtime.DailyPnLBaseline)
	}
	if snap.LastReconciledLedgerUs == nil {
		snap.LastReconciledLedgerUs = make(map[spec.Realm]int64)
	}
	if snap.LedgerPruneWatermarkUs == nil {
		snap.LedgerPruneWatermarkUs = make(map[spec.Realm]int64)
	}
	if snap.LastFactAvailUsByInstrument == nil {
		snap.LastFactAvailUsByInstrument = make(map[spec.InstrumentID]map[timeline.FactKind]runtime.FactWatermark)
	}
	if snap.PendingDispatchQueue == nil {
		snap.PendingDispatchQueue = []PendingDispatchItem{}
	}
	ensureSnapshotTailMaps(snap)
}

func ensureSnapshotTailMaps(snap *RealmSnapshot) {
	if snap.LastCausalHorizonUs == nil {
		snap.LastCausalHorizonUs = make(map[spec.VenueID]int64)
	}
	if snap.LastNonceByVenue == nil {
		snap.LastNonceByVenue = make(map[spec.VenueID]uint64)
	}
	if snap.LastMarks == nil {
		snap.LastMarks = make(map[spec.InstrumentID]runtime.MarkSnapshot)
	}
	if snap.LastFX == nil {
		snap.LastFX = make(map[string]runtime.FXSnapshot)
	}
	if snap.WorkingOrders == nil {
		snap.WorkingOrders = make(map[string]runtime.WorkingOrderView)
	}
	if snap.RecentlyTerminalOrders == nil {
		snap.RecentlyTerminalOrders = make(map[string]runtime.WorkingOrderView)
	}
	if snap.AppliedFillIDs == nil {
		snap.AppliedFillIDs = make(map[string]runtime.AppliedFillRecord)
	}
	if snap.AppliedLedgerEventIDs == nil {
		snap.AppliedLedgerEventIDs = make(map[spec.Realm]map[string]int64)
	}
	if snap.HaltedRealms == nil {
		snap.HaltedRealms = make(map[spec.Realm]bool)
	}
	if snap.HaltReasons == nil {
		snap.HaltReasons = make(map[spec.Realm]runtime.HaltReasonMask)
	}
}

func NewFXLookup(lastFX map[string]runtime.FXSnapshot, fallbackNowUs int64) ledger.FXLookup {
	return func(from, to spec.AssetID) (fixed.Int128, int64, bool) {
		if from == to {
			return fixed.ScaleInt128, fallbackNowUs, true
		}
		if len(lastFX) == 0 {
			return fixed.Int128{}, 0, false
		}
		if r, ts, ok := directOrInverseFX(lastFX, from, to); ok {
			return r, ts, true
		}
		return pivotFX(lastFX, from, to)
	}
}

func pivotFX(lastFX map[string]runtime.FXSnapshot, from, to spec.AssetID) (fixed.Int128, int64, bool) {
	for _, pivot := range []spec.AssetID{spec.AssetUSD, spec.AssetUSDC, spec.AssetUSDT, spec.AssetKRW} {
		if pivot == from || pivot == to {
			continue
		}
		r1, ts1, ok1 := directOrInverseFX(lastFX, from, pivot)
		r2, ts2, ok2 := directOrInverseFX(lastFX, pivot, to)
		if !ok1 || !ok2 {
			continue
		}
		if rate, err := r1.MulDivFloor(r2, fixed.ScaleInt128); err == nil && rate.Sign() > 0 {
			return rate, min(ts1, ts2), true
		}
	}
	return fixed.Int128{}, 0, false
}

func directOrInverseFX(lastFX map[string]runtime.FXSnapshot, from, to spec.AssetID) (fixed.Int128, int64, bool) {
	if snap, ok := lastFX[string(from)+"/"+string(to)]; ok && snap.Rate.Sign() > 0 {
		return snap.Rate, snap.TsUtcUs, true
	}
	if inv, ok := lastFX[string(to)+"/"+string(from)]; ok && inv.Rate.Sign() > 0 {
		rate, err := fixed.ScaleInt128.MulDivFloor(fixed.ScaleInt128, inv.Rate)
		if err == nil && rate.Sign() > 0 {
			return rate, inv.TsUtcUs, true
		}
	}
	return fixed.Int128{}, 0, false
}

func ConvertViaFX(amt fixed.Int128, from, to spec.AssetID, fx ledger.FXLookup) (fixed.Int128, error) {
	if from == to || amt.IsZero() {
		return amt, nil
	}
	if fx == nil {
		return fixed.Int128{}, ledger.ErrStaleFX
	}
	rate, _, ok := fx(from, to)
	if !ok || rate.Sign() <= 0 {
		return fixed.Int128{}, fmt.Errorf("%w: %s->%s", ledger.ErrStaleFX, from, to)
	}
	return amt.MulDivFloor(rate, fixed.ScaleInt128)
}

type fileAlertSink struct {
	statusPath string
}

func DefaultAlertSink(realmRoot string, env spec.Env) AlertSink {
	if realmRoot == "" {
		return &fileAlertSink{}
	}
	return &fileAlertSink{
		statusPath: filepath.Join(realmRoot, string(env), "alerts", "status.json"),
	}
}

func (s *fileAlertSink) NotifyAlert(_ context.Context, ev AlertEvent) error {
	slog.Error("execution alert", "severity", ev.Severity, "code", ev.Code, "realm", ev.Realm.String(), "msg", ev.Message)
	if s.statusPath == "" {
		return nil
	}
	raw, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return forward.WriteFileAtomic(s.statusPath, raw, 0o600, 0o700)
}

func sendAlert(ctx context.Context, sink AlertSink, ev AlertEvent) {
	if sink == nil {
		slog.Error("execution alert", "severity", ev.Severity, "code", ev.Code, "realm", ev.Realm.String(), "msg", ev.Message)
		return
	}
	if err := sink.NotifyAlert(ctx, ev); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("alert sink failed", "err", err, "code", ev.Code)
	}
}

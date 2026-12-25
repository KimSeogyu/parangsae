package execution

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func loadConfigRegistry(specDir string, fallback *spec.Registry) (*spec.Registry, error) {
	if specDir != "" {
		reg, err := spec.LoadRegistry(specDir)
		if err == nil {
			return reg, nil
		}
		if fallback != nil && errors.Is(err, os.ErrNotExist) {
			return fallback, nil
		}
		return nil, UsageError(fmt.Sprintf("load spec dir %s: %v", specDir, err))
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, UsageError("missing SpecDir or Registry")
}

func checkBootstrapReceiptCap(p forward.ReceiptPayloadV2, venueID spec.VenueID, universe []spec.InstrumentID, settled map[spec.AssetID]fixed.Int128) error {
	if p.InitialCapitalReporting == "" {
		return nil
	}
	if err := CheckExternalCashflowDepositCap(DepositCapReq{
		Receipt: p, VenueID: venueID, Universe: universe, PaidIn: settled, FX: NewFXLookup(nil, 0),
	}); err != nil {
		return UsageError(err.Error())
	}
	return nil
}

func verifySingleReceipt(h *singleHost, strat runtime.Strategy, snap RealmSnapshot, fresh bool) (*forward.VerifiedReceiptV2, error) {
	cfg := h.cfg
	if cfg.ReceiptPath == "" {
		return &forward.VerifiedReceiptV2{
			Payload: forward.ReceiptPayloadV2{
				StrategyID: cfg.StrategyID, CanonicalSpecSHA256: forward.SHA256Bytes([]byte(strat.CanonicalSpec())),
				StrategyCodeSHA256: cfg.ExpectedVersions.Strategy, ReportingCurrency: cfg.ReportingCurrency,
			},
		}, nil
	}
	return VerifyReceiptAndOnlineCompatibility(ReceiptCompatRequest{
		ReceiptPath: cfg.ReceiptPath, TrialLogPath: cfg.TrialLogPath, ExpectedVersions: cfg.ExpectedVersions,
		Realm: cfg.Realm, StrategyID: cfg.StrategyID, CanonicalSpec: strat.CanonicalSpec(),
		AssetClass: cfg.AssetClass, SelectsByFilings: cfg.SelectsByFilings, ReportingCurrency: cfg.ReportingCurrency,
		BarInterval: cfg.BarInterval, Universe: cfg.Universe, Boards: cfg.Boards, Registry: h.reg,
		AssetSpecProvider: cfg.AssetSpecProvider, InitialCapital: nil, MaxOrderNotional: cfg.MaxOrderNotional,
		FX: NewFXLookup(snap.LastFX, h.nowUs()), IsFreshRealm: fresh, NowUs: h.nowUs(),
	})
}

func reconcileInitialVenueMeta(ctx context.Context, exec ExecutionPort, reg *spec.Registry, args metaSyncArgs) error {
	if exec == nil || len(args.ids) == 0 {
		return nil
	}
	metaSnap, err := exec.FetchVenueMeta(ctx, args.ids)
	if err != nil {
		return err
	}
	return ReconcileLiveSpecs(metaSnap, reg, SpecReconcileOpts{Interner: args.interner, IDs: args.ids, NowUs: args.nowUs})
}

type metaSyncArgs struct {
	interner spec.InstrumentInterner
	ids      []spec.InstrumentID
	nowUs    int64
}

func loadOrCreateFreshSingleSnap(realmDir, strategyID string, strat runtime.Strategy, nowUs int64) (RealmSnapshot, bool, error) {
	snapPath := RealmSnapshotPath(realmDir)
	if _, err := os.Lstat(snapPath); errors.Is(err, os.ErrNotExist) {
		var stratSnap []byte
		if strat != nil {
			b, err := strat.Snapshot()
			if err != nil {
				return RealmSnapshot{}, false, err
			}
			stratSnap = b
		}
		return RealmSnapshot{
			SavedAtUtcUs: nowUs, StrategyID: strategyID, SnapshotWALSeq: 0,
			StrategySnapshot: stratSnap, Accounts: make(map[spec.Realm]ledger.GLSnapshot),
		}, true, nil
	} else if err != nil {
		return RealmSnapshot{}, false, err
	}
	snap, err := LoadAndVerifySnapshot(snapPath)
	return snap, false, err
}

func setupSingleWALAndState(realmDir string, snap RealmSnapshot, hdr WALHeader, fresh bool) (*FramedLog, []WALRecord, error) {
	if fresh {
		if err := SaveSnapshotAtomic(RealmSnapshotPath(realmDir), snap); err != nil {
			return nil, nil, err
		}
		wal, err := CreateFramedLog(RealmActiveWALPath(realmDir), hdr)
		return wal, nil, err
	}
	wal, recs, err := loadOrInitRealmWAL(realmDir, snap, hdr)
	if err != nil {
		return nil, nil, err
	}
	if err := validateIdentityMatch(snap, wal.Header(), hdr); err != nil {
		_ = wal.Close()
		return nil, nil, err
	}
	return wal, recs, nil
}

type singleStateReq struct {
	cfg      SingleRealmConfig
	reg      *spec.Registry
	interner spec.InstrumentInterner
	snap     RealmSnapshot
	fresh    bool
}

func buildSingleRuntimeState(req singleStateReq) (*runtime.RuntimeState, error) {
	venue, err := req.reg.Venue(req.cfg.Realm.VenueID)
	if err != nil {
		return nil, err
	}
	rcfg := runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: req.reg, Interner: req.interner, DefaultRealm: req.cfg.Realm,
		DefaultSleeveID: "DEFAULT", ReportingCurrency: req.cfg.ReportingCurrency, BarInterval: req.cfg.BarInterval,
		AssetSpecProvider: req.cfg.AssetSpecProvider,
		MarginRules:       map[spec.VenueID]spec.MarginRule{req.cfg.Realm.VenueID: lookupMarginRule(req.cfg.AssetSpecProvider, req.cfg.Realm.VenueID)},
	}
	if rcfg.ReportingCurrency == "" {
		rcfg.ReportingCurrency = venue.AccountBaseCurrency
	}
	st, err := runtime.NewRuntimeState(rcfg, req.cfg.StrategyFactory())
	if err != nil {
		return nil, err
	}
	if !req.fresh {
		if mut, ok := req.interner.(spec.MutableInterner); ok {
			RestoreInternerFromEntries(mut, req.snap.InternedInstruments)
		}
		stSnap := stateSnapshotFromRealmSnapshot(req.snap)
		if len(stSnap.StrategySnapshot) == 0 && req.snap.SnapshotWALSeq == 0 {
			if curSnap, err := st.Snapshot(); err == nil {
				stSnap.StrategySnapshot = curSnap.StrategySnapshot
			}
		}
		if err := st.Restore(stSnap); err != nil {
			return nil, err
		}
	}
	return st, nil
}

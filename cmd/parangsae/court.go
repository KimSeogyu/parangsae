package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
)

type courtEnv struct {
	registry    *spec.Registry
	factFactory forward.FactIteratorFactory
	signer      forward.ReceiptSigner
	keyring     *forward.Keyring
	checkpoint  *forward.TrialLogCheckpoint
	now         func() time.Time
}

type judgedCourtRun struct {
	flags   courtFlags
	request court.TrialRequest
	verdict court.Verdict
	closeFn func() error
}

func (j *judgedCourtRun) close() {
	if j != nil && j.closeFn != nil {
		_ = j.closeFn()
	}
}

func parseCourtTrack(raw string) (string, error) {
	switch strings.TrimSpace(raw) {
	case "", court.TrackAlpha:
		return court.TrackAlpha, nil
	case court.TrackBetaAudit:
		return court.TrackBetaAudit, nil
	default:
		return "", fmt.Errorf("%w: %q", court.ErrInvalidTrack, raw)
	}
}

func resolveCourtSpecDir(specDir string, explicit bool) string {
	trimmed := strings.TrimSpace(specDir)
	if explicit || trimmed == "" {
		return trimmed
	}
	if st, err := os.Stat(trimmed); err == nil && st.IsDir() {
		return trimmed
	}
	cur, err := os.Getwd()
	if err != nil {
		return trimmed
	}
	for range 6 {
		cand := filepath.Join(cur, trimmed)
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return trimmed
}

type courtReqArgs struct {
	cf         courtFlags
	env        courtEnv
	desc       strategyDescriptor
	reg        *spec.Registry
	fac        forward.FactIteratorFactory
	trialLog   court.TrialLog
	devMeta    forward.ManifestMeta
	holdMeta   *forward.ManifestMeta
	hStart     string
	hEnd       string
	preregHash string
	defRealm   spec.Realm
	instRealms map[spec.InstrumentID]spec.Realm
	capitals   map[spec.Realm]map[spec.AssetID]fixed.Int128
	benchID    spec.InstrumentID
	signer     forward.ReceiptSigner
	assetProv  spec.AssetSpecProvider
	codeSHA    string
}

type courtPrepInput struct {
	cf       courtFlags
	env      courtEnv
	fac      forward.FactIteratorFactory
	trialLog court.TrialLog
}

func prepareCourtRequest(in courtPrepInput, logger *slog.Logger) (court.TrialRequest, int) {
	cf, env, fac, trialLog := in.cf, in.env, in.fac, in.trialLog
	desc, ok := lookupStrategyByCLIKey(cf.strategyName)
	if !ok {
		logger.Error("unknown --strategy", "strategy", cf.strategyName)
		return court.TrialRequest{}, 2
	}
	if desc.AssetClass != "" && desc.AssetClass != spec.AssetClass(strings.TrimSpace(cf.assetClass)) {
		logger.Error("strategy does not match --asset-class", "strategy", cf.strategyName, "asset_class", cf.assetClass)
		return court.TrialRequest{}, 2
	}
	var reg *spec.Registry
	var err error
	if cf.specDirSet || env.registry == nil {
		reg, err = loadCourtRegistry(cf.specDir, cf.specDirSet)
	} else {
		reg = env.registry
	}
	if err != nil {
		logger.Error("load --spec-dir failed", "err", err)
		return court.TrialRequest{}, 2
	}
	devMeta, holdMeta, code := loadManifestInputs(cf, fac, logger)
	if code != 0 {
		return court.TrialRequest{}, code
	}
	hStart, hEnd, ok := resolveHoldoutWindowArgs(cf, holdMeta, logger)
	if !ok {
		return court.TrialRequest{}, 2
	}
	if err := refuseUnsuitableManifest(desc, devMeta, holdMeta); err != nil {
		logger.Error("strategy refused for manifest", "strategy", cf.strategyName, "err", err)
		return court.TrialRequest{}, 2
	}
	preregHash, code := resolveCourtPreregHash(cf, logger)
	if code != 0 {
		return court.TrialRequest{}, code
	}
	return finishCourtRequest(courtReqArgs{
		cf: cf, env: env, desc: desc, reg: reg, fac: fac, trialLog: trialLog,
		devMeta: devMeta, holdMeta: holdMeta, hStart: hStart, hEnd: hEnd, preregHash: preregHash,
	}, logger)
}

func finishCourtRequest(a courtReqArgs, logger *slog.Logger) (court.TrialRequest, int) {
	metas := []forward.ManifestMeta{a.devMeta}
	if a.holdMeta != nil {
		metas = append(metas, *a.holdMeta)
	}
	parsedRealms, err := parseCapitalAndRealms(a.cf.initialCapitals, a.cf.realmMaps, metas...)
	if err != nil {
		logger.Error("invalid capital/realm flags", "err", err)
		return court.TrialRequest{}, 2
	}
	var benchID spec.InstrumentID
	if strings.TrimSpace(a.cf.benchmarkSymbol) != "" {
		if benchID, err = spec.ParseInstrumentID(a.cf.benchmarkSymbol); err != nil {
			logger.Error("invalid --benchmark", "benchmark", a.cf.benchmarkSymbol, "err", err)
			return court.TrialRequest{}, 2
		}
	}
	if a.cf.unlockHoldout {
		if a.signer = a.env.signer; a.signer == nil {
			if a.signer, err = secrets.LoadReceiptSigningKey(""); err != nil {
				logger.Error("load receipt signing key failed", "err", err)
				return court.TrialRequest{}, 2
			}
		}
	}
	if a.desc.AssetSpecProvider != nil {
		if a.assetProv, err = a.desc.AssetSpecProvider(); err != nil {
			logger.Error("init asset spec provider failed", "err", err)
			return court.TrialRequest{}, 1
		}
	}
	a.defRealm, a.instRealms, a.capitals, a.benchID = parsedRealms.defaultRealm, parsedRealms.instrumentRealms, parsedRealms.initialCapital, benchID
	a.codeSHA, _ = strategyCodeSHA256(a.desc.StrategyID)
	return buildCourtTrialRequest(a), 0
}

func buildCourtTrialRequest(a courtReqArgs) court.TrialRequest {
	track, _ := parseCourtTrack(a.cf.trackName)
	hyp := strings.TrimSpace(a.cf.hypothesisID)
	if hyp == "" && track == court.TrackBetaAudit {
		hyp = a.desc.CLIKey
	}
	lp, _ := parseCourtLiquidityPolicyStr(a.cf.liquidityPolicy)
	return court.TrialRequest{
		Track:               track,
		HypothesisID:        hyp,
		StrategyID:          a.desc.StrategyID,
		SelectsByFilings:    a.desc.SelectsByFilings,
		StrategyFactory:     a.desc.Factory,
		ValidateManifest:    a.desc.ValidateManifest,
		ValidateDevStream:   a.desc.ValidateDevStream,
		AssetSpecProvider:   a.assetProv,
		StrategyCodeSHA256:  a.codeSHA,
		Registry:            a.reg,
		FactFactory:         a.fac,
		DevManifestPath:     a.cf.devManifest,
		HoldoutManifestPath: a.cf.holdoutManifest,
		HoldoutStart:        a.hStart,
		HoldoutEnd:          a.hEnd,
		AssetClass:          spec.AssetClass(strings.TrimSpace(a.cf.assetClass)),
		DefaultRealm:        a.defRealm,
		InstrumentRealms:    a.instRealms,
		InitialCapital:      a.capitals,
		ReportingCurrency:   spec.AssetID(strings.TrimSpace(a.cf.reportingCurrency)),
		EvalReturnInterval:  spec.ReturnInterval(strings.TrimSpace(a.cf.evalReturnInterval)),
		LiquidityPolicy:     lp,
		MaxParticipationBps: fixed.MustBps(a.cf.maxPartBps),
		BenchmarkID:         a.benchID,
		PreregPath:          a.cf.preregPath,
		PreregSHA256:        a.preregHash,
		TrialLog:            a.trialLog,
		UnlockHoldout:       a.cf.unlockHoldout,
		Now:                 a.env.now,
		ReceiptSigner:       a.signer,
		ReceiptKeyring:      a.env.keyring,
		TrialLogCheckpoint:  a.env.checkpoint,
	}
}

func runCourtWithEnv(args []string, env courtEnv, logger *slog.Logger) (*judgedCourtRun, int) {
	cf, err := parseCourtFlags(args)
	if err != nil {
		return nil, flagExitCode(err)
	}
	if !validateCourtFlags(cf, logger) {
		return nil, 2
	}
	trialLog, ok := resolveCourtTrialLog(cf, logger)
	if !ok {
		return nil, 2
	}
	if err := verifyCourtOutputPaths(cf, trialLog); err != nil {
		logger.Error("output path refused; nothing was read or recorded", "err", err)
		return nil, 2
	}
	fac := env.factFactory
	if fac == nil {
		fac = parquet.NewFactIteratorFactory()
	}
	req, code := prepareCourtRequest(courtPrepInput{cf: cf, env: env, fac: fac, trialLog: trialLog}, logger)
	if code != 0 {
		_ = fac.Close()
		return nil, code
	}
	verdict, err := court.Judge(context.Background(), req)
	if err != nil && verdict.Status == "" {
		_ = fac.Close()
		if isCourtRuntimeErr(err) {
			logger.Error("court judge failed", "err", err)
			return nil, 1
		}
		logger.Error("court refused the request", "err", err)
		return nil, 2
	}
	if err != nil {
		_ = fac.Close()
		logger.Error("court judge failed", "err", err)
		return nil, 1
	}
	fmt.Print(court.FormatVerdict(verdict))
	if err := writeCourtOutputs(cf, verdict); err != nil {
		_ = fac.Close()
		logger.Error("write court outputs failed", "err", err)
		return nil, 1
	}
	return &judgedCourtRun{flags: cf, request: req, verdict: verdict, closeFn: fac.Close}, courtExitCode(verdict.Status)
}

func isCourtRuntimeErr(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, forward.ErrCorruptLedger) ||
		errors.Is(err, forward.ErrTrialChainBroken) ||
		errors.Is(err, forward.ErrHashMismatch) ||
		strings.Contains(err.Error(), "checkpoint")
}

func courtExitCode(s string) int {
	switch s {
	case court.StatusProvenValid, court.StatusAuditPass:
		return 0
	case court.StatusDevPass:
		return 3
	case court.StatusUncountedPass:
		return 4
	default:
		return 1
	}
}

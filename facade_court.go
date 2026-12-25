package parangsae

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

// Strategy defines a causal trading strategy evaluated across backtests and court audits.
type Strategy interface {
	// OnFact processes a single causal market or corporate-action observation.
	OnFact(ev CausalFact, view PortfolioView) error

	// OnDecision emits order intents at decision timestamp availUs.
	OnDecision(availUs int64, view PortfolioView) ([]Intent, error)

	// CanonicalSpec returns a deterministic specification string for the strategy configuration.
	CanonicalSpec() string
}

// BacktestConfig configures an in-memory or Parquet-backed simulation run.
type BacktestConfig struct {
	// SpecDir optionally overrides the embedded spec/markets/*.json directory.
	SpecDir string

	// DevManifestPath points to a dev Parquet manifest.json (mutually exclusive with Facts).
	DevManifestPath string

	// Facts supplies an in-memory slice of facts (mutually exclusive with DevManifestPath).
	Facts []Fact

	// BarInterval is required for in-memory Facts: "1m", "5m", "15m", "1h", or "1d".
	BarInterval string

	// DefaultRealm specifies the default execution realm (inferred when single-realm).
	DefaultRealm Realm

	// Boards maps dynamic KRX instruments to "KOSPI", "KOSDAQ", or "ETF".
	Boards map[InstrumentID]string

	// InstrumentRealms optionally routes instruments across multiple realms.
	InstrumentRealms map[InstrumentID]Realm

	// InitialCapital maps each realm and asset code to a decimal initial balance string.
	InitialCapital map[Realm]map[string]string

	// ReportingCurrency specifies the reporting asset code (defaults to DefaultRealm base currency).
	ReportingCurrency string

	// FillDelayBars sets simulated execution delay in bars (<= 0 defaults to 1).
	FillDelayBars int

	// CostStressMultiplier scales transaction costs (<= 0 defaults to 1).
	CostStressMultiplier int

	// LiquidityPolicy selects "auto", "volume_cap", or "etf_lp" ("" defaults to "auto").
	LiquidityPolicy string

	// MaxParticipationBps caps bar-volume participation in basis points (<= 0 defaults to 1000).
	MaxParticipationBps int
}

// CourtConfig configures a Court v2 evaluation through the public facade.
type CourtConfig struct {
	BacktestConfig

	// StrategyID names the strategy under evaluation.
	StrategyID string

	// Track selects "alpha" (default) or "beta_audit".
	Track string

	// HypothesisID identifies the pre-registered hypothesis.
	HypothesisID string

	// AssetClass selects "KRX_EQUITY", "CRYPTO_SPOT_PERP", "TOKENIZED_EQUITY", or "US_EQUITY".
	AssetClass string

	// PreregPath points to a preregistration document for optional hash verification.
	PreregPath string

	// PreregSHA256 supplies the expected lowercase hex SHA-256 of the preregistration document.
	PreregSHA256 string

	// ScratchTrialLogPath points to an optional scratch trial log outside research/prereg.
	ScratchTrialLogPath string

	// BenchmarkID optionally selects a benchmark instrument or series for P4 audit metrics.
	BenchmarkID InstrumentID

	// EvalReturnInterval selects "1d" (default) or "1h" return aggregation.
	EvalReturnInterval string
}

// BacktestResult summarizes equity, risk, fills, and conservation from RunBacktest.
type BacktestResult struct {
	// FinalEquity is the ending portfolio equity in ReportingCurrency.
	FinalEquity string

	// NetExcess is ending equity minus risk-free cash benchmark.
	NetExcess string

	// MaxDrawdown is the peak-to-trough fractional drawdown over the equity curve.
	MaxDrawdown string

	// TradeCount is the number of completed trades.
	TradeCount int

	// FillCount is the number of executed fills.
	FillCount int

	// RejectedCount is the number of rejected orders.
	RejectedCount int

	// ConservationOK reports whether zero-ULP double-entry conservation held throughout.
	ConservationOK bool
}

// CourtVerdict holds the outcome, passed propositions, and receipt JSON from RunCourt.
type CourtVerdict struct {
	// Status is the verdict string such as AUDIT_PASS, AUDIT_FAIL, UNCOUNTED_PASS, or REFUTED.
	Status string

	// PropositionsPassed lists the IDs of passed propositions ("P1".."P4").
	PropositionsPassed []string

	// ReceiptJSON holds the formatted SignedReceiptV2 JSON bytes.
	ReceiptJSON []byte
}

// FormatVerdict formats a CourtVerdict into a human-readable multi-line report.
func FormatVerdict(v CourtVerdict) string {
	if len(v.ReceiptJSON) > 0 {
		var sr forward.SignedReceiptV2
		if err := json.Unmarshal(v.ReceiptJSON, &sr); err == nil {
			return court.FormatVerdict(court.Verdict{
				Status: v.Status, Propositions: sr.Payload.Propositions, Receipt: &sr,
			})
		}
	}
	return fmt.Sprintf("VERDICT: %s | Passed=%v\n", v.Status, v.PropositionsPassed)
}

// RunBacktest executes a deterministic simulation of s using cfg.
func RunBacktest(cfg BacktestConfig, s Strategy) (BacktestResult, error) {
	if s == nil {
		return BacktestResult{}, errors.New("parangsae: nil strategy")
	}
	prep, err := prepareFacadeRun(cfg, "")
	if err != nil {
		return BacktestResult{}, err
	}
	defer func() { _ = prep.factory.Close() }()
	it, _, err := prep.factory.Open(prep.manifestPath, forward.RangeFilter{})
	if err != nil {
		return BacktestResult{}, err
	}
	lp, err := resolveBacktestLiquidity(cfg.LiquidityPolicy)
	if err != nil {
		return BacktestResult{}, err
	}
	runCfg := runtime.RunConfig{
		Mode: runtime.RunModeSimulatedBacktest, Registry: prep.reg, Interner: prep.meta.Interner,
		DefaultRealm: prep.defaultRealm, DefaultSleeveID: "default", InstrumentRealms: prep.instRealms,
		InitialCapital: prep.initCap, ReportingCurrency: prep.reportingCurrency,
		BarInterval: prep.meta.BarInterval, EvalReturnInterval: spec.ReturnInterval1D,
		FillDelayBars: prep.fillDelay, CostStressMultiplier: prep.costStress,
		LiquidityPolicy: lp, MaxParticipationBps: prep.maxPartBps,
	}
	res, err := runtime.Run(context.Background(), runCfg, it, adaptStrategy(s, prep.reg))
	if err != nil {
		return BacktestResult{}, err
	}
	return buildBacktestResult(res, prep.initCap, prep.defaultRealm, prep.reportingCurrency), nil
}

// RunCourt evaluates factory under the Court v2 P1-P4 audit or scratch alpha protocol.
func RunCourt(cfg CourtConfig, factory func() Strategy) (CourtVerdict, error) {
	if factory == nil {
		return CourtVerdict{}, errors.New("parangsae: nil strategy factory")
	}
	if cfg.FillDelayBars > 1 || cfg.CostStressMultiplier > 1 {
		return CourtVerdict{}, errors.New("parangsae: RunCourt forbids non-default FillDelayBars or CostStressMultiplier")
	}
	prep, err := prepareFacadeRun(cfg.BacktestConfig, spec.AssetClass(cfg.AssetClass))
	if err != nil {
		return CourtVerdict{}, err
	}
	defer func() { _ = prep.factory.Close() }()
	trialLog, err := buildScratchTrialLog(cfg.ScratchTrialLogPath)
	if err != nil {
		return CourtVerdict{}, err
	}
	evalInt := spec.ReturnInterval(cfg.EvalReturnInterval)
	if evalInt == "" {
		evalInt = spec.ReturnInterval1D
	}
	req := court.TrialRequest{
		Track: cfg.Track, HypothesisID: cfg.HypothesisID, StrategyID: cfg.StrategyID,
		StrategyFactory: func() runtime.Strategy { return adaptStrategy(factory(), prep.reg) },
		Registry:        prep.reg, FactFactory: prep.factory, DevManifestPath: prep.manifestPath,
		AssetClass: prep.assetClass, DefaultRealm: prep.defaultRealm, InstrumentRealms: prep.instRealms,
		InitialCapital: prep.initCap, ReportingCurrency: prep.reportingCurrency,
		EvalReturnInterval: evalInt, LiquidityPolicy: spec.LiquidityPolicy(cfg.LiquidityPolicy),
		MaxParticipationBps: prep.maxPartBps, BenchmarkID: toSpecID(cfg.BenchmarkID),
		PreregPath: cfg.PreregPath, PreregSHA256: cfg.PreregSHA256, TrialLog: trialLog,
	}
	v, judgeErr := court.Judge(context.Background(), req)
	return convertCourtVerdict(v, judgeErr)
}

func buildScratchTrialLog(path string) (court.TrialLog, error) {
	if strings.TrimSpace(path) == "" {
		return court.TrialLog{}, nil
	}
	return court.ScratchTrialLog(path)
}

func convertCourtVerdict(v court.Verdict, judgeErr error) (CourtVerdict, error) {
	var passed []string
	for _, p := range v.Propositions {
		if p.Passed {
			passed = append(passed, p.ID)
		}
	}
	var receiptBytes []byte
	if v.Receipt != nil {
		receiptBytes, _ = court.MarshalVerdictJSON(v)
	}
	return CourtVerdict{Status: v.Status, PropositionsPassed: passed, ReceiptJSON: receiptBytes}, judgeErr
}

func buildBacktestResult(res runtime.RunResult, initCap map[spec.Realm]map[spec.AssetID]fixed.Int128, defRealm spec.Realm, repCcy spec.AssetID) BacktestResult {
	finalEq := initCap[defRealm][repCcy]
	var netExcess fixed.Int128
	if n := len(res.EquityCurve); n > 0 {
		last := res.EquityCurve[n-1]
		finalEq = last.Equity
		netExcess, _ = last.Equity.Sub(last.RFBenchmark)
	}
	return BacktestResult{
		FinalEquity: finalEq.String(), NetExcess: netExcess.String(),
		MaxDrawdown: computeMaxDrawdown(res.EquityCurve), TradeCount: res.TradeCount,
		FillCount: res.FillCount, RejectedCount: res.RejectedCount, ConservationOK: res.ConservationOK,
	}
}

func computeMaxDrawdown(curve []timeline.EquityPoint) string {
	var peak, maxDD float64
	for _, pt := range curve {
		v, _ := pt.Equity.BigInt().Float64()
		v /= float64(fixed.Scale)
		if v > peak {
			peak = v
		}
		if peak > 0 && v < peak {
			maxDD = max(maxDD, (peak-v)/peak)
		}
	}
	s := strconv.FormatFloat(maxDD, 'f', 6, 64)
	if strings.ContainsRune(s, '.') {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

type preparedRun struct {
	reg               *spec.Registry
	factory           forward.FactIteratorFactory
	manifestPath      string
	meta              forward.ManifestMeta
	assetClass        spec.AssetClass
	defaultRealm      spec.Realm
	instRealms        map[spec.InstrumentID]spec.Realm
	initCap           map[spec.Realm]map[spec.AssetID]fixed.Int128
	reportingCurrency spec.AssetID
	fillDelay         int
	costStress        int
	maxPartBps        fixed.Bps
}

type runSourceBundle struct {
	factory forward.FactIteratorFactory
	path    string
	meta    forward.ManifestMeta
	ac      spec.AssetClass
}

func prepareFacadeRun(cfg BacktestConfig, reqAC spec.AssetClass) (preparedRun, error) {
	hasPath, hasFacts := strings.TrimSpace(cfg.DevManifestPath) != "", len(cfg.Facts) > 0
	if hasPath == hasFacts {
		return preparedRun{}, errors.New("parangsae: specify exactly one of DevManifestPath or Facts")
	}
	reg, err := loadRegistry(cfg.SpecDir)
	if err != nil {
		return preparedRun{}, err
	}
	src, err := openRunSource(cfg, reg, reqAC)
	if err != nil {
		return preparedRun{}, err
	}
	ac, err := resolveAssetClass(reqAC, src.meta, reg)
	if err != nil {
		_ = src.factory.Close()
		return preparedRun{}, err
	}
	src.ac = ac
	out, err := finishPreparedRun(cfg, reg, src)
	if err != nil {
		_ = src.factory.Close()
		return preparedRun{}, err
	}
	return out, nil
}

func finishPreparedRun(cfg BacktestConfig, reg *spec.Registry, src runSourceBundle) (preparedRun, error) {
	initCap, err := parseInitialCapitalMap(cfg.InitialCapital)
	if err != nil {
		return preparedRun{}, err
	}
	instRealms, err := parseInstrumentRealmsMap(cfg.InstrumentRealms)
	if err != nil {
		return preparedRun{}, err
	}
	defRealm, err := resolveDefaultRealm(cfg.DefaultRealm, initCap, src.meta)
	if err != nil {
		return preparedRun{}, err
	}
	repCcy, err := resolveReportingCurrency(cfg.ReportingCurrency, reg, defRealm)
	if err != nil {
		return preparedRun{}, err
	}
	maxPart := cfg.MaxParticipationBps
	if maxPart <= 0 {
		maxPart = 1000
	}
	partBps, err := fixed.NewBps(int64(maxPart))
	if err != nil {
		return preparedRun{}, err
	}
	return preparedRun{
		reg: reg, factory: src.factory, manifestPath: src.path, meta: src.meta, assetClass: src.ac,
		defaultRealm: defRealm, instRealms: instRealms, initCap: initCap,
		reportingCurrency: repCcy, fillDelay: max(1, cfg.FillDelayBars),
		costStress: max(1, cfg.CostStressMultiplier), maxPartBps: partBps,
	}, nil
}

func openRunSource(cfg BacktestConfig, reg *spec.Registry, reqAC spec.AssetClass) (runSourceBundle, error) {
	if p := strings.TrimSpace(cfg.DevManifestPath); p != "" {
		fac := parquet.NewFactIteratorFactory()
		meta, err := fac.InspectManifest(p)
		if err != nil {
			_ = fac.Close()
			return runSourceBundle{}, err
		}
		return runSourceBundle{factory: fac, path: p, meta: meta}, nil
	}
	if !slices.Contains([]string{"1m", "5m", "15m", "1h", "1d"}, cfg.BarInterval) {
		return runSourceBundle{}, fmt.Errorf("parangsae: invalid BarInterval %q", cfg.BarInterval)
	}
	tlFacts, meta, err := buildMemoryDataset(cfg, reg, reqAC)
	if err != nil {
		return runSourceBundle{}, err
	}
	return runSourceBundle{factory: forward.NewMemoryFactIteratorFactory(tlFacts, meta), path: "memory://dev", meta: meta}, nil
}

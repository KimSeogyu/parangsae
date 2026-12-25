package report

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/eval"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrCompareHoldoutForbidden = errors.New("report: Compare operates strictly in UNCOUNTED mode and refuses holdout unlock")

type CompareCandidate struct {
	CLIKey, StrategyID string
	SelectsByFilings   bool
	StrategyFactory    func() runtime.Strategy
	ValidateManifest   func(forward.ManifestMeta) error
	ValidateDevStream  func(forward.ManifestMeta, runtime.FactSource) error
	AssetSpecProvider  spec.AssetSpecProvider
	StrategyCodeSHA256 string
}

type CompareRequest struct {
	Track               string
	AssetClass          spec.AssetClass
	Registry            *spec.Registry
	FactFactory         forward.FactIteratorFactory
	DevManifestPath     string
	DefaultRealm        spec.Realm
	InstrumentRealms    map[spec.InstrumentID]spec.Realm
	InitialCapital      map[spec.Realm]map[spec.AssetID]fixed.Int128
	ReportingCurrency   spec.AssetID
	EvalReturnInterval  spec.ReturnInterval
	LiquidityPolicy     spec.LiquidityPolicy
	MaxParticipationBps fixed.Bps
	BenchmarkID         spec.InstrumentID
	PreregPath          string
	TrialLog            court.TrialLog
	Candidates          []CompareCandidate
}

type CompareRow struct {
	Rank                                  int
	StrategyID, VerdictStatus             string
	FinalEquity, NetExcess, CAGR, WinRate string
	RawSharpe, Sharpe, DSR, MaxDrawdown   string
	TradeCount, FillCount, RejectedCount  int
	EquityCurve                           []timeline.EquityPoint
}

type CompareReport struct {
	Track             string
	AssetClass        spec.AssetClass
	ReportingCurrency spec.AssetID
	BenchmarkID       spec.InstrumentID
	DevManifestSHA256 string
	BenchmarkCurve    []timeline.EquityPoint
	Rows              []CompareRow
}

type compareEvalConfig struct {
	track    string
	interval spec.ReturnInterval
	cal      spec.Calendar
}

func RunCompare(ctx context.Context, req CompareRequest) (CompareReport, error) {
	cfg, devMeta, err := validateCompareRequest(ctx, req)
	if err != nil {
		return CompareReport{}, err
	}
	rows, err := evaluateCompareCandidates(ctx, req, cfg)
	if err != nil {
		return CompareReport{}, err
	}
	sortCompareRows(rows)
	benchCurve, err := ExtractBenchmarkCurve(BenchmarkCurveRequest{
		Factory:      req.FactFactory,
		ManifestPath: req.DevManifestPath,
		BenchmarkID:  req.BenchmarkID,
		Interval:     cfg.interval,
		Calendar:     cfg.cal,
	})
	if err != nil {
		return CompareReport{}, err
	}
	return CompareReport{
		Track:             cfg.track,
		AssetClass:        req.AssetClass,
		ReportingCurrency: req.ReportingCurrency,
		BenchmarkID:       req.BenchmarkID,
		DevManifestSHA256: devMeta.ManifestSHA256,
		BenchmarkCurve:    benchCurve,
		Rows:              rows,
	}, nil
}

func validateCompareRequest(ctx context.Context, req CompareRequest) (compareEvalConfig, forward.ManifestMeta, error) {
	if ctx == nil {
		return compareEvalConfig{}, forward.ManifestMeta{}, fmt.Errorf("%w: nil context", ErrInvalidReportInput)
	}
	if !req.TrialLog.IsZero() && req.TrialLog.IsCanonical() {
		return compareEvalConfig{}, forward.ManifestMeta{}, ErrCompareHoldoutForbidden
	}
	if req.FactFactory == nil || req.Registry == nil || strings.TrimSpace(req.DevManifestPath) == "" {
		return compareEvalConfig{}, forward.ManifestMeta{}, fmt.Errorf("%w: missing FactFactory, Registry, or DevManifestPath", ErrInvalidReportInput)
	}
	if len(req.Candidates) == 0 {
		return compareEvalConfig{}, forward.ManifestMeta{}, fmt.Errorf("%w: at least one candidate required", ErrInvalidReportInput)
	}
	cal, err := assetClassCalendar(req.AssetClass)
	if err != nil {
		return compareEvalConfig{}, forward.ManifestMeta{}, err
	}
	track := req.Track
	if track == "" {
		track = court.TrackAlpha
	}
	interval := req.EvalReturnInterval
	if interval == "" {
		interval = spec.ReturnInterval1D
	}
	devMeta, err := req.FactFactory.InspectManifest(req.DevManifestPath)
	if err != nil {
		return compareEvalConfig{}, forward.ManifestMeta{}, err
	}
	return compareEvalConfig{track: track, interval: interval, cal: cal}, devMeta, nil
}

func evaluateCompareCandidates(ctx context.Context, req CompareRequest, cfg compareEvalConfig) ([]CompareRow, error) {
	rows := make([]CompareRow, 0, len(req.Candidates))
	for _, cand := range req.Candidates {
		if cand.StrategyFactory == nil {
			return nil, fmt.Errorf("%w: candidate %q missing StrategyFactory", ErrInvalidReportInput, resolveCandidateLabel(cand))
		}
		stratID := resolveCandidateLabel(cand)
		verdict, err := court.Judge(ctx, buildCandidateTrialRequest(req, cand, stratID, cfg))
		if err != nil {
			return nil, err
		}
		row, err := buildCompareRow(stratID, verdict, cfg)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func resolveCandidateLabel(cand CompareCandidate) string {
	if s := strings.TrimSpace(cand.StrategyID); s != "" {
		return s
	}
	return strings.TrimSpace(cand.CLIKey)
}

func buildCandidateTrialRequest(req CompareRequest, cand CompareCandidate, stratID string, cfg compareEvalConfig) court.TrialRequest {
	return court.TrialRequest{
		Track:               cfg.track,
		HypothesisID:        "compare_" + stratID,
		StrategyID:          stratID,
		SelectsByFilings:    cand.SelectsByFilings,
		StrategyFactory:     cand.StrategyFactory,
		ValidateManifest:    cand.ValidateManifest,
		ValidateDevStream:   cand.ValidateDevStream,
		AssetSpecProvider:   cand.AssetSpecProvider,
		StrategyCodeSHA256:  cand.StrategyCodeSHA256,
		Registry:            req.Registry,
		FactFactory:         req.FactFactory,
		DevManifestPath:     req.DevManifestPath,
		AssetClass:          req.AssetClass,
		DefaultRealm:        req.DefaultRealm,
		InstrumentRealms:    req.InstrumentRealms,
		InitialCapital:      req.InitialCapital,
		ReportingCurrency:   req.ReportingCurrency,
		EvalReturnInterval:  cfg.interval,
		LiquidityPolicy:     req.LiquidityPolicy,
		MaxParticipationBps: req.MaxParticipationBps,
		BenchmarkID:         req.BenchmarkID,
		PreregPath:          req.PreregPath,
		TrialLog:            req.TrialLog,
		UnlockHoldout:       false,
	}
}

func buildCompareRow(stratID string, v court.Verdict, cfg compareEvalConfig) (CompareRow, error) {
	if stratID == "" && v.Receipt != nil {
		stratID = v.Receipt.Payload.StrategyID
	}
	rawSR, cagr, err := computeRowRawSharpeAndCAGR(v, cfg)
	if err != nil {
		return CompareRow{}, err
	}
	mdd := v.Metrics.MaxDrawdown
	if v.AuditMetrics != nil && v.AuditMetrics.MaxDrawdown != "" {
		mdd = v.AuditMetrics.MaxDrawdown
	}
	return CompareRow{
		StrategyID:    stratID,
		VerdictStatus: v.Status,
		FinalEquity:   v.Metrics.FinalEquity,
		NetExcess:     v.Metrics.NetExcess,
		CAGR:          cagr,
		WinRate:       v.Metrics.WinRate,
		RawSharpe:     rawSR,
		Sharpe:        v.Metrics.Sharpe,
		DSR:           v.Metrics.DSR,
		MaxDrawdown:   mdd,
		TradeCount:    v.Metrics.TradeCount,
		FillCount:     v.Metrics.FillCount,
		RejectedCount: v.RejectedCount,
		EquityCurve:   v.DevEquityCurve,
	}, nil
}

func computeRowRawSharpeAndCAGR(v court.Verdict, cfg compareEvalConfig) (string, string, error) {
	if v.AuditMetrics != nil && v.AuditMetrics.RawAnnualSharpe != "" && v.AuditMetrics.CAGR != "" {
		return v.AuditMetrics.RawAnnualSharpe, v.AuditMetrics.CAGR, nil
	}
	var initCash float64
	if v.Receipt != nil {
		initCash = parseInt128Float(v.Receipt.Payload.InitialCapitalReporting)
	}
	if initCash == 0 && len(v.DevEquityCurve) > 0 {
		initCash = int128ToFloat(v.DevEquityCurve[0].Equity)
	}
	cs := computeCurveStats(v.DevEquityCurve, initCash, cfg.interval, cfg.cal)
	rawStr, err := eval.FormatStatFloat(cs.rawSharpe)
	if err != nil {
		return "", "", err
	}
	cagrStr, err := eval.FormatStatFloat(cs.cagr)
	if err != nil {
		return "", "", err
	}
	if v.AuditMetrics != nil {
		if v.AuditMetrics.RawAnnualSharpe != "" {
			rawStr = v.AuditMetrics.RawAnnualSharpe
		}
		if v.AuditMetrics.CAGR != "" {
			cagrStr = v.AuditMetrics.CAGR
		}
	}
	return rawStr, cagrStr, nil
}

func sortCompareRows(rows []CompareRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		si, sj := parseStatFloat(rows[i].Sharpe), parseStatFloat(rows[j].Sharpe)
		if si != sj {
			return si > sj
		}
		fi, fj := parseInt128Float(rows[i].FinalEquity), parseInt128Float(rows[j].FinalEquity)
		if fi != fj {
			return fi > fj
		}
		return rows[i].StrategyID < rows[j].StrategyID
	})
	for i := range rows {
		rows[i].Rank = i + 1
	}
}

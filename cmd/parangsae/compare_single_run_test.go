package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/report"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
)

func etfEqualWeightAuditRequest(t *testing.T, manifestPath string) court.TrialRequest {
	t.Helper()
	desc, ok := lookupStrategyByCLIKey("etf_equal_weight")
	if !ok {
		t.Fatal("missing etf_equal_weight")
	}
	reg, err := loadCLIRegistry("spec/markets", false)
	if err != nil {
		t.Fatal(err)
	}
	realm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDKRX, AccountID: "default"}
	initCash, err := fixed.Int128FromInt(100_000_000)
	if err != nil {
		t.Fatal(err)
	}
	fac := parquet.NewFactIteratorFactory()
	t.Cleanup(func() { _ = fac.Close() })
	return court.TrialRequest{
		Track:               court.TrackBetaAudit,
		HypothesisID:        "compare_etf_equal_weight",
		StrategyID:          desc.StrategyID,
		StrategyFactory:     desc.Factory,
		ValidateManifest:    desc.ValidateManifest,
		ValidateDevStream:   desc.ValidateDevStream,
		Registry:            reg,
		FactFactory:         fac,
		DevManifestPath:     manifestPath,
		AssetClass:          spec.AssetKRXEquity,
		DefaultRealm:        realm,
		InitialCapital:      map[spec.Realm]map[spec.AssetID]fixed.Int128{realm: {spec.AssetKRW: initCash}},
		ReportingCurrency:   spec.AssetKRW,
		EvalReturnInterval:  spec.ReturnInterval1D,
		LiquidityPolicy:     spec.LiquidityAuto,
		MaxParticipationBps: fixed.MustBps(1000),
	}
}

func TestCompareRunsEachStrategyOnlyAsOftenAsItsVerdictNeeds(t *testing.T) {
	t.Parallel()
	manifest := buildWave1CETFManifest(t, filepath.Join(t.TempDir(), "etf_ds"))
	req := etfEqualWeightAuditRequest(t, manifest)
	newStrategy := req.StrategyFactory
	strategiesBuilt := 0
	req.StrategyFactory = func() runtime.Strategy {
		strategiesBuilt++
		return newStrategy()
	}
	v, err := court.Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	neededByVerdict := strategiesBuilt
	strategiesBuilt = 0
	compReq := report.CompareRequest{
		Track:               req.Track,
		AssetClass:          req.AssetClass,
		Registry:            req.Registry,
		FactFactory:         req.FactFactory,
		DevManifestPath:     req.DevManifestPath,
		DefaultRealm:        req.DefaultRealm,
		InitialCapital:      req.InitialCapital,
		ReportingCurrency:   req.ReportingCurrency,
		EvalReturnInterval:  req.EvalReturnInterval,
		LiquidityPolicy:     req.LiquidityPolicy,
		MaxParticipationBps: req.MaxParticipationBps,
		Candidates: []report.CompareCandidate{{
			CLIKey:            "etf_equal_weight",
			StrategyID:        req.StrategyID,
			StrategyFactory:   req.StrategyFactory,
			ValidateManifest:  req.ValidateManifest,
			ValidateDevStream: req.ValidateDevStream,
		}},
	}
	rep, err := report.RunCompare(context.Background(), compReq)
	if err != nil {
		t.Fatal(err)
	}
	if strategiesBuilt != neededByVerdict {
		t.Errorf("compare ran the strategy %d times, its verdict needs %d", strategiesBuilt, neededByVerdict)
	}
	if len(rep.Rows) != 1 || rep.Rows[0].FinalEquity != v.Metrics.FinalEquity {
		t.Errorf("compared final equity %+v, want %s", rep.Rows, v.Metrics.FinalEquity)
	}
}

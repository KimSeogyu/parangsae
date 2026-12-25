package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/runtime"
)

func TestCourtTearsheetShowsTheJudgedRunWithoutRunningTheStrategyAgain(t *testing.T) {
	t.Parallel()
	manifest := buildWave1CETFManifest(t, filepath.Join(t.TempDir(), "etf_ds"))
	req := etfEqualWeightAuditRequest(t, manifest)
	newStrategy := req.StrategyFactory
	strategiesBuilt := 0
	req.StrategyFactory = func() runtime.Strategy {
		strategiesBuilt++
		return newStrategy()
	}
	verdict, err := court.Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = req.FactFactory.Close() }()
	strategiesBuilt = 0
	out := filepath.Join(t.TempDir(), "tearsheet.html")
	if err := writeCourtTearsheetHTML(req, verdict, out); err != nil {
		t.Fatal(err)
	}
	if strategiesBuilt != 0 {
		t.Errorf("writing the tearsheet ran the strategy %d more times after the verdict", strategiesBuilt)
	}
	if len(wp6FileBytes(t, out)) == 0 {
		t.Error("the tearsheet is empty")
	}
}

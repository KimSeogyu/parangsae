package main

import (
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
)

func TestCourtTearsheetShowsTheJudgedRunWithoutRunningTheStrategyAgain(t *testing.T) {
	t.Parallel()
	stream, dataSHA, err := LoadStreamJSONL(buildWave1CETFStreamFile(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	req := etfEqualWeightAuditRequest(t, stream, dataSHA)
	newStrategy := req.StrategyFactory
	strategiesBuilt := 0
	req.StrategyFactory = func() engine.Strategy {
		strategiesBuilt++
		return newStrategy()
	}
	verdict, err := court.Judge(req)
	if err != nil {
		t.Fatal(err)
	}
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

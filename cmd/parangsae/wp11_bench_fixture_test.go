package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

var wp11BenchFixtureDirFlag = flag.String("benchfixture", "", "directory to write the synthetic full-P3 court bench workload into (scripts/verify.sh bench)")

const wp11BenchFixturePrereg = "# Preregistration: wp11 synthetic full-P3 bench workload\n- Strategy: etf_cta (default params)\n- Universe: synthetic KRX_ETF 200010..200050\n- Dev Window: 2022-01-03 to 2024-12-30 (Holdout 2025-01-01+ sealed)\n- Purpose: exercise every P3 fragility run for court timing; not a research hypothesis.\n"

func wp11BenchFixtureSpec(t testing.TB) wp11SynthSpec {
	t.Helper()
	cal := wp9KRXCal()
	var sessions []wp11OracleDate
	for d := wp11MustOracleDate(t, "2022-01-03"); d.key() <= 20241230; d = d.addDays(1) {
		if cal.IsTradingDay(d.timeline()) {
			sessions = append(sessions, d)
		}
	}
	return wp11SynthSpec{
		sessions: sessions,
		seed:     20220103,
		minVol:   50_000,
		maxVol:   500_000,
		driftBps: 12,
		noiseBps: 150,
		symbols: []wp11SynthSymbol{
			{code: "200010", market: "KRX_ETF", basePx: 10_000},
			{code: "200020", market: "KRX_ETF", basePx: 20_000},
			{code: "200030", market: "KRX_ETF", basePx: 30_000},
			{code: "200040", market: "KRX_ETF", basePx: 40_000},
			{code: "200050", market: "KRX_ETF", basePx: 50_000},
		},
	}
}

func wp11WriteBenchFixture(t testing.TB, dir string) (string, string) {
	t.Helper()
	dsDir := filepath.Join(dir, "bench_p3")
	manifest := wp11WriteSynthParquet(t, dsDir, filepath.Join(dsDir, "manifest.json"), wp11BenchFixtureSpec(t), spec.AssetKRXEquity)
	prereg := filepath.Join(dir, "prereg_bench_p3.md")
	if err := os.WriteFile(prereg, []byte(wp11BenchFixturePrereg), 0o600); err != nil {
		t.Fatal(err)
	}
	return manifest, prereg
}

func TestWP11BenchFixtureExercisesEveryP3Run(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if out := strings.TrimSpace(*wp11BenchFixtureDirFlag); out != "" {
		dir = out
	}
	manifest, prereg := wp11WriteBenchFixture(t, dir)
	scratch := t.TempDir()
	receiptPath := filepath.Join(scratch, "receipt.json")
	code := run([]string{
		"court",
		"--strategy", "etf_cta",
		"--asset-class", "KRX_EQUITY",
		"--spec-dir", "../../spec/markets",
		"--dev-manifest", manifest,
		"--prereg", prereg,
		"--hypothesis", "wp11_bench_p3",
		"--initial-capital", "KRW:100000000",
		"--reporting-currency", "KRW",
		"--scratch-trial-log", filepath.Join(scratch, "trials.jsonl"),
		"--receipt-out", receiptPath,
	})
	if code != 0 && code != 1 && code != 4 {
		t.Fatalf("court exited %d", code)
	}
	receipt := wp11DecodeJSONWithNumbers(t, wp11MustReadFile(t, receiptPath))
	payload, _ := receipt["payload"].(map[string]any)
	props, _ := payload["propositions"].([]any)
	if len(props) < 3 {
		t.Fatalf("receipt has %d propositions", len(props))
	}
	p3, ok := props[2].(map[string]any)
	if !ok {
		t.Fatalf("receipt P3 is %T, want an object", props[2])
	}
	summary, ok := p3["summary"].(string)
	if !ok {
		t.Fatalf("receipt P3 summary is %T, want a string", p3["summary"])
	}
	for _, reached := range []string{"survives", "+1bar(", "2x_cost(", "drop_top1("} {
		if !strings.Contains(summary, reached) {
			t.Fatalf("bench fixture P3 summary %q lacks %q", summary, reached)
		}
	}
	t.Logf("bench fixture P3: %s %v", summary, p3["counterexample"])
}

package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/report"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
)

func writeTestPrereg(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "prereg.md")
	if err := os.WriteFile(path, []byte("# Liquidity policy per track\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCourtLiquidityPolicyFollowsTheTrack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifest := buildWave1CETFManifest(t, filepath.Join(dir, "etf_ds"))
	prereg := writeTestPrereg(t, dir)
	const recordedETFLP = `"liquidity_policy": "etf_lp"`
	for _, tc := range []struct {
		name, track, policy string
		wantETFLP           bool
	}{
		{"alpha_auto", "alpha", "auto", false},
		{"beta_auto", "beta_audit", "auto", true},
		{"beta_capped", "beta_audit", "volume_cap", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := filepath.Join(dir, tc.name+".json")
			run([]string{
				"court", "--strategy=etf_equal_weight", "--asset-class=KRX_EQUITY", "--track=" + tc.track,
				"--liquidity-policy=" + tc.policy, "--hypothesis=H", "--prereg=" + prereg, "--dev-manifest=" + manifest,
				"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
				"--scratch-trial-log=" + filepath.Join(dir, tc.name+".jsonl"), "--receipt-out=" + receipt,
			})
			raw, err := os.ReadFile(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(string(raw), recordedETFLP); got != tc.wantETFLP {
				t.Errorf("receipt records etf_lp = %v, want %v", got, tc.wantETFLP)
			}
		})
	}
}

func TestAlphaRunsRefuseETFLPBeforeRecordingATrial(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifest := buildWave1CETFManifest(t, filepath.Join(dir, "etf_ds"))
	scratch := filepath.Join(dir, "trials.jsonl")
	common := []string{
		"--asset-class=KRX_EQUITY", "--track=alpha", "--liquidity-policy=etf_lp", "--dev-manifest=" + manifest,
		"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
		"--prereg=" + writeTestPrereg(t, dir), "--scratch-trial-log=" + scratch,
	}
	for name, args := range map[string][]string{
		"court":   {"court", "--strategy=etf_equal_weight", "--hypothesis=H"},
		"compare": {"compare", "--strategies=etf_equal_weight"},
	} {
		t.Run(name, func(t *testing.T) {
			if rc := run(append(args, common...)); rc != 2 {
				t.Errorf("exit = %d, want 2", rc)
			}
			if _, err := os.Stat(scratch); !os.IsNotExist(err) {
				t.Errorf("a refused run must not record a trial, stat err = %v", err)
			}
		})
	}
}

func TestCompareLiquidityPolicyFollowsTheTrack(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifest := buildWave1CETFManifest(t, filepath.Join(dir, "etf_ds"))
	for _, track := range []string{"alpha", "beta_audit"} {
		t.Run(track, func(t *testing.T) {
			cf, err := parseCompareFlags([]string{
				"--strategies=etf_equal_weight", "--asset-class=KRX_EQUITY", "--track=" + track,
				"--dev-manifest=" + manifest, "--initial-capital=KRW:100000000", "--reporting-currency=KRW",
			})
			if err != nil {
				t.Fatal(err)
			}
			fac := parquet.NewFactIteratorFactory()
			defer func() { _ = fac.Close() }()
			req, code := buildCompareRequest(cf, []string{"etf_equal_weight"}, fac, slog.New(slog.DiscardHandler))
			if code != 0 {
				t.Fatalf("exit = %d, want 0", code)
			}
			rep, err := report.RunCompare(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if len(rep.Rows) != 1 || rep.Rows[0].TradeCount == 0 {
				t.Fatalf("expected valid compare row, got %+v", rep.Rows)
			}
		})
	}
}

package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/report"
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
	stream := buildWave1CETFStreamFile(t, dir)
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
				"court", "--strategy=etf_equal_weight", "--market=KRX_ETF", "--track=" + tc.track, "--liquidity-policy=" + tc.policy,
				"--hypothesis=H", "--prereg=" + prereg, "--stream=" + stream,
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
	stream := buildWave1CETFStreamFile(t, dir)
	scratch := filepath.Join(dir, "trials.jsonl")
	common := []string{
		"--market=KRX_ETF", "--track=alpha", "--liquidity-policy=etf_lp", "--stream=" + stream,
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
	stream := buildWave1CETFStreamFile(t, t.TempDir())
	for track, want := range map[string]string{"alpha": "", "beta_audit": "etf_lp"} {
		t.Run(track, func(t *testing.T) {
			cf, err := parseCompareFlags([]string{"--strategies=etf_equal_weight", "--market=KRX_ETF", "--track=" + track, "--stream=" + stream})
			if err != nil {
				t.Fatal(err)
			}
			req, code := buildCompareRequest(cf, []string{"etf_equal_weight"}, slog.New(slog.DiscardHandler))
			if code != 0 {
				t.Fatalf("exit = %d, want 0", code)
			}
			rep, err := report.Compare(req)
			if err != nil {
				t.Fatal(err)
			}
			if got := rep.Rows[0].Verdict.Provenance.Config.LiquidityPolicy; got != want {
				t.Errorf("judged liquidity_policy = %q, want %q", got, want)
			}
		})
	}
}

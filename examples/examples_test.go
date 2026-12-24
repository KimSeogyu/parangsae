package examples_test

import (
	"os/exec"
	"strings"
	"testing"
)

func TestExamplesRunCleanly(t *testing.T) {
	cases := []struct {
		dir      string
		wantText string
	}{
		{dir: "./sma_crossover", wantText: "VERDICT:"},
		{dir: "./etf_rebalance", wantText: "VERDICT: AUDIT_PASS"},
		{dir: "./split_and_dividend", wantText: "bought 1000 shares, hold 4000, profit with the dividend 23699.975\nVERDICT: AUDIT_PASS"},
	}
	for _, tc := range cases {
		t.Run(tc.dir, func(t *testing.T) {
			cmd := exec.Command("go", "run", tc.dir)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("go run %s failed: %v\n%s", tc.dir, err, string(out))
			}
			if !strings.Contains(string(out), tc.wantText) {
				t.Fatalf("output for %s missing %q:\n%s", tc.dir, tc.wantText, string(out))
			}
		})
	}
}

package examples_test

import (
	"os/exec"
	"strings"
	"testing"
)

func runExampleDir(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run %s failed: %v\n%s", dir, err, string(out))
	}
	return string(out)
}

func TestExamplesRunAndPassAudit(t *testing.T) {
	for _, tc := range []struct {
		dir      string
		contains []string
	}{
		{dir: "etf_rebalance", contains: []string{"FinalEquity=", "VERDICT: AUDIT_PASS", "[TRUE ] P1:", "[TRUE ] P2:", "[TRUE ] P3:", "[TRUE ] P4:"}},
		{dir: "sma_crossover", contains: []string{"FinalEquity=", "VERDICT: AUDIT_PASS", "[TRUE ] P1:", "[TRUE ] P2:", "[TRUE ] P3:", "[TRUE ] P4:"}},
		{dir: "split_and_dividend", contains: []string{"bought 1000 shares, hold 4000", "VERDICT: AUDIT_PASS", "[TRUE ] P1:", "[TRUE ] P2:", "[TRUE ] P3:", "[TRUE ] P4:"}},
		{dir: "crypto_funding_carry", contains: []string{"FinalEquity=", "VERDICT: AUDIT_PASS", "[TRUE ] P1:", "[TRUE ] P2:", "[TRUE ] P3:", "[TRUE ] P4:"}},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			out := runExampleDir(t, tc.dir)
			for _, want := range tc.contains {
				if !strings.Contains(out, want) {
					t.Fatalf("example %s missing %q in output:\n%s", tc.dir, want, out)
				}
			}
		})
	}
}

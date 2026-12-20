package archcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoArchitecturePolicyAndZeroComments(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}
	policyPath := filepath.Join(root, "spec", "arch", "ArchitecturePolicy.tla")
	violations, err := CheckRepo(root, "parangsae", policyPath)
	if err != nil {
		t.Fatalf("CheckRepo failed: %v", err)
	}
	if len(violations) > 0 {
		var sb strings.Builder
		for _, v := range violations {
			sb.WriteString(v.String())
			sb.WriteByte('\n')
		}
		t.Fatalf("architecture policy violations:\n%s", sb.String())
	}
}

func TestPlantedViolationsAreCaught(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}
	policyBytes, err := os.ReadFile(filepath.Join(root, "spec", "arch", "ArchitecturePolicy.tla"))
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	cases := []struct {
		name     string
		relPath  string
		src      string
		wantRule string
	}{
		{
			name:     "float_in_fixed",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nfunc Bad(x float64) float64 { return x * 1.5 }\n",
			wantRule: "no_float",
		},
		{
			name:     "unsafe_in_ledger",
			relPath:  "internal/ledger/bad.go",
			src:      "package ledger\nimport \"unsafe\"\nfunc Bad(p *int) uintptr { return uintptr(unsafe.Pointer(p)) }\n",
			wantRule: "forbid_unsafe",
		},
		{
			name:     "net_in_engine",
			relPath:  "internal/engine/bad.go",
			src:      "package engine\nimport \"net/http\"\nvar _ = http.MethodGet\n",
			wantRule: "effect_net",
		},
		{
			name:     "process_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"os/exec\"\nvar _ = exec.ErrNotFound\n",
			wantRule: "effect_process",
		},
		{
			name:     "disallowed_dep_fixed_on_eval",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport \"parangsae/internal/eval\"\nvar _ = eval.X\n",
			wantRule: "disallowed_dep",
		},
		{
			name:     "comment_in_prod",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\n// forbidden comment\nvar X = 1\n",
			wantRule: "zero_comments",
		},
		{
			name:     "testing_in_prod",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport \"testing\"\nfunc Bad(_ *testing.T) {}\n",
			wantRule: "prod_no_testing",
		},
		{
			name:     "fortest_hook_in_prod",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nfunc ForTestReset() {}\n",
			wantRule: "prod_no_fortest",
		},
		{
			name:     "causal_literal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"parangsae/internal/timeline\"\nfunc Bad() timeline.Causal[int] { return timeline.Causal[int]{} }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "env_in_broker",
			relPath:  "internal/broker/bad.go",
			src:      "package broker\nimport \"os\"\nfunc Bad() string { return os.Getenv(\"KIS_APP_KEY\") }\n",
			wantRule: "effect_env",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			writeTemp(t, tmp, "go.mod", "module parangsae\n\ngo 1.27\n")
			writeTemp(t, tmp, "spec/arch/ArchitecturePolicy.tla", string(policyBytes))
			writeTemp(t, tmp, "internal/eval/stub.go", "package eval\nvar X = 1\n")
			writeTemp(t, tmp, "internal/timeline/stub.go", "package timeline\ntype Causal[T any] struct{ v T }\n")
			writeTemp(t, tmp, tc.relPath, tc.src)
			violations, err := CheckRepo(tmp, "parangsae", filepath.Join(tmp, "spec/arch/ArchitecturePolicy.tla"))
			if err != nil {
				t.Fatalf("CheckRepo error: %v", err)
			}
			found := false
			for _, v := range violations {
				if v.Rule == tc.wantRule {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected rule %q to fire, got %v", tc.wantRule, violations)
			}
		})
	}
}

func writeTemp(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

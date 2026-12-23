package archcheck

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtDepsTempGOMODCACHEResolutionAndNoFloat(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}
	policyBytes, err := os.ReadFile(filepath.Join(root, "spec", "arch", "ArchitecturePolicy.tla"))
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}

	modCache := t.TempDir()
	t.Setenv("GOMODCACHE", modCache)

	writeTemp(t, modCache, "example.com/safeext@v1.0.0/go.mod", "module example.com/safeext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/safeext@v1.0.0/safe.go", "package safeext\ntype Tick struct { PriceTicks int64; Symbol string }\nfunc NewTick(sym string, ticks int64) Tick { return Tick{PriceTicks: ticks, Symbol: sym} }\n")

	writeTemp(t, modCache, "example.com/floatext@v1.2.3/go.mod", "module example.com/floatext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/floatext@v1.2.3/sub/quote.go", "package sub\ntype Quote struct { Price float64 }\nfunc Mid() float64 { return 1.5 }\n")

	t.Run("safe_external_dep_in_no_float_module_passes", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/safeext v1.0.0\n")
		writeTemp(t, tmp, "spec/arch/ArchitecturePolicy.tla", string(policyBytes))
		writeTemp(t, tmp, "internal/broker/ok.go", "package broker\nimport \"example.com/safeext\"\nfunc Build() safeext.Tick { return safeext.NewTick(\"AAPL\", 100) }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/ArchitecturePolicy.tla"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations, got %v", violations)
		}
	})

	t.Run("float_external_dep_in_no_float_module_rejected", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/floatext v1.2.3\n")
		writeTemp(t, tmp, "spec/arch/ArchitecturePolicy.tla", string(policyBytes))
		writeTemp(t, tmp, "internal/broker/bad.go", "package broker\nimport \"example.com/floatext/sub\"\nfunc Bad() sub.Quote { return sub.Quote{} }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/ArchitecturePolicy.tla"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "no_float")
	})

	t.Run("float_external_dep_in_float_allowed_module_passes", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/floatext v1.2.3\n")
		writeTemp(t, tmp, "spec/arch/ArchitecturePolicy.tla", string(policyBytes))
		writeTemp(t, tmp, "strategy/ok.go", "package strategy\nimport \"example.com/floatext/sub\"\nfunc Ok() float64 { _ = sub.Quote{}; return sub.Mid() }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/ArchitecturePolicy.tla"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations, got %v", violations)
		}
	})
}

func TestExtDepsPolicyViolations(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}
	policyBytes, err := os.ReadFile(filepath.Join(root, "spec", "arch", "ArchitecturePolicy.tla"))
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}

	modCache := t.TempDir()
	t.Setenv("GOMODCACHE", modCache)
	writeTemp(t, modCache, "example.com/procext@v1.0.0/go.mod", "module example.com/procext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/procext@v1.0.0/run.go", "package procext\nimport \"os/exec\"\nfunc Run() error { return exec.ErrNotFound }\n")

	t.Run("local_replace_forbidden", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nreplace example.com/safeext => ../local-escape\n")
		writeTemp(t, tmp, "spec/arch/ArchitecturePolicy.tla", string(policyBytes))
		writeTemp(t, tmp, "internal/fixed/ok.go", "package fixed\nvar X = 1\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/ArchitecturePolicy.tla"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_local_replace")
	})

	t.Run("disallowed_external_module_in_gomod_forbidden", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire github.com/mattn/go-sqlite3 v1.14.0\n")
		writeTemp(t, tmp, "spec/arch/ArchitecturePolicy.tla", string(policyBytes))
		writeTemp(t, tmp, "internal/fixed/ok.go", "package fixed\nvar X = 1\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/ArchitecturePolicy.tla"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_ext_dep")
	})

	t.Run("external_module_using_os_exec_forbidden", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/procext v1.0.0\n")
		writeTemp(t, tmp, "spec/arch/ArchitecturePolicy.tla", string(policyBytes))
		writeTemp(t, tmp, "internal/broker/bad.go", "package broker\nimport \"example.com/procext\"\nfunc Bad() error { return procext.Run() }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/ArchitecturePolicy.tla"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_ext_dep")
	})
}

func assertHasRule(t *testing.T, violations []Violation, wantRule string) {
	t.Helper()
	for _, v := range violations {
		if v.Rule == wantRule {
			return
		}
	}
	t.Fatalf("expected rule %q to fire, got %v", wantRule, violations)
}

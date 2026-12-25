package archcheck

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func buildPolicyJSONWithExt(t *testing.T, extraExt []string, extraImporters map[string][]string) string {
	t.Helper()
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}
	rawBytes, err := os.ReadFile(filepath.Join(root, "spec", "arch", "policy.json"))
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	var raw rawPolicyJSON
	if err := json.Unmarshal(rawBytes, &raw); err != nil {
		t.Fatalf("unmarshal policy: %v", err)
	}
	raw.AllowedExtModules = append(raw.AllowedExtModules, extraExt...)
	if raw.AllowedExtImporters == nil {
		raw.AllowedExtImporters = make(map[string][]string)
	}
	for mod, exts := range extraImporters {
		raw.AllowedExtImporters[mod] = append(raw.AllowedExtImporters[mod], exts...)
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		t.Fatalf("marshal policy: %v", err)
	}
	return string(out)
}

func TestExtDepsTempGOMODCACHEResolutionAndNoFloat(t *testing.T) {
	policySrc := buildPolicyJSONWithExt(
		t,
		[]string{"example.com/safeext", "example.com/floatext"},
		map[string][]string{
			"internal/venue/kis": {"example.com/safeext", "example.com/floatext"},
			"internal/signal":    {"example.com/floatext"},
		},
	)

	modCache := t.TempDir()
	t.Setenv("GOMODCACHE", modCache)

	writeTemp(t, modCache, "example.com/safeext@v1.0.0/go.mod", "module example.com/safeext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/safeext@v1.0.0/safe.go", "package safeext\ntype Tick struct { PriceTicks int64; Symbol string }\nfunc NewTick(sym string, ticks int64) Tick { return Tick{PriceTicks: ticks, Symbol: sym} }\n")

	writeTemp(t, modCache, "example.com/floatext@v1.2.3/go.mod", "module example.com/floatext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/floatext@v1.2.3/sub/quote.go", "package sub\ntype Quote struct { Price float64 }\nfunc Mid() float64 { return 1.5 }\n")

	t.Run("safe_external_dep_in_no_float_module_passes", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/safeext v1.0.0\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/venue/kis/ok.go", "package kis\nimport \"example.com/safeext\"\nfunc Build() safeext.Tick { return safeext.NewTick(\"AAPL\", 100) }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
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
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/venue/kis/bad.go", "package kis\nimport \"example.com/floatext/sub\"\nfunc Bad() sub.Quote { return sub.Quote{} }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "no_float")
	})

	t.Run("float_external_dep_in_float_allowed_module_passes", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/floatext v1.2.3\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/signal/ok.go", "package signal\nimport \"example.com/floatext/sub\"\nfunc Ok() float64 { _ = sub.Quote{}; return sub.Mid() }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations, got %v", violations)
		}
	})
}

func TestExtDepsPolicyViolations(t *testing.T) {
	policySrc := buildPolicyJSONWithExt(
		t,
		[]string{"example.com/procext", "example.com/safeext", "example.com/unsafext"},
		map[string][]string{
			"internal/venue/kis": {"example.com/procext", "example.com/safeext", "example.com/unsafext"},
		},
	)

	modCache := t.TempDir()
	t.Setenv("GOMODCACHE", modCache)
	writeTemp(t, modCache, "example.com/procext@v1.0.0/go.mod", "module example.com/procext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/procext@v1.0.0/run.go", "package procext\nimport \"os/exec\"\nfunc Run() error { return exec.ErrNotFound }\n")
	writeTemp(t, modCache, "example.com/safeext@v1.0.0/go.mod", "module example.com/safeext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/safeext@v1.0.0/safe.go", "package safeext\nfunc Ok() int { return 1 }\n")
	writeTemp(t, modCache, "example.com/unsafext@v1.0.0/go.mod", "module example.com/unsafext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/unsafext@v1.0.0/use.go", "package unsafext\nimport (\n\t\"reflect\"\n\t\"unsafe\"\n)\nfunc SizeOfInt() uintptr { return unsafe.Sizeof(int(0)) + uintptr(reflect.Int) }\n")

	t.Run("local_replace_forbidden", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nreplace example.com/safeext => ../local-escape\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/fixed/ok.go", "package fixed\nvar X = 1\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_local_replace")
	})

	t.Run("disallowed_external_module_in_gomod_forbidden", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire github.com/mattn/go-sqlite3 v1.14.0\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/fixed/ok.go", "package fixed\nvar X = 1\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_ext_dep")
	})

	t.Run("unlisted_external_module_in_gomod_forbidden", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/unlisted v1.0.0\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/fixed/ok.go", "package fixed\nvar X = 1\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_ext_dep")
	})

	t.Run("unlisted_external_import_forbidden", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "vendor/example.com/unlisted/x.go", "package unlisted\nvar X = 1\n")
		writeTemp(t, tmp, "internal/venue/kis/bad.go", "package kis\nimport \"example.com/unlisted\"\nvar _ = unlisted.X\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_ext_dep")
	})

	t.Run("unauthorized_importer_module_forbidden", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/safeext v1.0.0\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/fixed/bad.go", "package fixed\nimport \"example.com/safeext\"\nfunc Bad() int { return safeext.Ok() }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_ext_dep")
	})

	t.Run("external_module_using_os_exec_forbidden", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/procext v1.0.0\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/venue/kis/bad.go", "package kis\nimport \"example.com/procext\"\nfunc Bad() error { return procext.Run() }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_ext_dep")
	})

	t.Run("external_unsafe_and_reflect_allowed", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/unsafext v1.0.0\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/venue/kis/ok.go", "package kis\nimport \"example.com/unsafext\"\nfunc Ok() uintptr { return unsafext.SizeOfInt() }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations, got %v", violations)
		}
	})

	t.Run("first_party_unsafe_and_reflect_blocked", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n")
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/venue/kis/bad.go", "package kis\nimport (\n\t\"reflect\"\n\t\"unsafe\"\n)\nfunc Bad(x *int) uintptr { return unsafe.Sizeof(*x) + uintptr(reflect.Int) }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertHasRule(t, violations, "forbid_unsafe")
		assertHasRule(t, violations, "forbid_reflect")
	})
}

func TestExtDepsTransitiveNetEnforcement(t *testing.T) {
	extMods := []string{
		"example.com/uuidlike",
		"example.com/passivehttp",
		"example.com/netext",
		"example.com/httpext",
		"example.com/wrapnet",
	}
	policySrc := buildPolicyJSONWithExt(
		t,
		extMods,
		map[string][]string{
			"internal/fixed":     extMods,
			"internal/venue/kis": extMods,
		},
	)

	modCache := t.TempDir()
	t.Setenv("GOMODCACHE", modCache)
	writeTemp(t, modCache, "example.com/uuidlike@v1.0.0/go.mod", "module example.com/uuidlike\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/uuidlike@v1.0.0/node_net.go", "package uuidlike\nimport \"net\"\nfunc Node() int { ifaces, _ := net.Interfaces(); return len(ifaces) }\n")

	writeTemp(t, modCache, "example.com/passivehttp@v1.0.0/go.mod", "module example.com/passivehttp\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/passivehttp@v1.0.0/http.go", "package passivehttp\nimport \"net/http\"\nfunc Wrap(w http.ResponseWriter, r *http.Request) bool { return w != nil && r != nil && r.Method == http.MethodGet }\n")

	writeTemp(t, modCache, "example.com/netext@v1.0.0/go.mod", "module example.com/netext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/netext@v1.0.0/dial.go", "package netext\nimport \"net\"\nfunc Open() error { c, err := net.Dial(\"tcp\", \"127.0.0.1:80\"); if c != nil { _ = c.Close() }; return err }\n")

	writeTemp(t, modCache, "example.com/httpext@v1.0.0/go.mod", "module example.com/httpext\n\ngo 1.27\n")
	writeTemp(t, modCache, "example.com/httpext@v1.0.0/client.go", "package httpext\nimport \"net/http\"\nfunc Fetch(u string) error { req, err := http.NewRequest(http.MethodGet, u, nil); if err != nil { return err }; resp, err := (&http.Client{}).Do(req); if resp != nil { _ = resp.Body.Close() }; return err }\n")

	writeTemp(t, modCache, "example.com/wrapnet@v1.0.0/go.mod", "module example.com/wrapnet\n\ngo 1.27\n\nrequire example.com/netext v1.0.0\n")
	writeTemp(t, modCache, "example.com/wrapnet@v1.0.0/wrap.go", "package wrapnet\nimport \"example.com/netext\"\nfunc Run() error { return netext.Open() }\n")

	goModReq := "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire (\n\texample.com/uuidlike v1.0.0\n\texample.com/passivehttp v1.0.0\n\texample.com/netext v1.0.0\n\texample.com/httpext v1.0.0\n\texample.com/wrapnet v1.0.0\n)\n"

	t.Run("node_net_style_interfaces_passes_without_net_effect", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", goModReq)
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/fixed/ok.go", "package fixed\nimport \"example.com/uuidlike\"\nfunc Ok() int { return uuidlike.Node() }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations, got %v", violations)
		}
	})

	t.Run("passive_http_types_and_consts_pass_without_net_effect", func(t *testing.T) {
		tmp := t.TempDir()
		writeTemp(t, tmp, "go.mod", goModReq)
		writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
		writeTemp(t, tmp, "internal/fixed/ok.go", "package fixed\nimport \"example.com/passivehttp\"\nfunc Ok() bool { return passivehttp.Wrap(nil, nil) }\n")

		violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		if len(violations) != 0 {
			t.Fatalf("expected 0 violations, got %v", violations)
		}
	})

	for _, tc := range []struct {
		name    string
		relPath string
		src     string
		wantOK  bool
	}{
		{
			name:    "direct_net_dial_external_requires_net_effect",
			relPath: "internal/fixed/bad.go",
			src:     "package fixed\nimport \"example.com/netext\"\nfunc Bad() error { return netext.Open() }\n",
			wantOK:  false,
		},
		{
			name:    "direct_http_external_requires_net_effect",
			relPath: "internal/fixed/bad.go",
			src:     "package fixed\nimport \"example.com/httpext\"\nfunc Bad() error { return httpext.Fetch(\"https://example.com\") }\n",
			wantOK:  false,
		},
		{
			name:    "transitive_net_external_requires_net_effect",
			relPath: "internal/fixed/bad.go",
			src:     "package fixed\nimport \"example.com/wrapnet\"\nfunc Bad() error { return wrapnet.Run() }\n",
			wantOK:  false,
		},
		{
			name:    "blank_import_net_external_requires_net_effect",
			relPath: "internal/fixed/bad.go",
			src:     "package fixed\nimport _ \"example.com/netext\"\nvar X = 1\n",
			wantOK:  false,
		},
		{
			name:    "net_external_in_net_allowed_module_passes",
			relPath: "internal/venue/kis/ok.go",
			src:     "package kis\nimport \"example.com/netext\"\nfunc Ok() error { return netext.Open() }\n",
			wantOK:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			writeTemp(t, tmp, "go.mod", goModReq)
			writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
			writeTemp(t, tmp, tc.relPath, tc.src)

			violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
			if err != nil {
				t.Fatalf("CheckRepo error: %v", err)
			}
			if tc.wantOK {
				if len(violations) != 0 {
					t.Fatalf("expected 0 violations, got %v", violations)
				}
				return
			}
			assertHasRule(t, violations, "effect_market_net")
		})
	}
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

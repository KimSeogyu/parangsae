package archcheck

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testEngineStubSrc = `package engine

type HoldoutUnlockToken struct{ PreregSHA256 string }
type HoldoutSession struct{}

func NewHoldoutUnlockToken(p, h string) (*HoldoutUnlockToken, error) {
	return &HoldoutUnlockToken{PreregSHA256: p}, nil
}

func (t *HoldoutUnlockToken) OpenSession(p, h string) (*HoldoutSession, error) {
	return &HoldoutSession{}, nil
}

func (s *HoldoutSession) Close() {}

type RunConfig struct {
	FillDelayBars  int
	AllowHoldout   bool
	UnlockToken    *HoldoutUnlockToken
	HoldoutSession *HoldoutSession
}

func (c *RunConfig) AuthorizeHoldout(s *HoldoutSession) {
	c.AllowHoldout = true
	c.HoldoutSession = s
}

func AuthorizeHoldout(c *RunConfig, s *HoldoutSession) {
	c.AllowHoldout = true
	c.HoldoutSession = s
}
`

func TestRepoArchitecturePolicyAndZeroComments(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}
	policyPath := filepath.Join(root, "spec", "arch", "policy.json")
	violations, err := CheckRepo(root, "github.com/KimSeogyu/parangsae", policyPath)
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

func TestParsePolicyValidation(t *testing.T) {
	validJSON := `{
  "modules": ["internal/secrets", "a", "b", "c"],
  "float_allowed": ["a"],
  "allowed_dependencies": [["a", "b"], ["b", "c"]],
  "allowed_effects": [["internal/secrets", "env"]],
  "allowed_capability_callers": [["b", "live_order_submit"]],
  "allowed_ext_modules": ["example.com/ext"],
  "allowed_ext_importers": {"a": ["example.com/ext/sub"]},
  "no_clock_wall_modules": ["a"]
}`

	p, err := ParsePolicy(validJSON)
	if err != nil {
		t.Fatalf("ParsePolicy failed on valid JSON policy: %v", err)
	}
	if len(p.Modules) != 4 || p.Modules["ghost/mod"] {
		t.Fatalf("unexpected Modules parsed: %+v", p.Modules)
	}
	if p.AllowedEff["cmd"]["env"] || p.AllowedEff["a"]["process"] || !p.AllowedEff["internal/secrets"]["env"] {
		t.Fatalf("unexpected AllowedEffects parsed: %+v", p.AllowedEff)
	}
	if !p.AllowedExtModules["example.com/ext"] || len(p.AllowedExtImporters["a"]) != 1 || !p.NoClockWallModules["a"] {
		t.Fatalf("unexpected v2 policy fields parsed: ext=%+v importers=%+v clock=%+v", p.AllowedExtModules, p.AllowedExtImporters, p.NoClockWallModules)
	}

	badPolicies := []struct {
		name    string
		src     string
		wantSub string
	}{
		{
			name:    "unknown_field",
			src:     `{"modules": ["a"], "unknown_key": true}`,
			wantSub: "parse policy json",
		},
		{
			name:    "trailing_data",
			src:     `{"modules": ["a"]} {"extra": 1}`,
			wantSub: "trailing data",
		},
		{
			name:    "malformed_pair",
			src:     `{"modules": ["a", "b"], "allowed_dependencies": [["a"]]}`,
			wantSub: "2-element pair",
		},
		{
			name:    "three_hop_cycle",
			src:     `{"modules": ["a", "b", "c"], "allowed_dependencies": [["a", "b"], ["b", "c"], ["c", "a"]]}`,
			wantSub: "dependency cycle",
		},
		{
			name:    "self_dependency",
			src:     `{"modules": ["a"], "allowed_dependencies": [["a", "a"]]}`,
			wantSub: "self-dependency",
		},
		{
			name:    "process_effect_forbidden",
			src:     `{"modules": ["a"], "allowed_effects": [["a", "process"]]}`,
			wantSub: "process effect",
		},
		{
			name:    "env_outside_secrets_forbidden",
			src:     `{"modules": ["internal/secrets", "cmd"], "allowed_effects": [["cmd", "env"]]}`,
			wantSub: "internal/secrets is the sole allowed owner",
		},
		{
			name:    "unknown_module_in_float_allowed",
			src:     `{"modules": ["a"], "float_allowed": ["ghost"]}`,
			wantSub: "unknown module",
		},
		{
			name:    "allowed_ext_modules_empty_string",
			src:     `{"modules": ["a"], "allowed_ext_modules": [""]}`,
			wantSub: "empty module path",
		},
		{
			name:    "allowed_ext_modules_cgo",
			src:     `{"modules": ["a"], "allowed_ext_modules": ["C"]}`,
			wantSub: "forbidden module",
		},
		{
			name:    "allowed_ext_modules_disallowed_cgo_module",
			src:     `{"modules": ["a"], "allowed_ext_modules": ["github.com/mattn/go-sqlite3"]}`,
			wantSub: "forbidden module",
		},
		{
			name:    "allowed_ext_importers_unknown_module",
			src:     `{"modules": ["a"], "allowed_ext_modules": ["example.com/ext"], "allowed_ext_importers": {"ghost": ["example.com/ext"]}}`,
			wantSub: "unknown module",
		},
		{
			name:    "allowed_ext_importers_empty_slice",
			src:     `{"modules": ["a"], "allowed_ext_modules": ["example.com/ext"], "allowed_ext_importers": {"a": []}}`,
			wantSub: "must be non-empty",
		},
		{
			name:    "allowed_ext_importers_unapproved_prefix",
			src:     `{"modules": ["a"], "allowed_ext_modules": ["example.com/ext"], "allowed_ext_importers": {"a": ["example.com/other"]}}`,
			wantSub: "unapproved external module",
		},
		{
			name:    "allowed_ext_importers_empty_path",
			src:     `{"modules": ["a"], "allowed_ext_modules": ["example.com/ext"], "allowed_ext_importers": {"a": [""]}}`,
			wantSub: "empty path",
		},
		{
			name:    "no_clock_wall_modules_unknown_module",
			src:     `{"modules": ["a"], "no_clock_wall_modules": ["ghost"]}`,
			wantSub: "unknown module",
		},
	}
	for _, tc := range badPolicies {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParsePolicy(tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %v", tc.wantSub, err)
			}
		})
	}
}

func TestCleanConstructsPass(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}
	policyBytes, err := os.ReadFile(filepath.Join(root, "spec", "arch", "policy.json"))
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	tmp := t.TempDir()
	writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n")
	writeTemp(t, tmp, "spec/arch/policy.json", string(policyBytes))
	writeTemp(t, tmp, "internal/eval/stub.go", "package eval\ntype Report struct { Name string; Sharpe float64 }\nfunc Build() Report { return Report{Name: \"ok\", Sharpe: 1.5} }\n")
	writeTemp(t, tmp, "internal/fixed/rec.go", "package fixed\ntype Node struct { Next *Node; Kids []Node; Val int64 }\ntype Iter interface { Next() Iter; Val() int64 }\n")
	writeTemp(t, tmp, "internal/timeline/stub.go", "package timeline\ntype Causal[T any] struct{ v T }\n")
	writeTemp(t, tmp, "internal/pit/ok.go", "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\ntype Wrap struct { X int; C timeline.Causal[int] }\nfunc Ok(c timeline.Causal[int]) ([]timeline.Causal[int], *timeline.Causal[int], Wrap) {\n\tvar buf []timeline.Causal[int]\n\tvar ptr *timeline.Causal[int]\n\tbuf = append(buf, c)\n\treturn buf, ptr, Wrap{X: 1, C: c}\n}\n")
	writeTemp(t, tmp, "internal/engine/stub.go", testEngineStubSrc)
	writeTemp(t, tmp, "internal/court/ok.go", "package court\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Ok() engine.RunConfig {\n\ttok, _ := engine.NewHoldoutUnlockToken(\"sha\", \"H1\")\n\tsess, _ := tok.OpenSession(\"sha\", \"H1\")\n\tdefer sess.Close()\n\tvar cfg engine.RunConfig\n\tcfg.FillDelayBars = 1\n\tcfg.AuthorizeHoldout(sess)\n\treturn cfg\n}\n")
	writeTemp(t, tmp, "internal/ingest/get.go", "package ingest\nimport (\n\t\"context\"\n\t\"net/http\"\n)\nfunc Ok(ctx context.Context, r *http.Request) (*http.Response, error) {\n\treq, _ := http.NewRequestWithContext(ctx, http.MethodGet, \"https://example.com\", nil)\n\t_ = r.Method != http.MethodGet\n\tc := &http.Client{Transport: &http.Transport{}}\n\treturn c.Do(req)\n}\n")
	writeTemp(t, tmp, "cmd/parangsae/ok.go", "package main\nimport (\n\t\"github.com/KimSeogyu/parangsae/internal/engine\"\n\t\"github.com/KimSeogyu/parangsae/internal/eval\"\n)\nfunc main() {\n\tr := eval.Build()\n\tcfg := engine.RunConfig{FillDelayBars: 1}\n\t_ = r.Name\n\t_ = cfg.FillDelayBars\n}\n")

	violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
	if err != nil {
		t.Fatalf("CheckRepo error: %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("expected 0 violations on clean constructs, got %v", violations)
	}
}

func TestPlantedViolationsAreCaught(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}
	policyBytes, err := os.ReadFile(filepath.Join(root, "spec", "arch", "policy.json"))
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
			name:     "parse_float_tuple_in_fixed",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport \"strconv\"\nfunc Bad(s string) error { _, err := strconv.ParseFloat(s, 64); return err }\n",
			wantRule: "no_float",
		},
		{
			name:     "float_signature_in_fixed",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport (\n\t\"math\"\n\t\"reflect\"\n)\nvar _ = reflect.ValueOf(math.Sqrt)\n",
			wantRule: "no_float",
		},
		{
			name:     "sql_null_float64_struct_in_fixed",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport \"database/sql\"\nvar _ sql.NullFloat64\n",
			wantRule: "no_float",
		},
		{
			name:     "float_interface_in_fixed",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\ntype Scorer interface { Score() float64 }\n",
			wantRule: "no_float",
		},
		{
			name:     "recursive_float_struct_in_fixed",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\ntype Node struct { Next *Node; Weight float64 }\nvar _ Node\n",
			wantRule: "no_float",
		},
		{
			name:     "named_non_struct_float_from_eval_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/eval\"\nvar _ eval.Score\n",
			wantRule: "no_float",
		},
		{
			name:     "float_field_access_on_exempt_struct_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/eval\"\nfunc Bad(r eval.Report) any { return r.Sharpe }\n",
			wantRule: "no_float",
		},
		{
			name:     "dot_import_in_prod",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport . \"strconv\"\nvar _ = IntSize\n",
			wantRule: "forbid_dot_import",
		},
		{
			name:     "dot_import_in_test",
			relPath:  "internal/fixed/bad_test.go",
			src:      "package fixed\nimport . \"testing\"\nfunc TestX(_ *T) {}\n",
			wantRule: "forbid_dot_import",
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
			name:     "crypto_tls_in_engine",
			relPath:  "internal/engine/bad.go",
			src:      "package engine\nimport \"crypto/tls\"\nvar _ = tls.VersionTLS13\n",
			wantRule: "effect_net",
		},
		{
			name:     "syscall_socket_in_engine",
			relPath:  "internal/engine/bad.go",
			src:      "package engine\nimport \"syscall\"\nvar _ = syscall.Socket\n",
			wantRule: "effect_net",
		},
		{
			name:     "process_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"os/exec\"\nvar _ = exec.ErrNotFound\n",
			wantRule: "effect_process",
		},
		{
			name:     "syscall_forkexec_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"syscall\"\nvar _ = syscall.ForkExec\n",
			wantRule: "effect_process",
		},
		{
			name:     "env_in_broker",
			relPath:  "internal/broker/bad.go",
			src:      "package broker\nimport \"os\"\nfunc Bad() string { return os.Getenv(\"KIS_APP_KEY\") }\n",
			wantRule: "effect_env",
		},
		{
			name:     "user_home_dir_in_broker",
			relPath:  "internal/broker/bad.go",
			src:      "package broker\nimport \"os\"\nfunc Bad() (string, error) { return os.UserHomeDir() }\n",
			wantRule: "effect_env",
		},
		{
			name:     "env_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"os\"\nfunc Bad() string { return os.Getenv(\"HOME\") }\n",
			wantRule: "effect_env",
		},
		{
			name:     "open_root_in_broker",
			relPath:  "internal/broker/bad.go",
			src:      "package broker\nimport \"os\"\nfunc Bad() (*os.Root, error) { return os.OpenRoot(\".\") }\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "syscall_open_in_secrets",
			relPath:  "internal/secrets/bad.go",
			src:      "package secrets\nimport \"syscall\"\nvar _ = syscall.Open\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "new_request_post_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"context\"\n\t\"net/http\"\n)\nfunc Bad(ctx context.Context) (*http.Request, error) {\n\treturn http.NewRequestWithContext(ctx, http.MethodPost, \"https://example.com\", nil)\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "new_request_func_alias_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nvar _ = http.NewRequestWithContext\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "client_post_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(c *http.Client) error { _, err := c.Post(\"https://example.com\", \"text/plain\", nil); return err }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "http_request_literal_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nvar _ = http.Request{Method: http.MethodGet}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "http_request_method_assign_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(r *http.Request) { r.Method = http.MethodPost }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "http_request_method_addrof_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(r *http.Request) *string { return &r.Method }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "raw_tls_dial_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"crypto/tls\"\nvar _ = tls.Dial\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "cmd_new_holdout_unlock_token",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Bad() error { _, err := engine.NewHoldoutUnlockToken(\"sha\", \"H1\"); return err }\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_runconfig_allow_holdout_literal",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nvar _ = engine.RunConfig{AllowHoldout: true}\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_runconfig_unlock_token_assign",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Bad() { var c engine.RunConfig; c.UnlockToken = nil; _ = c }\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_runconfig_holdout_session_select",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Bad(c engine.RunConfig) any { return c.HoldoutSession }\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_holdout_token_type_reference",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nvar _ *engine.HoldoutUnlockToken\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_holdout_session_type_reference",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nvar _ *engine.HoldoutSession\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_positional_runconfig_literal",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nvar _ = engine.RunConfig{1, true, nil, nil}\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_defined_runconfig_type_bypass",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\ntype myCfg engine.RunConfig\nvar _ = myCfg{1, true, nil, nil}\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "disallowed_dep_fixed_on_eval",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport \"github.com/KimSeogyu/parangsae/internal/eval\"\nvar _ = eval.X\n",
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
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad() timeline.Causal[int] { return timeline.Causal[int]{} }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "type_aliased_causal_literal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\ntype C[T any] = timeline.Causal[T]\nfunc Bad() C[int] { return C[int]{} }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "new_request_non_nil_body_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"net/http\"\n\t\"strings\"\n)\nfunc Bad() (*http.Request, error) {\n\treturn http.NewRequest(http.MethodGet, \"https://example.com\", strings.NewReader(\"x\"))\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "new_request_with_context_non_nil_body_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"bytes\"\n\t\"context\"\n\t\"net/http\"\n)\nfunc Bad(ctx context.Context) (*http.Request, error) {\n\treturn http.NewRequestWithContext(ctx, http.MethodGet, \"https://example.com\", bytes.NewReader(nil))\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "new_request_typed_nil_reader_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"io\"\n\t\"net/http\"\n)\nfunc Bad() (*http.Request, error) {\n\tvar body io.Reader\n\treturn http.NewRequest(http.MethodGet, \"https://example.com\", body)\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "json_unmarshal_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"encoding/json\"\n\t\"net/http\"\n)\nfunc Bad(req *http.Request) error {\n\treturn json.Unmarshal([]byte(`{\"Method\":\"POST\"}`), req)\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "json_decoder_decode_nested_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"encoding/json\"\n\t\"io\"\n\t\"net/http\"\n)\ntype reqWrap struct{ R *http.Request }\nfunc Bad(r io.Reader, req *http.Request) error {\n\tw := reqWrap{R: req}\n\treturn json.NewDecoder(r).Decode(&w)\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "reflect_valueof_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"net/http\"\n\t\"reflect\"\n)\nfunc Bad(req *http.Request) {\n\treflect.ValueOf(req).Elem().FieldByName(\"Method\").SetString(\"POST\")\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "http_request_body_assign_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"io\"\n\t\"net/http\"\n\t\"strings\"\n)\nfunc Bad(req *http.Request) {\n\treq.Body = io.NopCloser(strings.NewReader(\"x\"))\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "http_request_getbody_assign_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(req *http.Request) {\n\treq.GetBody = nil\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "http_request_body_addrof_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"io\"\n\t\"net/http\"\n)\nfunc Bad(req *http.Request) *io.ReadCloser {\n\treturn &req.Body\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "os_copyfs_in_broker",
			relPath:  "internal/broker/bad.go",
			src:      "package broker\nimport \"os\"\nfunc Bad() error { return os.CopyFS(\"/tmp/out\", os.DirFS(\".\")) }\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "os_tempdir_in_broker",
			relPath:  "internal/broker/bad.go",
			src:      "package broker\nimport \"os\"\nfunc Bad() string { return os.TempDir() }\n",
			wantRule: "effect_env",
		},
		{
			name:     "os_user_import_in_broker",
			relPath:  "internal/broker/bad.go",
			src:      "package broker\nimport \"os/user\"\nvar _ = user.Current\n",
			wantRule: "effect_env",
		},
		{
			name:     "http_proxy_from_environment_call_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(req *http.Request) error { _, err := http.ProxyFromEnvironment(req); return err }\n",
			wantRule: "effect_env",
		},
		{
			name:     "http_proxy_from_environment_funcval_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nvar _ = &http.Transport{Proxy: http.ProxyFromEnvironment}\n",
			wantRule: "effect_env",
		},
		{
			name:     "causal_zero_var_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad() timeline.Causal[int] { var z timeline.Causal[int]; return z }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "causal_nested_struct_zero_var_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\ntype wrap struct{ C timeline.Causal[int] }\nfunc Bad() wrap { var z wrap; return z }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "causal_array_zero_var_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nvar _ [1]timeline.Causal[int]\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "causal_new_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad() *timeline.Causal[int] { return new(timeline.Causal[int]) }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "causal_nested_struct_omitted_field_literal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\ntype wrap struct { X int; C timeline.Causal[int] }\nvar _ = wrap{X: 1}\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "causal_json_unmarshal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport (\n\t\"encoding/json\"\n\t\"github.com/KimSeogyu/parangsae/internal/timeline\"\n)\nfunc Bad(p *timeline.Causal[int]) error { return json.Unmarshal([]byte(`{}`), p) }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "causal_json_decode_slice_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport (\n\t\"encoding/json\"\n\t\"io\"\n\t\"github.com/KimSeogyu/parangsae/internal/timeline\"\n)\nfunc Bad(r io.Reader) error {\n\tvar s []timeline.Causal[int]\n\treturn json.NewDecoder(r).Decode(&s)\n}\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "causal_reflect_valueof_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport (\n\t\"github.com/KimSeogyu/parangsae/internal/timeline\"\n\t\"reflect\"\n)\nfunc Bad(p *timeline.Causal[int]) any { return reflect.ValueOf(p) }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "cmd_runconfig_authorize_holdout_method",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Bad() { var c engine.RunConfig; c.AuthorizeHoldout(nil) }\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_engine_authorize_holdout_func",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Bad() { var c engine.RunConfig; engine.AuthorizeHoldout(&c, nil) }\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_json_unmarshal_runconfig",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport (\n\t\"encoding/json\"\n\t\"github.com/KimSeogyu/parangsae/internal/engine\"\n)\nfunc Bad() engine.RunConfig {\n\tvar c engine.RunConfig\n\t_ = json.Unmarshal([]byte(`{\"AllowHoldout\":true}`), &c)\n\treturn c\n}\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_json_unmarshal_new_runconfig",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport (\n\t\"encoding/json\"\n\t\"github.com/KimSeogyu/parangsae/internal/engine\"\n)\nfunc Bad() *engine.RunConfig {\n\tp := new(engine.RunConfig)\n\t_ = json.Unmarshal([]byte(`{\"AllowHoldout\":true}`), p)\n\treturn p\n}\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_json_decode_wrapped_runconfig",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport (\n\t\"encoding/json\"\n\t\"io\"\n\t\"github.com/KimSeogyu/parangsae/internal/engine\"\n)\ntype cfgWrap struct{ C engine.RunConfig }\nfunc Bad(r io.Reader) error {\n\tvar w cfgWrap\n\treturn json.NewDecoder(r).Decode(&w)\n}\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "cmd_reflect_valueof_runconfig",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport (\n\t\"github.com/KimSeogyu/parangsae/internal/engine\"\n\t\"reflect\"\n)\nfunc Bad() {\n\tvar c engine.RunConfig\n\treflect.ValueOf(&c).Elem().FieldByName(\"AllowHoldout\").SetBool(true)\n}\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "aliased_unmarshal_any_cast_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"encoding/json\"\n\t\"net/http\"\n)\nfunc Bad(req *http.Request) error {\n\tfn := json.Unmarshal\n\treturn fn([]byte(`{\"Method\":\"POST\"}`), any(req))\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "reflect_typefor_causal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport (\n\t\"github.com/KimSeogyu/parangsae/internal/timeline\"\n\t\"reflect\"\n)\nfunc Bad() any { return reflect.New(reflect.TypeFor[timeline.Causal[int]]()) }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "indirect_reflect_valueof_func_slice_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport (\n\t\"net/http\"\n\t\"reflect\"\n)\nfunc Bad(req *http.Request) {\n\tfns := []func(any) reflect.Value{reflect.ValueOf}\n\tfns[0](req).Elem().FieldByName(\"Method\").SetString(\"POST\")\n}\n",
			wantRule: "forbid_reflect",
		},
		{
			name:     "local_interface_decode_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"encoding/json\"\n\t\"io\"\n\t\"net/http\"\n)\nfunc Bad(r io.Reader, req *http.Request) error {\n\tvar dec interface{ Decode(any) error } = json.NewDecoder(r)\n\treturn dec.Decode(req)\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "any_slice_boxed_http_request_decode_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\n\t\"encoding/json\"\n\t\"io\"\n\t\"net/http\"\n)\nfunc Bad(r io.Reader, req *http.Request) error {\n\tvar dec interface{ Decode(any) error } = json.NewDecoder(r)\n\tbox := []any{req}\n\treturn dec.Decode(box[0])\n}\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "local_interface_decode_runconfig_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport (\n\t\"encoding/json\"\n\t\"io\"\n\t\"github.com/KimSeogyu/parangsae/internal/engine\"\n)\nfunc Bad(r io.Reader) engine.RunConfig {\n\tvar dec interface{ Decode(any) error } = json.NewDecoder(r)\n\tvar c engine.RunConfig\n\t_ = dec.Decode(&c)\n\treturn c\n}\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "generic_type_param_decode_runconfig_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport (\n\t\"encoding/json\"\n\t\"io\"\n\t\"github.com/KimSeogyu/parangsae/internal/engine\"\n)\nfunc sneaky[T any](r io.Reader, v T) error {\n\tvar dec interface{ Decode(any) error } = json.NewDecoder(r)\n\treturn dec.Decode(v)\n}\nfunc Bad(r io.Reader) engine.RunConfig {\n\tvar c engine.RunConfig\n\t_ = sneaky(r, &c)\n\treturn c\n}\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "local_interface_decode_causal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport (\n\t\"encoding/json\"\n\t\"io\"\n\t\"github.com/KimSeogyu/parangsae/internal/timeline\"\n)\nfunc Bad(r io.Reader, p *timeline.Causal[int]) error {\n\tvar dec interface{ Decode(any) error } = json.NewDecoder(r)\n\treturn dec.Decode(p)\n}\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "make_causal_slice_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad() timeline.Causal[int] { return make([]timeline.Causal[int], 1)[0] }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "make_causal_zero_len_cap_slice_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad() timeline.Causal[int] { s := make([]timeline.Causal[int], 0, 1); return s[:1][0] }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "make_holdout_token_slice_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Bad() int { return len(make([]engine.HoldoutUnlockToken, 1)) }\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "make_causal_map_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad() any { return len(make(map[int]timeline.Causal[int])) }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "make_causal_chan_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad() any { return len(make(chan timeline.Causal[int], 1)) }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "type_assert_comma_ok_causal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad() timeline.Causal[int] { var x any; c, _ := x.(timeline.Causal[int]); return c }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "type_assert_single_causal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad(x any) timeline.Causal[int] { return x.(timeline.Causal[int]) }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "type_switch_causal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad(x any) { switch x.(type) { case timeline.Causal[int]: } }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "type_switch_assign_ptr_causal_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad(x any) { switch v := x.(type) { case *timeline.Causal[int]: _ = v } }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "type_assert_comma_ok_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad() { var x any; r, _ := x.(http.Request); _ = r }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "type_assert_ptr_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(x any) *http.Request { r, _ := x.(*http.Request); return r }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "type_switch_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(x any) { switch x.(type) { case http.Request: } }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "short_var_deref_copy_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(req *http.Request) { r := *req; _ = r }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "zero_var_http_request_in_ingest",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nvar _ http.Request\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "type_assert_comma_ok_holdout_token_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Bad() { var x any; tok, _ := x.(engine.HoldoutUnlockToken); _ = tok }\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "type_assert_comma_ok_runconfig_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Bad() { var x any; cfg, _ := x.(engine.RunConfig); _ = cfg }\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "type_switch_runconfig_in_cmd",
			relPath:  "cmd/parangsae/bad.go",
			src:      "package main\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Bad(x any) { switch x.(type) { case engine.RunConfig: } }\n",
			wantRule: "cap_holdout_read",
		},
		{
			name:     "clear_causal_slice_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad(s []timeline.Causal[int]) { clear(s) }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "defined_causal_parenthesized_type_assert_outside_timeline",
			relPath:  "internal/pit/bad.go",
			src:      "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\ntype myCausal timeline.Causal[int]\nfunc Bad() myCausal { var x any; c, _ := x.((myCausal)); return c }\n",
			wantRule: "causal_sealed",
		},
		{
			name:     "http_transport_dial_context_field_assign",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\"context\"; \"net\"; \"net/http\")\nfunc Bad(tr *http.Transport) { tr.DialContext = func(context.Context, string, string) (net.Conn, error) { return nil, nil } }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "http_transport_dial_field_literal",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\"net\"; \"net/http\")\nfunc Bad() *http.Transport { return &http.Transport{Dial: func(string, string) (net.Conn, error) { return nil, nil }} }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "http_transport_dial_tls_context_value_select",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(tr http.Transport) bool { return tr.DialTLSContext == nil }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "http_transport_dial_tls_select",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/http\"\nfunc Bad(tr *http.Transport) bool { return tr.DialTLS == nil }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "tls_client_reference",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\"crypto/tls\"; \"net\")\nfunc Bad(c net.Conn) *tls.Conn { return tls.Client(c, nil) }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "net_rpc_dial_http",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/rpc\"\nfunc Bad() { _, _ = rpc.DialHTTP(\"tcp\", \"127.0.0.1:1234\") }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "net_smtp_dial",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport \"net/smtp\"\nfunc Bad() { _, _ = smtp.Dial(\"127.0.0.1:25\") }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "os_file_chmod_without_fs_write",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport \"os\"\nfunc Bad(p string) error { f, err := os.Open(p); if err != nil { return err }; defer f.Close(); return f.Chmod(0o644) }\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "os_root_writefile_without_fs_write",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport \"os\"\nfunc Bad(r *os.Root) error { return r.WriteFile(\"x\", []byte(\"y\"), 0o644) }\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "defined_http_transport_dial_context",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\"context\"; \"net\"; \"net/http\")\ntype myTr http.Transport\nfunc Bad(tr *http.Transport) { mt := (*myTr)(tr); mt.DialContext = func(ctx context.Context, n, a string) (net.Conn, error) { return nil, nil } }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "net_dialer_via_local_interface",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\"context\"; \"net\")\ntype rawDialer interface { DialContext(context.Context, string, string) (net.Conn, error) }\nfunc Bad() { var d rawDialer = &net.Dialer{}; _, _ = d.DialContext(context.Background(), \"tcp\", \"127.0.0.1:80\") }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "tls_dialer_via_local_interface",
			relPath:  "internal/ingest/bad.go",
			src:      "package ingest\nimport (\"context\"; \"crypto/tls\"; \"net\")\ntype rawDialer interface { DialContext(context.Context, string, string) (net.Conn, error) }\nfunc Bad() { var d rawDialer = &tls.Dialer{}; _, _ = d.DialContext(context.Background(), \"tcp\", \"127.0.0.1:443\") }\n",
			wantRule: "cap_live_order_submit",
		},
		{
			name:     "os_file_chmod_via_interface",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport \"os\"\ntype chmodder interface { Chmod(os.FileMode) error }\nfunc Bad(p string) error { f, err := os.Open(p); if err != nil { return err }; defer f.Close(); var c chmodder = f; return c.Chmod(0o644) }\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "os_file_chmod_via_reader_assert",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport (\"io\"; \"os\")\ntype chmodder interface { Chmod(os.FileMode) error }\nfunc Bad(p string) error { f, err := os.Open(p); if err != nil { return err }; defer f.Close(); var r io.Reader = f; return r.(chmodder).Chmod(0o644) }\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "interproc_io_reader_to_chmodder",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport (\"io\"; \"os\")\ntype chmodder interface { Chmod(os.FileMode) error }\nfunc Bad(r io.Reader) error { return r.(chmodder).Chmod(0o644) }\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "interproc_io_reader_to_os_file",
			relPath:  "internal/fixed/bad.go",
			src:      "package fixed\nimport (\"io\"; \"os\")\nfunc Bad(r io.Reader) error { return r.(*os.File).Chmod(0o644) }\n",
			wantRule: "effect_fs_write",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n")
			writeTemp(t, tmp, "spec/arch/policy.json", string(policyBytes))
			writeTemp(t, tmp, "internal/eval/stub.go", "package eval\nvar X = 1\ntype Score float64\ntype Report struct { Name string; Sharpe float64 }\n")
			writeTemp(t, tmp, "internal/timeline/stub.go", "package timeline\ntype Causal[T any] struct{ v T }\n")
			writeTemp(t, tmp, "internal/engine/stub.go", testEngineStubSrc)
			writeTemp(t, tmp, tc.relPath, tc.src)
			violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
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

const testTimelineStubSrc = `package timeline

type Causal[T any] struct{ v T }

func (Causal[T]) CausalMarker() {}

func SealFact[T any](v T) Causal[T] { return Causal[T]{v: v} }

func SealDerived[T any](v T) Causal[T] { return Causal[T]{v: v} }
`

const testVendorUnixStubSrc = `package unix

type Xucred struct{ Uid uint32 }

const (
	SOL_LOCAL      = 0
	LOCAL_PEERCRED = 1
)

func GetsockoptXucred(fd, level, opt int) (*Xucred, error) { return &Xucred{}, nil }

func Socket(domain, typ, proto int) (int, error) { return 0, nil }
`

func mutateTestPolicy(t *testing.T, fn func(*rawPolicyJSON)) string {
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
	if fn != nil {
		fn(&raw)
	}
	out, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		t.Fatalf("marshal policy: %v", err)
	}
	return string(out)
}

func checkTempRepo(t *testing.T, policySrc string, files map[string]string) []Violation {
	t.Helper()
	tmp := t.TempDir()
	writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n")
	writeTemp(t, tmp, "spec/arch/policy.json", policySrc)
	defaults := map[string]string{
		"internal/timeline/stub.go": testTimelineStubSrc,
		"internal/event/stub.go":    "package event\ntype LazyPattern struct{}\n",
		"internal/engine/stub.go":   testEngineStubSrc,
	}
	for rel, src := range defaults {
		if _, overridden := files[rel]; !overridden {
			writeTemp(t, tmp, rel, src)
		}
	}
	for rel, src := range files {
		writeTemp(t, tmp, rel, src)
	}
	violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
	if err != nil {
		t.Fatalf("CheckRepo error: %v", err)
	}
	return violations
}

func assertNoViolations(t *testing.T, violations []Violation) {
	t.Helper()
	if len(violations) != 0 {
		t.Fatalf("expected 0 violations, got %v", violations)
	}
}

func assertViolationRule(t *testing.T, violations []Violation, wantRule string) {
	t.Helper()
	for _, v := range violations {
		if v.Rule == wantRule {
			return
		}
	}
	t.Fatalf("expected rule %q to fire, got %v", wantRule, violations)
}

func TestNoClockWallGuards(t *testing.T) {
	policySrc := mutateTestPolicy(t, nil)
	cases := []struct {
		name     string
		files    map[string]string
		wantRule string
	}{
		{
			name:     "time_now_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nimport \"time\"\nfunc Bad() time.Time { return time.Now() }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "time_since_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nimport \"time\"\nfunc Bad(t time.Time) time.Duration { return time.Since(t) }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "time_until_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nimport \"time\"\nfunc Bad(t time.Time) time.Duration { return time.Until(t) }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "math_rand_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nimport \"math/rand\"\nfunc Bad() int { return rand.Intn(10) }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "math_rand_v2_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nimport \"math/rand/v2\"\nfunc Bad() int { return rand.IntN(10) }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "crypto_rand_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nimport \"crypto/rand\"\nfunc Bad(b []byte) (int, error) { return rand.Read(b) }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "uninitialized_var_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nvar count int\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "non_pure_init_call_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nfunc makeVal() int { return 1 }\nvar x = makeVal()\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "closure_in_composite_lit_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nvar fns = []func() int{func() int { return 1 }}\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "mutated_map_var_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\nvar tbl = map[string]int{\"a\": 1}\nfunc Bad() { tbl[\"b\"] = 2 }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "address_of_var_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\ntype cfg struct{ X int }\nvar c = cfg{X: 1}\nfunc Bad() *cfg { return &c }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "mutating_ptr_method_in_fixed",
			files:    map[string]string{"internal/fixed/bad.go": "package fixed\ntype cal struct{ x int }\nfunc (c *cal) set(v int) { c.x = v }\nvar k = cal{x: 1}\nfunc Bad() { k.set(2) }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "strategy_os_import_blocked",
			files:    map[string]string{"cmd/parangsae/strategy_bad.go": "package main\nimport \"os\"\nvar _ = os.PathSeparator\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "strategy_net_import_blocked",
			files:    map[string]string{"cmd/parangsae/strategy_bad.go": "package main\nimport \"net\"\nvar _ = net.IPv4len\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "strategy_net_http_import_blocked",
			files:    map[string]string{"cmd/parangsae/strategy_bad.go": "package main\nimport \"net/http\"\nvar _ = http.MethodGet\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "strategy_init_func_blocked",
			files:    map[string]string{"cmd/parangsae/strategy_bad.go": "package main\nfunc init() {}\n"},
			wantRule: "no_clock_wall",
		},
		{
			name:     "strategy_time_now_blocked",
			files:    map[string]string{"cmd/parangsae/strategy_bad.go": "package main\nimport \"time\"\nfunc Bad() time.Time { return time.Now() }\n"},
			wantRule: "no_clock_wall",
		},
		{
			name: "strategy_var_mutated_by_non_strategy_file",
			files: map[string]string{
				"cmd/parangsae/strategy_s.go": "package main\nvar weights = map[string]int{\"SPY\": 1}\n",
				"cmd/parangsae/main.go":       "package main\nfunc main() { weights[\"QQQ\"] = 2 }\n",
			},
			wantRule: "no_clock_wall",
		},
		{
			name: "non_strategy_cmd_file_allowed",
			files: map[string]string{
				"cmd/parangsae/main.go": "package main\nimport (\n\t\"fmt\"\n\t\"net/http\"\n\t\"os\"\n\t\"time\"\n)\nvar runs int\nfunc init() {}\nfunc main() {\n\truns++\n\t_, _ = fmt.Fprintln(os.Stdout, time.Now().Unix(), http.MethodGet, runs)\n}\n",
			},
		},
		{
			name:  "errors_new_var_allowed",
			files: map[string]string{"internal/fixed/ok.go": "package fixed\nimport \"errors\"\nvar ErrBad = errors.New(\"bad\")\n"},
		},
		{
			name:  "build_prefixed_init_allowed",
			files: map[string]string{"internal/fixed/ok.go": "package fixed\nfunc buildCal() map[int]bool { return map[int]bool{1: true} }\nvar cal = buildCal()\n"},
		},
		{
			name: "order_independent_cross_file_var_allowed",
			files: map[string]string{
				"internal/fixed/a.go": "package fixed\nvar first = second\n",
				"internal/fixed/z.go": "package fixed\nvar second = []string{\"ok\"}\n",
			},
		},
		{
			name:  "struct_field_key_in_composite_lit_allowed",
			files: map[string]string{"internal/fixed/ok.go": "package fixed\ntype item struct {\n\tName string\n\tVal  int\n}\nvar items = []item{{Name: \"a\", Val: 1}}\n"},
		},
		{
			name:  "readonly_ptr_receiver_method_allowed",
			files: map[string]string{"internal/fixed/ok.go": "package fixed\ntype cal struct{ m map[int]bool }\nfunc (c *cal) isClosed(d int) bool { return c.m[d] }\nvar kCal = cal{m: map[int]bool{1: true}}\nfunc Use() bool { return kCal.isClosed(1) }\n"},
		},
		{
			name:  "corp_action_validators_named_func_map_allowed",
			files: map[string]string{"internal/fixed/ok.go": "package fixed\nfunc checkSplit(v int) bool { return v > 0 }\nvar corpActionValidators = map[string]func(int) bool{\"split\": checkSplit}\n"},
		},
		{
			name:  "event_lazy_pattern_allowed",
			files: map[string]string{"internal/engine/ok.go": "package engine\nimport \"github.com/KimSeogyu/parangsae/internal/event\"\nvar pat event.LazyPattern\n"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			violations := checkTempRepo(t, policySrc, tc.files)
			if tc.wantRule == "" {
				assertNoViolations(t, violations)
				return
			}
			assertViolationRule(t, violations, tc.wantRule)
		})
	}
}

func TestForbidAsm(t *testing.T) {
	policySrc := mutateTestPolicy(t, nil)
	violations := checkTempRepo(t, policySrc, map[string]string{
		"internal/fixed/ok.go":        "package fixed\nvar X = 1\n",
		"internal/fixed/fast_amd64.s": "TEXT ·Fast(SB),$0-0\n\tRET\n",
	})
	assertViolationRule(t, violations, "forbid_asm")
}

func TestCrossOSBuildTagASTGuards(t *testing.T) {
	basePolicy := mutateTestPolicy(t, nil)
	ipcPolicy := mutateTestPolicy(t, func(raw *rawPolicyJSON) {
		raw.Modules = append(raw.Modules, "internal/ipc")
		raw.AllowedCapabilityCallers = append(raw.AllowedCapabilityCallers, []string{"internal/ipc", "local_ipc"})
		raw.AllowedExtModules = append(raw.AllowedExtModules, "golang.org/x/sys")
		if raw.AllowedExtImporters == nil {
			raw.AllowedExtImporters = make(map[string][]string)
		}
		raw.AllowedExtImporters["internal/ipc"] = []string{"golang.org/x/sys/unix"}
	})

	for _, osTag := range []string{"linux", "darwin"} {
		t.Run("no_float_"+osTag, func(t *testing.T) {
			violations := checkTempRepo(t, basePolicy, map[string]string{
				"internal/fixed/base.go":               "package fixed\nvar Base = 1\n",
				"internal/fixed/plat_" + osTag + ".go": "package fixed\nfunc F() float64 { return 1.5 }\n",
			})
			assertViolationRule(t, violations, "no_float")
		})

		t.Run("local_ipc_unix_alias_bad_"+osTag, func(t *testing.T) {
			violations := checkTempRepo(t, ipcPolicy, map[string]string{
				"vendor/golang.org/x/sys/unix/unix.go": testVendorUnixStubSrc,
				"internal/ipc/base.go":                 "package ipc\nvar Base = 1\n",
				"internal/ipc/plat_" + osTag + ".go":   "package ipc\nimport u \"golang.org/x/sys/unix\"\nfunc Bad() { _, _ = u.Socket(0, 0, 0) }\n",
			})
			assertViolationRule(t, violations, "cap_local_ipc")
		})

		t.Run("local_ipc_unix_alias_ok_"+osTag, func(t *testing.T) {
			violations := checkTempRepo(t, ipcPolicy, map[string]string{
				"vendor/golang.org/x/sys/unix/unix.go": testVendorUnixStubSrc,
				"internal/ipc/base.go":                 "package ipc\nvar Base = 1\n",
				"internal/ipc/plat_" + osTag + ".go":   "package ipc\nimport u \"golang.org/x/sys/unix\"\nfunc Ok(fd int) (*u.Xucred, error) { return u.GetsockoptXucred(fd, u.SOL_LOCAL, u.LOCAL_PEERCRED) }\n",
			})
			assertNoViolations(t, violations)
		})

		t.Run("no_clock_wall_time_alias_"+osTag, func(t *testing.T) {
			violations := checkTempRepo(t, basePolicy, map[string]string{
				"internal/fixed/base.go":              "package fixed\nvar Base = 1\n",
				"internal/fixed/clk_" + osTag + ".go": "package fixed\nimport t \"time\"\nfunc Bad() t.Time { return t.Now() }\n",
			})
			assertViolationRule(t, violations, "no_clock_wall")
		})

		t.Run("strategy_net_http_"+osTag, func(t *testing.T) {
			violations := checkTempRepo(t, basePolicy, map[string]string{
				"cmd/parangsae/main.go":                   "package main\nfunc main() {}\n",
				"cmd/parangsae/strategy_" + osTag + ".go": "package main\nimport \"net/http\"\nvar _ = http.MethodGet\n",
			})
			assertViolationRule(t, violations, "no_clock_wall")
		})
	}
}

func TestStdStreamsVsArbitraryOSFile(t *testing.T) {
	policySrc := mutateTestPolicy(t, nil)
	cases := []struct {
		name     string
		src      string
		wantRule string
	}{
		{
			name: "stdout_stderr_interface_flow_allowed",
			src:  "package fixed\nimport (\n\t\"fmt\"\n\t\"os\"\n)\nfunc Ok() {\n\t_, _ = fmt.Fprintln(os.Stdout, \"ok\")\n\t_, _ = fmt.Fprintln(os.Stderr, \"err\")\n}\n",
		},
		{
			name: "stdout_stderr_direct_write_allowed",
			src:  "package fixed\nimport \"os\"\nfunc Ok() {\n\t_, _ = os.Stdout.Write([]byte(\"ok\"))\n\t_, _ = os.Stderr.WriteString(\"err\")\n}\n",
		},
		{
			name:     "arbitrary_os_file_var_interface_flow_blocked",
			src:      "package fixed\nimport (\n\t\"fmt\"\n\t\"os\"\n)\nfunc Bad(f *os.File) { _, _ = fmt.Fprintln(f, \"bad\") }\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "arbitrary_os_file_call_expr_interface_flow_blocked",
			src:      "package fixed\nimport (\n\t\"fmt\"\n\t\"os\"\n)\nfunc pick() *os.File { return os.Stdout }\nfunc Bad() { _, _ = fmt.Fprintln(pick(), \"bad\") }\n",
			wantRule: "effect_fs_write",
		},
		{
			name:     "arbitrary_os_file_write_blocked",
			src:      "package fixed\nimport \"os\"\nfunc Bad(f *os.File) { _, _ = f.Write([]byte(\"bad\")) }\n",
			wantRule: "effect_fs_write",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			violations := checkTempRepo(t, policySrc, map[string]string{"internal/fixed/stream.go": tc.src})
			if tc.wantRule == "" {
				assertNoViolations(t, violations)
				return
			}
			assertViolationRule(t, violations, tc.wantRule)
		})
	}
}

func TestRootFacadeCausalFlowExemption(t *testing.T) {
	policySrc := mutateTestPolicy(t, func(raw *rawPolicyJSON) {
		raw.AllowedDependencies = append(raw.AllowedDependencies, []string{".", "internal/timeline"})
	})

	t.Run("root_causal_and_causalfact_interfaces_allowed", func(t *testing.T) {
		violations := checkTempRepo(t, policySrc, map[string]string{
			"parangsae.go": "package parangsae\n\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\n\ntype Causal interface {\n\tCausalMarker()\n}\n\ntype CausalFact interface {\n\tCausalMarker()\n}\n\nfunc Wrap(c timeline.Causal[int]) Causal { return c }\n\nfunc WrapFact(c timeline.Causal[int]) CausalFact { return c }\n",
		})
		assertNoViolations(t, violations)
	})

	t.Run("root_any_interface_flow_blocked", func(t *testing.T) {
		violations := checkTempRepo(t, policySrc, map[string]string{
			"parangsae.go": "package parangsae\n\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\n\nfunc Leak(c timeline.Causal[int]) any { return c }\n",
		})
		assertViolationRule(t, violations, "causal_sealed")
	})
}

func TestV2Capabilities(t *testing.T) {
	basePolicy := mutateTestPolicy(t, nil)

	t.Run("tx_sign_blocked_without_cap_and_allowed_with_cap", func(t *testing.T) {
		src := "package broker\nimport \"crypto/ecdsa\"\nvar _ *ecdsa.PrivateKey\n"
		assertViolationRule(t, checkTempRepo(t, basePolicy, map[string]string{"internal/broker/sign.go": src}), "cap_tx_sign")

		txPolicy := mutateTestPolicy(t, func(raw *rawPolicyJSON) {
			raw.AllowedCapabilityCallers = append(raw.AllowedCapabilityCallers, []string{"internal/broker", "tx_sign"})
		})
		assertNoViolations(t, checkTempRepo(t, txPolicy, map[string]string{"internal/broker/sign.go": src}))
	})

	t.Run("fact_seal_blocked_without_cap_and_allowed_with_cap", func(t *testing.T) {
		src := "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Seal() timeline.Causal[int] { return timeline.SealFact(1) }\n"
		assertViolationRule(t, checkTempRepo(t, basePolicy, map[string]string{"internal/pit/seal.go": src}), "cap_fact_seal")

		sealPolicy := mutateTestPolicy(t, func(raw *rawPolicyJSON) {
			raw.AllowedCapabilityCallers = append(raw.AllowedCapabilityCallers, []string{"internal/pit", "fact_seal"})
		})
		assertNoViolations(t, checkTempRepo(t, sealPolicy, map[string]string{"internal/pit/seal.go": src}))
	})

	t.Run("causal_combinator_seal_derived_and_zero_lit_returns", func(t *testing.T) {
		combPolicy := mutateTestPolicy(t, func(raw *rawPolicyJSON) {
			raw.AllowedCapabilityCallers = append(raw.AllowedCapabilityCallers, []string{"internal/pit", "causal_combinator"})
		})
		derivedSrc := "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Derive() timeline.Causal[int] { return timeline.SealDerived(1) }\n"
		assertViolationRule(t, checkTempRepo(t, basePolicy, map[string]string{"internal/pit/comb.go": derivedSrc}), "cap_causal_combinator")

		cleanSrc := `package pit

import (
	"errors"
	"fmt"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrInvalid = errors.New("invalid")

func Good(mode int) (timeline.Causal[int], error) {
	switch mode {
	case 0:
		return timeline.Causal[int]{}, errors.New("err")
	case 1:
		return timeline.Causal[int]{}, fmt.Errorf("err %d", mode)
	case 2:
		return timeline.Causal[int]{}, ErrInvalid
	default:
		return timeline.SealDerived(1), nil
	}
}
`
		assertNoViolations(t, checkTempRepo(t, combPolicy, map[string]string{"internal/pit/comb.go": cleanSrc}))

		localErrSrc := "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\nfunc Bad(err error) (timeline.Causal[int], error) { return timeline.Causal[int]{}, err }\n"
		assertViolationRule(t, checkTempRepo(t, combPolicy, map[string]string{"internal/pit/comb.go": localErrSrc}), "causal_sealed")
	})

	t.Run("local_ipc_unix_allowed_vs_tcp_or_non_unix_blocked", func(t *testing.T) {
		ipcPolicy := mutateTestPolicy(t, func(raw *rawPolicyJSON) {
			raw.Modules = append(raw.Modules, "internal/ipc")
			raw.AllowedCapabilityCallers = append(raw.AllowedCapabilityCallers, []string{"internal/ipc", "local_ipc"})
			raw.AllowedExtModules = append(raw.AllowedExtModules, "golang.org/x/sys")
			if raw.AllowedExtImporters == nil {
				raw.AllowedExtImporters = make(map[string][]string)
			}
			raw.AllowedExtImporters["internal/ipc"] = []string{"golang.org/x/sys/unix"}
		})

		okSrc := `package ipc

import (
	"net"
	"golang.org/x/sys/unix"
)

func Ok() error {
	addr, err := net.ResolveUnixAddr("unix", "/tmp/s.sock")
	if err != nil {
		return err
	}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return err
	}
	_ = ln.Close()
	conn, err := net.DialUnix("unix", nil, addr)
	if err != nil {
		return err
	}
	_, _ = conn.SyscallConn()
	_, _ = unix.GetsockoptXucred(0, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	return conn.Close()
}
`
		assertNoViolations(t, checkTempRepo(t, ipcPolicy, map[string]string{
			"vendor/golang.org/x/sys/unix/unix.go": testVendorUnixStubSrc,
			"internal/ipc/ok.go":                   okSrc,
		}))

		badCases := map[string]string{
			"net_listen_tcp":    "package ipc\nimport \"net\"\nfunc Bad() { _, _ = net.Listen(\"tcp\", \":80\") }\n",
			"net_dial_tcp":      "package ipc\nimport \"net\"\nfunc Bad() { _, _ = net.Dial(\"tcp\", \"127.0.0.1:80\") }\n",
			"non_unix_resolve":  "package ipc\nimport \"net\"\nfunc Bad() { _, _ = net.ResolveUnixAddr(\"unixgram\", \"/tmp/s\") }\n",
			"non_const_network": "package ipc\nimport \"net\"\nfunc Bad(n string) { _, _ = net.DialUnix(n, nil, nil) }\n",
		}
		for name, src := range badCases {
			t.Run(name, func(t *testing.T) {
				assertViolationRule(t, checkTempRepo(t, ipcPolicy, map[string]string{"internal/ipc/bad.go": src}), "cap_local_ipc")
			})
		}
	})

	t.Run("read_rpc_post_allowed_for_post_with_non_nil_body", func(t *testing.T) {
		postSrc := "package ingest\nimport (\n\t\"context\"\n\t\"net/http\"\n\t\"strings\"\n)\nfunc PostReq(ctx context.Context) (*http.Request, error) {\n\treturn http.NewRequestWithContext(ctx, http.MethodPost, \"https://example.com\", strings.NewReader(\"{}\"))\n}\n"
		assertViolationRule(t, checkTempRepo(t, basePolicy, map[string]string{"internal/ingest/rpc.go": postSrc}), "cap_live_order_submit")

		rpcPolicy := mutateTestPolicy(t, func(raw *rawPolicyJSON) {
			raw.AllowedCapabilityCallers = append(raw.AllowedCapabilityCallers, []string{"internal/ingest", "read_rpc_post"})
		})
		assertNoViolations(t, checkTempRepo(t, rpcPolicy, map[string]string{"internal/ingest/rpc.go": postSrc}))

		nilBodySrc := "package ingest\nimport \"net/http\"\nfunc Bad() (*http.Request, error) { return http.NewRequest(http.MethodPost, \"https://example.com\", nil) }\n"
		assertViolationRule(t, checkTempRepo(t, rpcPolicy, map[string]string{"internal/ingest/rpc.go": nilBodySrc}), "cap_live_order_submit")
	})

	t.Run("parquet_io_skips_uncalled_ext_float_fields_and_methods", func(t *testing.T) {
		modCache := t.TempDir()
		t.Setenv("GOMODCACHE", modCache)
		writeTemp(t, modCache, "example.com/pqext@v1.0.0/go.mod", "module example.com/pqext\n\ngo 1.27\n")
		writeTemp(t, modCache, "example.com/pqext@v1.0.0/pq.go", "package pqext\ntype Row struct { Name string; Price float64 }\ntype Reader interface { Close() error; ReadFloat() float64 }\n")

		pqPolicyBase := mutateTestPolicy(t, func(raw *rawPolicyJSON) {
			raw.AllowedExtModules = append(raw.AllowedExtModules, "example.com/pqext")
			if raw.AllowedExtImporters == nil {
				raw.AllowedExtImporters = make(map[string][]string)
			}
			raw.AllowedExtImporters["internal/ingest"] = []string{"example.com/pqext"}
		})
		pqPolicyCap := mutateTestPolicy(t, func(raw *rawPolicyJSON) {
			raw.AllowedExtModules = append(raw.AllowedExtModules, "example.com/pqext")
			if raw.AllowedExtImporters == nil {
				raw.AllowedExtImporters = make(map[string][]string)
			}
			raw.AllowedExtImporters["internal/ingest"] = []string{"example.com/pqext"}
			raw.AllowedCapabilityCallers = append(raw.AllowedCapabilityCallers, []string{"internal/ingest", "parquet_io"})
		})

		safeUse := "package ingest\nimport \"example.com/pqext\"\nfunc ReadName(r pqext.Reader, row pqext.Row) string { _ = r.Close(); return row.Name }\n"
		tmpNoCap := t.TempDir()
		writeTemp(t, tmpNoCap, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/pqext v1.0.0\n")
		writeTemp(t, tmpNoCap, "spec/arch/policy.json", pqPolicyBase)
		writeTemp(t, tmpNoCap, "internal/ingest/pq.go", safeUse)
		vNoCap, err := CheckRepo(tmpNoCap, "github.com/KimSeogyu/parangsae", filepath.Join(tmpNoCap, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertViolationRule(t, vNoCap, "no_float")

		tmpCap := t.TempDir()
		writeTemp(t, tmpCap, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/pqext v1.0.0\n")
		writeTemp(t, tmpCap, "spec/arch/policy.json", pqPolicyCap)
		writeTemp(t, tmpCap, "internal/ingest/pq.go", safeUse)
		vCap, err := CheckRepo(tmpCap, "github.com/KimSeogyu/parangsae", filepath.Join(tmpCap, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertNoViolations(t, vCap)

		badCall := "package ingest\nimport \"example.com/pqext\"\nfunc Bad(r pqext.Reader) float64 { return r.ReadFloat() }\n"
		tmpBadCall := t.TempDir()
		writeTemp(t, tmpBadCall, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n\nrequire example.com/pqext v1.0.0\n")
		writeTemp(t, tmpBadCall, "spec/arch/policy.json", pqPolicyCap)
		writeTemp(t, tmpBadCall, "internal/ingest/pq.go", badCall)
		vBadCall, err := CheckRepo(tmpBadCall, "github.com/KimSeogyu/parangsae", filepath.Join(tmpBadCall, "spec/arch/policy.json"))
		if err != nil {
			t.Fatalf("CheckRepo error: %v", err)
		}
		assertViolationRule(t, vBadCall, "no_float")
	})
}

func TestNoClockWallRangeAndBuiltinMutations(t *testing.T) {
	policySrc := mutateTestPolicy(t, nil)
	cases := []struct {
		name  string
		files map[string]string
	}{
		{
			name:  "range_assign_scalar_var",
			files: map[string]string{"internal/fixed/bad.go": "package fixed\nvar k = 0\nfunc Bad() { for k = range []int{1, 2} {} }\n"},
		},
		{
			name:  "range_assign_subfield_var",
			files: map[string]string{"internal/fixed/bad.go": "package fixed\ntype s struct{ x int }\nvar k = s{x: 0}\nfunc Bad() { for _, k.x = range []int{1, 2} {} }\n"},
		},
		{
			name:  "delete_map_var",
			files: map[string]string{"internal/fixed/bad.go": "package fixed\nvar tbl = map[string]int{\"a\": 1}\nfunc Bad() { delete(tbl, \"a\") }\n"},
		},
		{
			name:  "clear_map_var",
			files: map[string]string{"internal/fixed/bad.go": "package fixed\nvar tbl = map[string]int{\"a\": 1}\nfunc Bad() { clear(tbl) }\n"},
		},
		{
			name:  "copy_slice_var",
			files: map[string]string{"internal/fixed/bad.go": "package fixed\nvar sl = []int{1, 2}\nfunc Bad() { copy(sl, []int{9}) }\n"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			violations := checkTempRepo(t, policySrc, tc.files)
			assertViolationRule(t, violations, "no_clock_wall")
		})
	}
}

package archcheck

import (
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
	policyPath := filepath.Join(root, "spec", "arch", "ArchitecturePolicy.tla")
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

func TestParsePolicyCommentStrippingAndValidation(t *testing.T) {
	validWithComments := strings.Join([]string{
		`---- MODULE ArchitecturePolicy ----`,
		`\* AllowedEffects == { <<"cmd", "env">>, <<"cmd", "process">> }`,
		`(* outer comment { "ghost/mod" }`,
		`   (* nested comment <<"a", "c">> *)`,
		`   AllowedEffects == { <<"a", "process">> }`,
		`*)`,
		`Modules == { "internal/secrets", "a", "b", "c" }`,
		`Note == "preserve \* and (* inside \"strings\" *)"`,
		`FloatAllowed == { "a" }`,
		`AllowedDependencies == {`,
		`  <<"a", "b">>, \* inline comment <<"b", "a">>`,
		`  (* inline block <<"c", "a">> *) <<"b", "c">>`,
		`}`,
		`AllowedEffects == { <<"internal/secrets", "env">> }`,
		`AllowedCapabilityCallers == { <<"b", "live_order_submit">> }`,
		`====`,
	}, "\n")

	p, err := ParsePolicy(validWithComments)
	if err != nil {
		t.Fatalf("ParsePolicy failed on valid commented policy: %v", err)
	}
	if len(p.Modules) != 4 || p.Modules["ghost/mod"] {
		t.Fatalf("unexpected Modules parsed: %+v", p.Modules)
	}
	if p.AllowedEff["cmd"]["env"] || p.AllowedEff["a"]["process"] || !p.AllowedEff["internal/secrets"]["env"] {
		t.Fatalf("commented-out AllowedEffects leaked into policy: %+v", p.AllowedEff)
	}

	stripped, err := stripTLAComments(`X == "keep \* and (* literal *)" \* strip this`)
	if err != nil {
		t.Fatalf("stripTLAComments error: %v", err)
	}
	if !strings.Contains(stripped, `"keep \* and (* literal *)"`) || strings.Contains(stripped, "strip this") {
		t.Fatalf("unexpected stripped output: %q", stripped)
	}

	badPolicies := []struct {
		name    string
		src     string
		wantSub string
	}{
		{
			name:    "unclosed_block_comment",
			src:     "Modules == { \"a\" }\n(* unclosed (* nested *)",
			wantSub: "unclosed TLA+ block comment",
		},
		{
			name:    "unmatched_block_close",
			src:     "Modules == { \"a\" }\n*)",
			wantSub: "unmatched TLA+ block comment",
		},
		{
			name: "three_hop_cycle",
			src: `
Modules == { "a", "b", "c" }
AllowedDependencies == { <<"a", "b">>, <<"b", "c">>, <<"c", "a">> }
`,
			wantSub: "dependency cycle",
		},
		{
			name: "self_dependency",
			src: `
Modules == { "a" }
AllowedDependencies == { <<"a", "a">> }
`,
			wantSub: "self-dependency",
		},
		{
			name: "process_effect_forbidden",
			src: `
Modules == { "a" }
AllowedEffects == { <<"a", "process">> }
`,
			wantSub: "process effect",
		},
		{
			name: "env_outside_secrets_forbidden",
			src: `
Modules == { "internal/secrets", "cmd" }
AllowedEffects == { <<"cmd", "env">> }
`,
			wantSub: "internal/secrets is the sole allowed owner",
		},
		{
			name: "unknown_module_in_float_allowed",
			src: `
Modules == { "a" }
FloatAllowed == { "ghost" }
`,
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
	policyBytes, err := os.ReadFile(filepath.Join(root, "spec", "arch", "ArchitecturePolicy.tla"))
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	tmp := t.TempDir()
	writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n")
	writeTemp(t, tmp, "spec/arch/ArchitecturePolicy.tla", string(policyBytes))
	writeTemp(t, tmp, "internal/eval/stub.go", "package eval\ntype Report struct { Name string; Sharpe float64 }\nfunc Build() Report { return Report{Name: \"ok\", Sharpe: 1.5} }\n")
	writeTemp(t, tmp, "internal/fixed/rec.go", "package fixed\ntype Node struct { Next *Node; Kids []Node; Val int64 }\ntype Iter interface { Next() Iter; Val() int64 }\n")
	writeTemp(t, tmp, "internal/timeline/stub.go", "package timeline\ntype Causal[T any] struct{ v T }\n")
	writeTemp(t, tmp, "internal/pit/ok.go", "package pit\nimport \"github.com/KimSeogyu/parangsae/internal/timeline\"\ntype Wrap struct { X int; C timeline.Causal[int] }\nfunc Ok(c timeline.Causal[int]) ([]timeline.Causal[int], *timeline.Causal[int], Wrap) {\n\tvar buf []timeline.Causal[int]\n\tvar ptr *timeline.Causal[int]\n\tbuf = append(buf, c)\n\treturn buf, ptr, Wrap{X: 1, C: c}\n}\n")
	writeTemp(t, tmp, "internal/engine/stub.go", testEngineStubSrc)
	writeTemp(t, tmp, "internal/court/ok.go", "package court\nimport \"github.com/KimSeogyu/parangsae/internal/engine\"\nfunc Ok() engine.RunConfig {\n\ttok, _ := engine.NewHoldoutUnlockToken(\"sha\", \"H1\")\n\tsess, _ := tok.OpenSession(\"sha\", \"H1\")\n\tdefer sess.Close()\n\tvar cfg engine.RunConfig\n\tcfg.FillDelayBars = 1\n\tcfg.AuthorizeHoldout(sess)\n\treturn cfg\n}\n")
	writeTemp(t, tmp, "internal/ingest/get.go", "package ingest\nimport (\n\t\"context\"\n\t\"net/http\"\n)\nfunc Ok(ctx context.Context, r *http.Request) (*http.Response, error) {\n\treq, _ := http.NewRequestWithContext(ctx, http.MethodGet, \"https://example.com\", nil)\n\t_ = r.Method != http.MethodGet\n\tc := &http.Client{Transport: &http.Transport{}}\n\treturn c.Do(req)\n}\n")
	writeTemp(t, tmp, "cmd/parangsae/ok.go", "package main\nimport (\n\t\"github.com/KimSeogyu/parangsae/internal/engine\"\n\t\"github.com/KimSeogyu/parangsae/internal/eval\"\n)\nfunc main() {\n\tr := eval.Build()\n\tcfg := engine.RunConfig{FillDelayBars: 1}\n\t_ = r.Name\n\t_ = cfg.FillDelayBars\n}\n")

	violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/ArchitecturePolicy.tla"))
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
			writeTemp(t, tmp, "spec/arch/ArchitecturePolicy.tla", string(policyBytes))
			writeTemp(t, tmp, "internal/eval/stub.go", "package eval\nvar X = 1\ntype Score float64\ntype Report struct { Name string; Sharpe float64 }\n")
			writeTemp(t, tmp, "internal/timeline/stub.go", "package timeline\ntype Causal[T any] struct{ v T }\n")
			writeTemp(t, tmp, "internal/engine/stub.go", testEngineStubSrc)
			writeTemp(t, tmp, tc.relPath, tc.src)
			violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/ArchitecturePolicy.tla"))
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

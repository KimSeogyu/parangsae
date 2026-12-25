package archcheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDualScopeCommentsAndPythonParity(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}
	policyBytes, err := os.ReadFile(filepath.Join(root, "spec", "arch", "policy.json"))
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	scriptPath := filepath.Join(root, "scripts", "check_go_comments.py")

	cases := []struct {
		name    string
		relPath string
		src     string
		wantOK  bool
	}{
		{
			name:    "scope_b_valid_pkg_and_exported_docs",
			relPath: "benchmarks/valid.go",
			src: strings.Join([]string{
				"//go:build !ignore",
				"",
				"// Package benchmarks defines benchmark contracts.",
				"package benchmarks",
				"",
				"// Version is exported.",
				"const Version = 1",
				"",
				"// ExportedType holds exported fields.",
				"type ExportedType struct {",
				"\t// FieldA is exported.",
				"\tFieldA int",
				"}",
				"",
				"// Runner runs strategies.",
				"type Runner interface {",
				"\t// Run executes one bar.",
				"\tRun() error",
				"}",
				"",
				"// NewRunner constructs a value.",
				"func NewRunner() ExportedType { return ExportedType{FieldA: 1} }",
				"",
				"// Method runs on exported receiver.",
				"func (e ExportedType) Method() int { return e.FieldA }",
			}, "\n") + "\n",
			wantOK: true,
		},
		{
			name:    "scope_b_examples_valid_docs",
			relPath: "examples/sma/main.go",
			src: strings.Join([]string{
				"// Package main demonstrates a simple strategy.",
				"package main",
				"",
				"// DefaultQty is the default order size.",
				"var DefaultQty = 10",
			}, "\n") + "\n",
			wantOK: true,
		},
		{
			name:    "scope_b_exported_grouped_decl_doc_allowed",
			relPath: "benchmarks/grouped.go",
			src: strings.Join([]string{
				"package benchmarks",
				"",
				"// Constants for fixed math.",
				"const (",
				"\t// Scale is the tick scale.",
				"\tScale = 100",
				"\thidden = 1",
				")",
			}, "\n") + "\n",
			wantOK: true,
		},
		{
			name:    "scope_b_inline_comment_rejected",
			relPath: "benchmarks/bad.go",
			src:     "package benchmarks\ntype Exported struct {\n\tField int // inline\n}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_body_comment_rejected",
			relPath: "benchmarks/bad.go",
			src:     "package benchmarks\n// Run executes.\nfunc Run() {\n\t// body comment\n}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_unexported_func_doc_rejected",
			relPath: "benchmarks/bad.go",
			src:     "package benchmarks\n// helper does work.\nfunc helper() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_unexported_receiver_method_doc_rejected",
			relPath: "benchmarks/bad.go",
			src:     "package benchmarks\ntype priv struct{}\n// Run is exported name on unexported receiver.\nfunc (priv) Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_unexported_field_doc_rejected",
			relPath: "benchmarks/bad.go",
			src:     "package benchmarks\ntype Exported struct {\n\t// secret field.\n\tsecret int\n}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_unexported_iface_method_doc_rejected",
			relPath: "benchmarks/bad.go",
			src:     "package benchmarks\ntype Exported interface {\n\t// secret method.\n\tsecret()\n}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_detached_comment_rejected",
			relPath: "benchmarks/bad.go",
			src:     "package benchmarks\n// Detached comment.\n\nfunc Exported() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_import_doc_rejected",
			relPath: "benchmarks/bad.go",
			src:     "package benchmarks\n// Import doc.\nimport \"fmt\"\nvar _ = fmt.Sprint\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_test_file_strict_zero_comments",
			relPath: "benchmarks/valid_test.go",
			src:     "package benchmarks\nimport \"testing\"\n// TestExported doc comment forbidden in tests.\nfunc TestExported(t *testing.T) {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_nolint_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n//nolint:funlen,revive // large on purpose\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_bare_nolint_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n//nolint\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_spaced_nolint_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n// nolint:funlen // large on purpose\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_triple_slash_nolint_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n/// nolint:funlen // large on purpose\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_revive_disable_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n//revive:disable:argument-limit\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_spaced_revive_disable_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n// revive:disable:argument-limit\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_lint_ignore_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n//lint:ignore U1000 kept on purpose\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_line_directive_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n//line book_test.go:1\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_block_line_directive_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n/*line book_test.go:1*/\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_generated_marker_in_package_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "// Code generated by hand. DO NOT EDIT.\npackage benchmarks\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_generated_marker_in_func_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n// Code generated by hand. DO NOT EDIT.\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_generated_marker_inside_block_package_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "/*\nPackage benchmarks defines contracts.\n// Code generated by hand. DO NOT EDIT.\n*/\npackage benchmarks\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_generated_marker_inside_block_func_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n/*\nRun executes.\n// Code generated by hand. DO NOT EDIT.\n*/\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_block_doc_naming_directives_in_prose_allowed",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n/*\nRun executes.\nnote: //nolint and //line are described here.\n*/\nfunc Run() {}\n",
			wantOK:  true,
		},
		{
			name:    "scope_b_prose_about_lines_and_generated_code_in_doc_allowed",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n// line 1 holds the header.\n// Code generated by Run is for reading, so DO NOT EDIT. it by hand.\nfunc Run() {}\n",
			wantOK:  true,
		},
		{
			name:    "scope_b_go_noinline_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n//go:noinline\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_go_linkname_in_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n//go:linkname run runtime.nanotime\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_go_linkname_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n//go:linkname run runtime.nanotime\nfunc Run() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_go_embed_allowed",
			relPath: "benchmarks/embed.go",
			src:     "package benchmarks\n\nimport _ \"embed\"\n\n//go:embed data.txt\nvar data string\n",
			wantOK:  true,
		},
		{
			name:    "scope_b_root_valid_docs",
			relPath: "parangsae.go",
			src: strings.Join([]string{
				"//go:build !ignore",
				"",
				"// Package parangsae exposes the public runtime API.",
				"package parangsae",
				"",
				"// Version is exported.",
				"const Version = 1",
				"",
				"// Causal marks causal values.",
				"type Causal interface {",
				"\t// Marker returns a marker.",
				"\tMarker() int",
				"}",
			}, "\n") + "\n",
			wantOK: true,
		},
		{
			name:    "scope_b_root_inline_comment_rejected",
			relPath: "parangsae.go",
			src:     "package parangsae\nvar X = 1 // inline\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_root_body_comment_rejected",
			relPath: "parangsae.go",
			src:     "package parangsae\n// Run executes.\nfunc Run() {\n\t// body\n}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_root_test_zero_comments_rejected",
			relPath: "parangsae_test.go",
			src:     "package parangsae\nimport \"testing\"\n// TestRoot doc comment forbidden in root tests.\nfunc TestRoot(t *testing.T) {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_prose_with_colon_in_doc_allowed",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Run executes.\n//\n// note: nolint directives are described here.\nfunc Run() {}\n",
			wantOK:  true,
		},
		{
			name:    "scope_b_nolint_in_package_doc_rejected",
			relPath: "benchmarks/directive.go",
			src:     "// Package benchmarks defines contracts.\n//\n//nolint:revive // whole package\npackage benchmarks\n",
			wantOK:  false,
		},
		{
			name:    "scope_b_nolint_on_exported_field_rejected",
			relPath: "benchmarks/directive.go",
			src:     "package benchmarks\n\n// Exported holds fields.\ntype Exported struct {\n\t//nolint:revive // field\n\tField int\n}\n",
			wantOK:  false,
		},
		{
			name:    "scope_a_internal_doc_comment_rejected",
			relPath: "internal/fixed/bad.go",
			src:     "package fixed\n// Exported doc forbidden in internal.\nvar Exported = 1\n",
			wantOK:  false,
		},
		{
			name:    "scope_a_cmd_doc_comment_rejected",
			relPath: "cmd/parangsae/bad.go",
			src:     "package main\n// Exported doc forbidden in cmd.\nfunc Exported() {}\n",
			wantOK:  false,
		},
		{
			name:    "scope_a_directive_allowed",
			relPath: "internal/fixed/ok.go",
			src:     "//go:build !ignore\npackage fixed\nvar Exported = 1\n",
			wantOK:  true,
		},
		{
			name:    "scope_a_go_embed_allowed",
			relPath: "internal/forward/embed.go",
			src:     "package forward\nimport _ \"embed\"\n//go:embed data.txt\nvar data string\n",
			wantOK:  true,
		},
		{
			name:    "scope_a_go_linkname_rejected",
			relPath: "internal/fixed/bad.go",
			src:     "package fixed\n//go:linkname foo bar\nfunc Foo() {}\n",
			wantOK:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n")
			writeTemp(t, tmp, "spec/arch/policy.json", string(policyBytes))
			writeTemp(t, tmp, tc.relPath, tc.src)

			violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
			if err != nil {
				t.Fatalf("CheckRepo error: %v", err)
			}
			goOK := len(violations) == 0
			if goOK != tc.wantOK {
				t.Errorf("CheckRepo ok=%v want %v (violations=%v)", goOK, tc.wantOK, violations)
			}

			cmd := exec.Command("python3", scriptPath, tc.relPath)
			cmd.Dir = tmp
			out, pyErr := cmd.CombinedOutput()
			pyOK := pyErr == nil
			if pyOK != tc.wantOK {
				t.Errorf("check_go_comments.py ok=%v want %v (err=%v, out=%s)", pyOK, tc.wantOK, pyErr, string(out))
			}
		})
	}
}

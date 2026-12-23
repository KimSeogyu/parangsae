package archcheck

import (
	"path/filepath"
	"testing"
)

const processAndFloatMain = "package main\nimport (\n\t\"os\"\n\t\"os/exec\"\n)\nfunc main() { _ = exec.Command(os.Getenv(\"X\")); var f float64; _ = f }\n"

func violatedRules(t *testing.T, relPath, src string) map[string]bool {
	t.Helper()
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	writeTemp(t, tmp, "go.mod", "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n")
	writeTemp(t, tmp, "spec/arch/policy.json", readRepoFile(t, root, "spec", "arch", "policy.json"))
	writeTemp(t, tmp, "internal/fixed/stub.go", "package fixed\nvar X = 1\n")
	writeTemp(t, tmp, relPath, src)
	violations, err := CheckRepo(tmp, "github.com/KimSeogyu/parangsae", filepath.Join(tmp, "spec/arch/policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string]bool{}
	for _, v := range violations {
		rules[v.Rule] = true
	}
	return rules
}

func TestPackageInADirectoryNamedTargetIsChecked(t *testing.T) {
	for _, relPath := range []string{"cmd/target/main.go", "cmd/target/nested/main.go"} {
		rules := violatedRules(t, relPath, processAndFloatMain)
		for _, want := range []string{"effect_process", "effect_env", "no_float"} {
			if !rules[want] {
				t.Errorf("%s: rule %s did not fire, got %v", relPath, want, rules)
			}
		}
	}
	if rules := violatedRules(t, "internal/target/main.go", processAndFloatMain); !rules["unknown_module"] {
		t.Errorf("internal/target must be reported as an unknown module, got %v", rules)
	}
}

func TestBuildOutputInTheRootTargetDirectoryIsIgnored(t *testing.T) {
	if rules := violatedRules(t, "target/out/main.go", processAndFloatMain); len(rules) != 0 {
		t.Errorf("the git-ignored root target directory must stay unchecked, got %v", rules)
	}
}

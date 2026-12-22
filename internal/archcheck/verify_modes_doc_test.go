package archcheck

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func readRepoFile(t *testing.T, root string, parts ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{root}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func verifyScriptModes(t *testing.T, script string) []string {
	t.Helper()
	m := regexp.MustCompile(`Usage: \$0 \[(.+)\]" >&2`).FindStringSubmatch(script)
	if m == nil {
		t.Fatal("scripts/verify.sh usage line not found")
	}
	var modes []string
	for _, part := range strings.Split(m[1], "|") {
		modes = append(modes, strings.Fields(part)[0])
	}
	return modes
}

func TestEveryVerifyModeIsDocumentedInAgentsAndScriptsReadme(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	modes := verifyScriptModes(t, readRepoFile(t, root, "scripts", "verify.sh"))
	agents := readRepoFile(t, root, "AGENTS.md")
	readme := readRepoFile(t, root, "scripts", "README.md")
	known := map[string]bool{}
	for _, mode := range modes {
		known[mode] = true
		if !strings.Contains(readme, "- `"+mode) {
			t.Errorf("scripts/README.md has no bullet for verify.sh mode %q", mode)
		}
		if mode == "all" {
			continue
		}
		if !regexp.MustCompile(`(?m)^\./scripts/verify\.sh ` + regexp.QuoteMeta(mode) + `( |$)`).MatchString(agents) {
			t.Errorf("AGENTS.md Required Verification Commands does not list ./scripts/verify.sh %s", mode)
		}
	}
	for _, m := range regexp.MustCompile(`(?m)^\./scripts/verify\.sh ([a-z-]+)`).FindAllStringSubmatch(agents, -1) {
		if !known[m[1]] {
			t.Errorf("AGENTS.md lists ./scripts/verify.sh %s, which verify.sh does not accept", m[1])
		}
	}
}

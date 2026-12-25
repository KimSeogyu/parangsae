package archcheck

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func guardrailDecision(t *testing.T, tool string, args map[string]string) string {
	t.Helper()
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"toolCall": map[string]any{"name": tool, "args": args}})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join(root, "scripts", "agy-guardrails-pre.sh"))
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(string(payload))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v", tool, args, err)
	}
	var reply struct {
		Decision string `json:"decision"`
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		t.Fatalf("%s %v: %v\n%s", tool, args, err, out)
	}
	return reply.Decision
}

func TestAgentGuardrailsDecideOnTheGitCommandBehindAPrefix(t *testing.T) {
	for command, want := range map[string]string{
		"git commit --no-verify -m x":               "deny",
		"FOO=1 git commit --no-verify -m x":         "deny",
		"FOO=1 BAR='a b' git commit -n -m x":        "deny",
		"command git commit -n -m x":                "deny",
		"env git push --no-verify":                  "deny",
		"env -i FOO=1 git push --no-verify":         "deny",
		"env -u FOO git push --no-verify":           "deny",
		"FOO=1 env BAR=2 command git push --force":  "deny",
		"/usr/bin/env git push -f":                  "deny",
		"env -S 'git commit --no-verify'":           "deny",
		"env -S'git push -f'":                       "deny",
		"env -iS 'FOO=1 git push' --force":          "deny",
		"env -S '-i git push -f'":                   "deny",
		"env --split-string 'git push -f'":          "deny",
		"env --split-string='git push -f'":          "deny",
		"env -S 'git commit --no-verify \"open'":    "deny",
		"env -S 'git status'":                       "allow",
		"env -S":                                    "allow",
		"cd sub && FOO=1 git commit --no-verify":    "deny",
		"git push origin +feat":                     "deny",
		"git push origin +feat:main":                "deny",
		"git push -- origin +feat":                  "deny",
		"FOO=1 git commit -m 'explain --no-verify'": "allow",
		"env FOO=1 git push origin feat":            "allow",
		"git push origin feat:feat":                 "allow",
		"command git status":                        "allow",
		"env":                                       "allow",
		"FOO=1":                                     "allow",
	} {
		if got := guardrailDecision(t, "run_command", map[string]string{"CommandLine": command}); got != want {
			t.Errorf("%q: got %s, want %s", command, got, want)
		}
	}
}

func TestAgentGuardrailsAskBeforeEditingTheRuleEngineWorkflowsAndTrialLog(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{
		"internal/archcheck/policy.go":                    "ask",
		"internal/archcheck/new_rule.go":                  "ask",
		".github/workflows/ci.yml":                        "ask",
		".github/workflows/release.yml":                   "ask",
		"research/prereg/trials.jsonl":                    "ask",
		"internal/forward/keys/court_pubkeys.json":        "ask",
		"internal/forward/keys/trial_log_checkpoint.json": "ask",
		"spec/arch/policy.json":                           "ask",
		"scripts/verify.sh":                               "ask",
		"scripts/build_release.sh":                        "ask",
		"internal/archcheckers/unrelated.go":              "allow",
		"internal/fixed/fixed.go":                         "allow",
		"research/prereg/new-hypothesis.md":               "allow",
	} {
		for _, tool := range []string{"edit_file", "write_file"} {
			if got := guardrailDecision(t, tool, map[string]string{"Path": filepath.Join(root, rel)}); got != want {
				t.Errorf("%s %s: got %s, want %s", tool, rel, got, want)
			}
		}
	}
}

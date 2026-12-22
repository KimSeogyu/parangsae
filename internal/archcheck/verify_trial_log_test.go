package archcheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const committedTrialRows = "{\"trial_seq\":1}\n{\"trial_seq\":2}\n{\"trial_seq\":3}\n"

type trialLogRepo struct {
	root string
	log  string
}

func isolatedCommand(t *testing.T, dir string, env []string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
	}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r trialLogRepo) git(t *testing.T, args ...string) {
	t.Helper()
	if out, err := isolatedCommand(t, r.root, nil, "git", args...); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r trialLogRepo) write(t *testing.T, content string) {
	t.Helper()
	if err := os.WriteFile(r.log, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r trialLogRepo) commit(t *testing.T) {
	t.Helper()
	r.git(t, "add", "-A")
	r.git(t, "commit", "-q", "--allow-empty", "-m", "log")
}

func (r trialLogRepo) check(t *testing.T, env ...string) (string, error) {
	t.Helper()
	return isolatedCommand(t, r.root, env, "bash", "scripts/verify.sh", "trial-log")
}

func newTrialLogRepo(t *testing.T) trialLogRepo {
	t.Helper()
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	r := trialLogRepo{root: t.TempDir()}
	r.log = filepath.Join(r.root, "research", "prereg", "trials.jsonl")
	for _, dir := range []string{"scripts", "research/prereg"} {
		if err := os.MkdirAll(filepath.Join(r.root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(r.root, "scripts", "verify.sh"), []byte(readRepoFile(t, root, "scripts", "verify.sh")), 0o600); err != nil {
		t.Fatal(err)
	}
	r.git(t, "init", "-q", "-b", "work")
	r.write(t, committedTrialRows)
	r.commit(t)
	return r
}

func TestVerifyTrialLogAcceptsOnlyAppendedRows(t *testing.T) {
	appended := committedTrialRows + "{\"trial_seq\":4}\n"
	for name, c := range map[string]struct {
		content string
		ok      bool
	}{
		"unchanged":           {committedTrialRows, true},
		"appended":            {appended, true},
		"last_row_cut":        {"{\"trial_seq\":1}\n{\"trial_seq\":2}\n", false},
		"last_newline_cut":    {strings.TrimSuffix(committedTrialRows, "\n"), false},
		"emptied":             {"", false},
		"rewritten":           {strings.Replace(committedTrialRows, "2", "9", 1), false},
		"rewritten_and_grown": {strings.Replace(appended, "2", "9", 1), false},
	} {
		r := newTrialLogRepo(t)
		r.git(t, "update-ref", "refs/remotes/origin/main", "HEAD")
		r.write(t, c.content)
		out, err := r.check(t)
		if (err == nil) != c.ok || strings.Contains(out, "ERROR: trial-log") == c.ok {
			t.Errorf("%s against HEAD: err=%v, want ok=%v\n%s", name, err, c.ok, out)
		}
		r.commit(t)
		out, err = r.check(t)
		if (err == nil) != c.ok || strings.Contains(out, "ERROR: trial-log") == c.ok {
			t.Errorf("%s committed after the merge base: err=%v, want ok=%v\n%s", name, err, c.ok, out)
		}
	}
}

func TestVerifyTrialLogRefusesAMissingOrLinkedLog(t *testing.T) {
	r := newTrialLogRepo(t)
	r.git(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	moved := filepath.Join(r.root, "moved.jsonl")
	if err := os.Rename(r.log, moved); err != nil {
		t.Fatal(err)
	}
	if out, err := r.check(t); err == nil || !strings.Contains(out, "must exist as a regular file") {
		t.Errorf("a missing log must fail, err=%v\n%s", err, out)
	}
	if err := os.Symlink(moved, r.log); err != nil {
		t.Fatal(err)
	}
	if out, err := r.check(t); err == nil || !strings.Contains(out, "must exist as a regular file") {
		t.Errorf("a symlink in place of the log must fail, err=%v\n%s", err, out)
	}
}

func TestVerifyFailsWhenTheGuardedCommandTouchesTheTrialLog(t *testing.T) {
	r := newTrialLogRepo(t)
	guarded := func(command string) (string, error) {
		return isolatedCommand(t, r.root, nil, "bash", "-c", "source scripts/verify.sh trial-log; run_keeping_trial_log "+command, "scripts/verify.sh")
	}
	if out, err := guarded("true"); err != nil {
		t.Errorf("a command that leaves the log alone must pass, err=%v\n%s", err, out)
	}
	if out, err := guarded("false"); err == nil || strings.Contains(out, "changed research/prereg/trials.jsonl") {
		t.Errorf("a failing command must stay failed without blaming the log, err=%v\n%s", err, out)
	}
	if out, err := guarded("cp /etc/hosts research/prereg/trials.jsonl"); err == nil || !strings.Contains(out, "changed research/prereg/trials.jsonl") {
		t.Errorf("a command that changes the log must fail and be named, err=%v\n%s", err, out)
	}
}

func TestVerifyTrialLogNamesEveryComparisonItCouldNotMake(t *testing.T) {
	r := newTrialLogRepo(t)
	out, err := r.check(t)
	if err != nil || !strings.Contains(out, "NOT CHECKED") || !strings.Contains(out, "origin/main") {
		t.Errorf("without origin/main the check must say what it skipped, err=%v\n%s", err, out)
	}
	if out, err := r.check(t, "CI=true"); err == nil || !strings.Contains(out, "ERROR: trial-log") {
		t.Errorf("CI without origin/main must fail instead of skipping the merge base, err=%v\n%s", err, out)
	}
	r.git(t, "checkout", "-q", "--orphan", "unrelated")
	r.git(t, "commit", "-q", "-m", "unrelated history")
	r.git(t, "update-ref", "refs/remotes/origin/main", "work")
	if out, err := r.check(t); err != nil || !strings.Contains(out, "NOT CHECKED") {
		t.Errorf("without a merge base the check must say what it skipped, err=%v\n%s", err, out)
	}
	r.git(t, "checkout", "-q", "work")
	r.git(t, "rm", "-q", "--cached", "research/prereg/trials.jsonl")
	r.git(t, "commit", "-q", "-m", "untrack")
	r.git(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	if out, err := r.check(t); err != nil || strings.Count(out, "ABSENT") != 2 {
		t.Errorf("a ref that does not hold the log yet must be reported as ABSENT, err=%v\n%s", err, out)
	}
}

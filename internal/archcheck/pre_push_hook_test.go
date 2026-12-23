package archcheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const countingVerifyStub = "#!/usr/bin/env bash\nset -eu\necho \"$1 $(cat source.txt)\" >>.git/verify-runs\n! grep -q broken source.txt\n"

type pushRepo struct {
	root string
}

func newPushRepo(t *testing.T) pushRepo {
	t.Helper()
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	r := pushRepo{root: t.TempDir()}
	remote := t.TempDir()
	r.git(t, "init", "-q", "-b", "main")
	r.git(t, "init", "-q", "--bare", remote)
	writeTemp(t, r.root, "scripts/verify.sh", countingVerifyStub)
	writeTemp(t, r.root, ".githooks/pre-push", readRepoFile(t, root, ".githooks", "pre-push"))
	for _, script := range []string{"scripts/verify.sh", ".githooks/pre-push"} {
		if err := os.Chmod(filepath.Join(r.root, script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.commit(t, "fine\n")
	r.git(t, "remote", "add", "origin", remote)
	r.git(t, "push", "-q", "origin", "main")
	r.git(t, "config", "core.hooksPath", ".githooks")
	return r
}

func (r pushRepo) git(t *testing.T, args ...string) {
	t.Helper()
	if out, err := isolatedCommand(t, r.root, nil, "git", args...); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r pushRepo) commit(t *testing.T, source string) {
	t.Helper()
	writeTemp(t, r.root, "source.txt", source)
	r.git(t, "add", "-A")
	r.git(t, "commit", "-q", "-m", "source")
}

func (r pushRepo) push(t *testing.T, refspecs ...string) (string, error) {
	t.Helper()
	return isolatedCommand(t, r.root, nil, "git", append([]string{"push", "origin"}, refspecs...)...)
}

func (r pushRepo) verifyRuns(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.root, ".git", "verify-runs"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPrePushRunsTheFullCheckForEveryBranchPush(t *testing.T) {
	r := newPushRepo(t)
	if out, err := r.push(t, "main:same-commit"); err != nil || r.verifyRuns(t) != "go fine\n" {
		t.Errorf("a new branch on a pushed commit must be checked, err=%v runs=%q\n%s", err, r.verifyRuns(t), out)
	}
	r.git(t, "checkout", "-q", "-b", "feat")
	r.commit(t, "broken\n")
	if out, err := r.push(t, "feat"); err == nil || r.verifyRuns(t) != "go fine\ngo broken\n" {
		t.Errorf("a failing check must stop the push, err=%v runs=%q\n%s", err, r.verifyRuns(t), out)
	}
	if out, err := r.push(t, "feat", ":same-commit"); err == nil {
		t.Errorf("a deletion next to a branch push must not skip the check\n%s", out)
	}
}

func TestPrePushRefusesABranchPushFromADirtyTree(t *testing.T) {
	for _, staged := range []bool{false, true} {
		r := newPushRepo(t)
		r.git(t, "checkout", "-q", "-b", "feat")
		r.commit(t, "broken\n")
		writeTemp(t, r.root, "source.txt", "fixed\n")
		if staged {
			r.git(t, "add", "source.txt")
		}
		out, err := r.push(t, "feat")
		if err == nil || !strings.Contains(out, "source.txt") || !strings.Contains(out, "Commit or stash") {
			t.Errorf("staged=%v: the uncommitted fix is not part of the push, err=%v\n%s", staged, err, out)
		}
		if runs := r.verifyRuns(t); runs != "" {
			t.Errorf("staged=%v: the check ran on content that is not pushed: %q", staged, runs)
		}
	}
}

func TestPrePushNamesWhatItsCheckDoesNotCover(t *testing.T) {
	r := newPushRepo(t)
	r.git(t, "checkout", "-q", "-b", "other")
	r.commit(t, "broken\n")
	r.git(t, "checkout", "-q", "main")
	writeTemp(t, r.root, "forgotten.go", "package forgotten\n")
	out, err := r.push(t, "other")
	if err != nil || !strings.Contains(out, "NOT CHECKED: refs/heads/other is not HEAD") || !strings.Contains(out, "forgotten.go") {
		t.Errorf("a branch other than HEAD and an untracked file must be named, err=%v\n%s", err, out)
	}
	if runs := r.verifyRuns(t); runs != "go fine\n" {
		t.Errorf("the check of HEAD must still run, got %q", runs)
	}
}

func TestPrePushSkipsDeletionsAndTagsOfCommitsInOriginMain(t *testing.T) {
	r := newPushRepo(t)
	r.git(t, "push", "-q", "--no-verify", "origin", "main:old")
	r.git(t, "tag", "light")
	r.git(t, "tag", "-a", "-m", "annotated", "annotated")
	writeTemp(t, r.root, "source.txt", "uncommitted\n")
	for _, refspecs := range [][]string{{":old"}, {"light"}, {"annotated"}, {":light", ":annotated"}} {
		if out, err := r.push(t, refspecs...); err != nil {
			t.Errorf("push %v: %v\n%s", refspecs, err, out)
		}
	}
	if runs := r.verifyRuns(t); runs != "" {
		t.Errorf("nothing new was pushed, but the check ran: %q", runs)
	}
}

func TestPrePushChecksATagOutsideOriginMain(t *testing.T) {
	r := newPushRepo(t)
	r.git(t, "checkout", "-q", "-b", "feat")
	r.commit(t, "broken\n")
	r.git(t, "tag", "v1.0.0")
	if out, err := r.push(t, "v1.0.0"); err == nil || r.verifyRuns(t) != "go broken\n" {
		t.Errorf("release.yml publishes from tags, so an unmerged tag must be checked, err=%v runs=%q\n%s", err, r.verifyRuns(t), out)
	}
}

func TestPrePushNamesATagWithoutACommitAndStillChecksHead(t *testing.T) {
	r := newPushRepo(t)
	r.git(t, "tag", "light")
	r.git(t, "tag", "blob", "HEAD:source.txt")
	r.git(t, "tag", "-a", "-m", "annotated", "tree", "HEAD^{tree}")
	out, err := r.push(t, "--tags")
	if err != nil {
		t.Errorf("a tag without a commit must not stop the push: %v\n%s", err, out)
	}
	for _, want := range []string{
		"NOT CHECKED: refs/tags/blob points to a blob",
		"NOT CHECKED: refs/tags/tree points to a tree",
		"SKIPPED: the commit of refs/tags/light",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if runs := r.verifyRuns(t); runs != "go fine\n" {
		t.Errorf("the check of HEAD must still run once, got %q", runs)
	}
}

func TestPrePushChecksATagWithoutAGitErrorWhenOriginMainIsUnknown(t *testing.T) {
	r := newPushRepo(t)
	r.git(t, "tag", "v1.0.0")
	r.git(t, "update-ref", "-d", "refs/remotes/origin/main")
	out, err := r.push(t, "v1.0.0")
	if err != nil || strings.Contains(out, "fatal:") || strings.Contains(out, "SKIPPED") {
		t.Errorf("an unknown origin/main means not merged, not a failure, err=%v\n%s", err, out)
	}
	if runs := r.verifyRuns(t); runs != "go fine\n" {
		t.Errorf("a tag that cannot be compared with origin/main must be checked, got %q", runs)
	}
}

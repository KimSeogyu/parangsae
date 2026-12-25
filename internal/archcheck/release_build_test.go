package archcheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type releaseRepo struct {
	root string
	env  []string
}

func newReleaseRepo(t *testing.T) releaseRepo {
	t.Helper()
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	cache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	r := releaseRepo{root: t.TempDir(), env: []string{"GOCACHE=" + strings.TrimSpace(string(cache)), "TMPDIR=" + os.TempDir(), "HOME=" + t.TempDir()}}
	for rel, content := range map[string]string{
		"go.mod":                        "module github.com/KimSeogyu/parangsae\n\ngo 1.27\n",
		"cmd/parangsae/main.go":         "package main\nfunc main() {}\n",
		"README.md":                     "readme\n",
		"LICENSE":                       "license\n",
		"spec/markets/venues.json":      readRepoFile(t, root, "spec", "markets", "venues.json"),
		"spec/markets/instruments.json": readRepoFile(t, root, "spec", "markets", "instruments.json"),
		"spec/markets/listings.json":    readRepoFile(t, root, "spec", "markets", "listings.json"),
		"scripts/build_release.sh":      readRepoFile(t, root, "scripts", "build_release.sh"),
	} {
		writeTemp(t, r.root, rel, content)
	}
	r.run(t, "git", "init", "-q", "-b", "main")
	r.run(t, "git", "add", "-A")
	r.run(t, "git", "commit", "-q", "-m", "release")
	r.run(t, "git", "tag", "v1.0.0")
	return r
}

func (r releaseRepo) run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := isolatedCommand(t, r.root, r.env, name, args...)
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return out
}

func (r releaseRepo) build(t *testing.T, tag string) (string, error) {
	t.Helper()
	return isolatedCommand(t, r.root, r.env, "bash", "scripts/build_release.sh", tag, "linux/amd64", "darwin/arm64", "linux/arm64")
}

func TestReleaseBinariesAreAllStampedWithTheCleanTag(t *testing.T) {
	r := newReleaseRepo(t)
	if out, err := r.build(t, "v1.0.0"); err != nil {
		t.Fatalf("err=%v\n%s", err, out)
	}
	sums := readRepoFile(t, r.root, "dist", "SHA256SUMS")
	for _, target := range []string{"linux_amd64", "darwin_arm64", "linux_arm64"} {
		archive := "parangsae_v1.0.0_" + target + ".tar.gz"
		if !strings.Contains(sums, archive) {
			t.Errorf("SHA256SUMS does not list %s:\n%s", archive, sums)
		}
		dir := t.TempDir()
		r.run(t, "tar", "-xzf", filepath.Join("dist", archive), "-C", dir)
		stamp := r.run(t, "go", "version", "-m", filepath.Join(dir, "parangsae"))
		if !strings.Contains(stamp, "\tv1.0.0\t") || !strings.Contains(stamp, "vcs.modified=false") {
			t.Errorf("%s does not say it was built from the clean tag:\n%s", archive, stamp)
		}
		for _, rel := range []string{
			"README.md",
			"LICENSE",
			"spec/markets/venues.json",
			"spec/markets/instruments.json",
			"spec/markets/listings.json",
		} {
			if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
				t.Errorf("%s: %v", archive, err)
			}
		}
	}
}

func TestReleaseBuildPublishesNothingWithoutACleanTagStamp(t *testing.T) {
	for name, c := range map[string]struct {
		tag  string
		file string
	}{
		"modified_source": {"v1.0.0", "cmd/parangsae/main.go"},
		"untracked_file":  {"v1.0.0", "leftover.txt"},
		"other_tag":       {"v1.0.1", ""},
	} {
		r := newReleaseRepo(t)
		if c.file != "" {
			writeTemp(t, r.root, c.file, "package main\n\nfunc main() {}\n")
		}
		out, err := r.build(t, c.tag)
		if err == nil || !strings.Contains(out, "is not stamped as a clean build of "+c.tag) {
			t.Errorf("%s: want a refusal, err=%v\n%s", name, err, out)
		}
		if _, err := os.Stat(filepath.Join(r.root, "dist")); !os.IsNotExist(err) {
			t.Errorf("%s: a refused build must leave no dist directory, err=%v", name, err)
		}
	}
}

func TestReleaseWorkflowPublishesWhatTheReleaseScriptBuilds(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	workflow := readRepoFile(t, root, ".github", "workflows", "release.yml")
	if !strings.Contains(workflow, `run: ./scripts/build_release.sh "$TAG" linux/amd64 linux/arm64 darwin/amd64 darwin/arm64`) {
		t.Error("release.yml must build all four targets through scripts/build_release.sh, which checks the version stamps")
	}
	if strings.Contains(workflow, "go build") {
		t.Error("release.yml builds binaries outside scripts/build_release.sh")
	}
}

func TestWorkflowsSetUpOnlyTheGoToolchain(t *testing.T) {
	root, err := FindRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*.yml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no workflows found, err=%v", err)
	}
	for _, path := range paths {
		workflow := readRepoFile(t, filepath.Dir(path), filepath.Base(path))
		for _, m := range regexp.MustCompile(`actions/setup-([a-z]+)`).FindAllStringSubmatch(workflow, -1) {
			if m[1] != "go" {
				t.Errorf("%s sets up %s, but the checks only need Go", filepath.Base(path), m[1])
			}
		}
	}
}

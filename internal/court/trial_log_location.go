package court

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const repoModule = "github.com/KimSeogyu/parangsae"

var (
	ErrPreregOutsideRepo     = errors.New("court: the preregistration must live in research/prereg of the repository whose go.mod declares module " + repoModule)
	ErrTrialLogNotCanonical  = errors.New("court: trial log is not the canonical research/prereg/trials.jsonl of the repository")
	ErrScratchLogNotSeparate = errors.New("court: a scratch trial log must be a separate file outside research/prereg")
)

type TrialLog struct {
	path      string
	canonical bool
}

func preregDirOf(root string) string {
	return filepath.Join(root, "research", "prereg")
}

func canonicalTrialLogOf(root string) string {
	return filepath.Join(preregDirOf(root), "trials.jsonl")
}

func resolveExisting(path string) (string, error) {
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		path = cwd + string(filepath.Separator) + path
	}
	return filepath.EvalSymlinks(path)
}

func resolveCreatable(path string) (string, error) {
	resolved, err := resolveExisting(path)
	if !errors.Is(err, os.ErrNotExist) {
		return resolved, err
	}
	entry := strings.TrimRight(path, string(filepath.Separator))
	if _, linkErr := os.Lstat(entry); linkErr == nil {
		return "", fmt.Errorf("dangling symlink: %w", err)
	}
	dir, base := filepath.Split(entry)
	if base == ".." {
		return "", fmt.Errorf("parent of a missing directory: %w", err)
	}
	if dir == "" {
		dir = "."
	}
	parent, err := resolveCreatable(dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, base), nil
}

func declaresRepoModule(goMod string) (bool, error) {
	raw, err := os.ReadFile(goMod)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) >= 2 && f[0] == "module" {
			return f[1] == repoModule, nil
		}
	}
	return false, nil
}

func nearestRepoRoot(dir string) (string, bool, error) {
	for {
		found, err := declaresRepoModule(filepath.Join(dir, "go.mod"))
		if err != nil || found {
			return dir, found, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false, nil
		}
		dir = parent
	}
}

func isInsideAnyPreregDir(path string) bool {
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if strings.EqualFold(filepath.Base(dir), "prereg") && strings.EqualFold(filepath.Base(filepath.Dir(dir)), "research") {
			return true
		}
	}
	return false
}

func hasOtherHardLinks(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode().IsRegular() && stat.Nlink > 1, nil
}

func (l TrialLog) verified() (TrialLog, error) {
	if l.path == "" {
		return TrialLog{}, nil
	}
	resolved, err := resolveCreatable(l.path)
	if err != nil {
		return TrialLog{}, fmt.Errorf("resolve trial log %s: %w", l.path, err)
	}
	check := requireSeparatePath
	if l.canonical {
		check = requireCanonicalPath
	}
	if err := check(l.path, resolved); err != nil {
		return TrialLog{}, err
	}
	return l, nil
}

func requireCanonicalPath(path, resolved string) error {
	root, found, err := nearestRepoRoot(filepath.Dir(resolved))
	if err != nil {
		return fmt.Errorf("find the repository of trial log %s: %w", resolved, err)
	}
	if !found || resolved != path || resolved != canonicalTrialLogOf(root) {
		return fmt.Errorf("%w: %s", ErrTrialLogNotCanonical, resolved)
	}
	return nil
}

func requireSeparatePath(path, resolved string) error {
	if resolved != path || isInsideAnyPreregDir(resolved) {
		return fmt.Errorf("%w: %s", ErrScratchLogNotSeparate, resolved)
	}
	linked, err := hasOtherHardLinks(resolved)
	if err != nil {
		return err
	}
	if linked {
		return fmt.Errorf("%w: %s has other hard links", ErrScratchLogNotSeparate, resolved)
	}
	return nil
}

func verifyRequestedTrialLog(req TrialRequest) error {
	if _, err := req.TrialLog.verified(); err != nil {
		return err
	}
	if req.UnlockHoldout && !req.TrialLog.canonical {
		return fmt.Errorf("unlock holdout: %w: %s", ErrTrialLogNotCanonical, req.TrialLog.path)
	}
	return nil
}

func existingCanonicalTrialLog(path string) (TrialLog, error) {
	resolved, err := resolveExisting(path)
	if err != nil {
		return TrialLog{}, fmt.Errorf("resolve trial log %s: %w", path, err)
	}
	return TrialLog{path: resolved, canonical: true}.verified()
}

func CanonicalTrialLog(preregPath string) (TrialLog, error) {
	prereg, err := resolveExisting(preregPath)
	if err != nil {
		return TrialLog{}, fmt.Errorf("resolve preregistration: %w", err)
	}
	root, found, err := nearestRepoRoot(filepath.Dir(prereg))
	if err != nil {
		return TrialLog{}, fmt.Errorf("find the repository of preregistration %s: %w", prereg, err)
	}
	if !found || !strings.HasPrefix(prereg, preregDirOf(root)+string(filepath.Separator)) {
		return TrialLog{}, fmt.Errorf("%w: %s", ErrPreregOutsideRepo, prereg)
	}
	return TrialLog{path: canonicalTrialLogOf(root), canonical: true}.verified()
}

func ScratchTrialLog(path string) (TrialLog, error) {
	if path == "" || path != strings.TrimSpace(path) {
		return TrialLog{}, fmt.Errorf("scratch trial log path %q is blank or padded with whitespace", path)
	}
	resolved, err := resolveCreatable(path)
	if err != nil {
		return TrialLog{}, fmt.Errorf("resolve trial log %s: %w", path, err)
	}
	return TrialLog{path: resolved}.verified()
}

package court

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const repoModule = "parangsae"

var (
	ErrPreregOutsideRepo     = errors.New("court: the preregistration must live in research/prereg of the repository whose go.mod declares module " + repoModule)
	ErrTrialLogNotCanonical  = errors.New("court: trial log is not the canonical research/prereg/trials.jsonl of the repository")
	ErrScratchLogIsCanonical = errors.New("court: a scratch trial log must not name the canonical trial log")
)

type trialLogLocation struct {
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
	if _, linkErr := os.Lstat(path); linkErr == nil {
		return "", fmt.Errorf("dangling symlink: %w", err)
	}
	dir, base := filepath.Split(strings.TrimRight(path, string(filepath.Separator)))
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

func isSameFile(path, canonical string) bool {
	if path == canonical {
		return true
	}
	pathInfo, pathErr := os.Lstat(path)
	canonicalInfo, canonicalErr := os.Lstat(canonical)
	return pathErr == nil && canonicalErr == nil && os.SameFile(pathInfo, canonicalInfo)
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

func locateTrialLog(path string) (trialLogLocation, error) {
	resolved, err := resolveCreatable(path)
	if err != nil {
		return trialLogLocation{}, fmt.Errorf("resolve trial log %s: %w", path, err)
	}
	root, found, err := nearestRepoRoot(filepath.Dir(resolved))
	if err != nil {
		return trialLogLocation{}, fmt.Errorf("find the repository of trial log %s: %w", resolved, err)
	}
	return trialLogLocation{path: resolved, canonical: found && isSameFile(resolved, canonicalTrialLogOf(root))}, nil
}

func trialLogOf(req TrialRequest) (trialLogLocation, error) {
	path := strings.TrimSpace(req.TrialLogPath)
	if path == "" {
		return trialLogLocation{}, nil
	}
	log, err := locateTrialLog(path)
	if err != nil {
		return trialLogLocation{}, err
	}
	if req.UnlockHoldout && !log.canonical {
		return trialLogLocation{}, fmt.Errorf("unlock holdout: %w: %s", ErrTrialLogNotCanonical, log.path)
	}
	return log, nil
}

func requireCanonicalTrialLog(path string) (string, error) {
	log, err := locateTrialLog(path)
	if err != nil {
		return "", err
	}
	if !log.canonical {
		return "", fmt.Errorf("%w: %s", ErrTrialLogNotCanonical, log.path)
	}
	return log.path, nil
}

func CanonicalTrialLog(preregPath string) (string, error) {
	prereg, err := resolveExisting(preregPath)
	if err != nil {
		return "", fmt.Errorf("resolve preregistration: %w", err)
	}
	root, found, err := nearestRepoRoot(filepath.Dir(prereg))
	if err != nil {
		return "", fmt.Errorf("find the repository of preregistration %s: %w", prereg, err)
	}
	if !found || !strings.HasPrefix(prereg, preregDirOf(root)+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %s", ErrPreregOutsideRepo, prereg)
	}
	want := canonicalTrialLogOf(root)
	log, err := requireCanonicalTrialLog(want)
	if err != nil {
		return "", err
	}
	if log != want {
		return "", fmt.Errorf("%w: %s is a symlink to %s", ErrTrialLogNotCanonical, want, log)
	}
	return log, nil
}

func ScratchTrialLog(path string) (string, error) {
	log, err := locateTrialLog(path)
	if err != nil {
		return "", err
	}
	if log.canonical {
		return "", fmt.Errorf("%w: %s", ErrScratchLogIsCanonical, log.path)
	}
	linked, err := hasOtherHardLinks(log.path)
	if err != nil {
		return "", err
	}
	if linked {
		return "", fmt.Errorf("%w: %s has other hard links", ErrScratchLogIsCanonical, log.path)
	}
	return log.path, nil
}

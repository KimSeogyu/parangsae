package court

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrOutputReplacesFile = errors.New("court: an output path names another file of the same run")
	ErrOutputInPreregDir  = errors.New("court: an output path lies inside a research/prereg directory")
)

type FlagPath struct {
	Flag string
	Path string
}

func VerifyOutputPaths(trialLog TrialLog, outputs, inputs []FlagPath) error {
	taken := make([]FlagPath, 0, 1+len(inputs)+len(outputs))
	for _, p := range append([]FlagPath{{Flag: "the trial log", Path: trialLog.path}}, inputs...) {
		if p.Path != "" {
			taken = append(taken, p)
		}
	}
	for _, out := range outputs {
		if out.Path == "" {
			continue
		}
		resolved, err := resolveOutputPath(out)
		if err != nil {
			return err
		}
		for _, other := range taken {
			if namesSameFile(resolved, other.Path) {
				return fmt.Errorf("%w: %s and %s are both %s", ErrOutputReplacesFile, out.Flag, other.Flag, resolved)
			}
		}
		taken = append(taken, FlagPath{Flag: out.Flag, Path: resolved})
	}
	return nil
}

func resolveOutputPath(out FlagPath) (string, error) {
	resolved, err := resolveCreatable(out.Path)
	if err != nil {
		return "", fmt.Errorf("resolve %s %s: %w", out.Flag, out.Path, err)
	}
	dir, base := filepath.Split(out.Path)
	if dir == "" {
		dir = "."
	}
	parent, err := resolveCreatable(dir)
	if err != nil {
		return "", fmt.Errorf("resolve the directory of %s %s: %w", out.Flag, out.Path, err)
	}
	if isInsideAnyPreregDir(resolved) || isInsideAnyPreregDir(filepath.Join(parent, base)) {
		return "", fmt.Errorf("%w: %s %s", ErrOutputInPreregDir, out.Flag, out.Path)
	}
	return resolved, nil
}

func namesSameFile(a, b string) bool {
	if strings.EqualFold(a, b) {
		return true
	}
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

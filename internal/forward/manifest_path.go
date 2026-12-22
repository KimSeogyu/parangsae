package forward

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxSymlinkResolveSteps = 64

type resolveCursor struct {
	cur       string
	queue     []string
	isSymlink bool
}

func isOutsideRel(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func splitPathSegments(rel string) []string {
	clean := filepath.Clean(rel)
	if clean == "." || clean == "" {
		return nil
	}
	return strings.Split(clean, string(filepath.Separator))
}

func splitRawPathSegments(p string) []string {
	if p == "" {
		return nil
	}
	parts := strings.Split(p, string(filepath.Separator))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func evalExistingPrefix(absPath string) (string, error) {
	cur := filepath.Clean(absPath)
	var tail []string
	for {
		realCur, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				realCur = filepath.Join(realCur, tail[i])
			}
			return realCur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func stepParentDir(realRoot, cur string) (string, error) {
	next := filepath.Dir(cur)
	relCheck, err := filepath.Rel(realRoot, next)
	if err != nil || isOutsideRel(relCheck) {
		return "", ErrPathOutsideRoot
	}
	return next, nil
}

func checkMissingNext(realRoot, next string, queue []string) error {
	if len(queue) == 0 {
		return nil
	}
	rest := append([]string{next}, queue...)
	finalLex := filepath.Join(rest...)
	relFinal, rErr := filepath.Rel(realRoot, finalLex)
	if rErr != nil || isOutsideRel(relFinal) {
		return ErrPathOutsideRoot
	}
	return nil
}

func expandSymlinkTarget(realRoot, cur, next string, queue []string) (resolveCursor, error) {
	target, err := os.Readlink(next)
	if err != nil {
		return resolveCursor{}, err
	}
	if !filepath.IsAbs(target) {
		targetSegs := splitRawPathSegments(target)
		nextQueue := make([]string, 0, len(targetSegs)+len(queue))
		nextQueue = append(nextQueue, targetSegs...)
		nextQueue = append(nextQueue, queue...)
		return resolveCursor{cur: cur, queue: nextQueue, isSymlink: true}, nil
	}
	cand, err := evalExistingPrefix(target)
	if err != nil {
		return resolveCursor{}, err
	}
	candRel, err := filepath.Rel(realRoot, cand)
	if err != nil || isOutsideRel(candRel) {
		return resolveCursor{}, ErrPathOutsideRoot
	}
	return resolveCursor{
		cur:       realRoot,
		queue:     append(splitPathSegments(candRel), queue...),
		isSymlink: true,
	}, nil
}

func finalizeContainedFile(realRoot, cur string) (string, string, error) {
	realRel, err := filepath.Rel(realRoot, cur)
	if err != nil || isOutsideRel(realRel) {
		return "", "", ErrPathOutsideRoot
	}
	if realRel == "." {
		return "", "", ErrInvalidEntry
	}
	st, err := os.Stat(cur)
	if err != nil {
		return "", "", err
	}
	if !st.Mode().IsRegular() {
		return "", "", ErrInvalidEntry
	}
	return cur, filepath.ToSlash(realRel), nil
}

func resolveContainedStep(realRoot, cur, seg string, queue []string) (resolveCursor, error) {
	if seg == ".." {
		next, err := stepParentDir(realRoot, cur)
		return resolveCursor{cur: next, queue: queue}, err
	}
	next := filepath.Join(cur, seg)
	relCheck, err := filepath.Rel(realRoot, next)
	if err != nil || isOutsideRel(relCheck) {
		return resolveCursor{}, ErrPathOutsideRoot
	}
	fi, err := os.Lstat(next)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if oErr := checkMissingNext(realRoot, next, queue); oErr != nil {
				return resolveCursor{}, oErr
			}
		}
		return resolveCursor{}, err
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return resolveCursor{cur: next, queue: queue}, nil
	}
	return expandSymlinkTarget(realRoot, cur, next, queue)
}

func resolveContainedSourcePath(realRoot, relFromRoot string) (string, string, error) {
	cur := realRoot
	queue := splitPathSegments(relFromRoot)
	hops := 0
	for len(queue) > 0 {
		seg := queue[0]
		queue = queue[1:]
		if seg == "" || seg == "." {
			continue
		}
		step, err := resolveContainedStep(realRoot, cur, seg, queue)
		if err != nil {
			return "", "", err
		}
		if step.isSymlink {
			hops++
			if hops > maxSymlinkResolveSteps {
				return "", "", fmt.Errorf("symlink loop: %w", ErrInvalidEntry)
			}
		}
		cur = step.cur
		queue = step.queue
	}
	return finalizeContainedFile(realRoot, cur)
}

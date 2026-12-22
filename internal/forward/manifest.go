package forward

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type FreezeManifest struct {
	PreregSHA256   string            `json:"prereg_sha256"`
	LedgerSHA256   string            `json:"ledger_sha256"`
	SnapshotSHA256 string            `json:"snapshot_sha256"`
	SourceHashes   map[string]string `json:"source_hashes"`
}

type FreezeManifestInput struct {
	RepoRoot     string
	PreregPath   string
	LedgerPath   string
	SnapshotPath string
	SourcePaths  []string
}

type resolvedSource struct {
	key    string
	realSP string
}

func resolveRepoRoot(repoRoot string) (string, string, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return "", "", fmt.Errorf("repo root: %w", ErrInvalidEntry)
	}
	absRoot, err := filepath.Abs(repoRoot)
	if err != nil {
		return "", "", fmt.Errorf("repo root: %w", err)
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", "", fmt.Errorf("repo root: %w", err)
	}
	rootInfo, err := os.Stat(realRoot)
	if err != nil {
		return "", "", fmt.Errorf("repo root: %w", err)
	}
	if !rootInfo.IsDir() {
		return "", "", fmt.Errorf("repo root: %w", ErrInvalidEntry)
	}
	return absRoot, realRoot, nil
}

func resolveSourceRelPath(absRoot, realRoot, sp string) (string, error) {
	if strings.TrimSpace(sp) == "" {
		return "", fmt.Errorf("source path: %w", ErrInvalidEntry)
	}
	if !filepath.IsAbs(sp) {
		absSP := filepath.Join(absRoot, sp)
		rel, err := filepath.Rel(absRoot, absSP)
		if err != nil || isOutsideRel(rel) {
			return "", fmt.Errorf("%w: %s", ErrPathOutsideRoot, sp)
		}
		if rel == "." {
			return "", fmt.Errorf("%w: %s", ErrInvalidEntry, sp)
		}
		return rel, nil
	}
	absSP := filepath.Clean(sp)
	rel, err := filepath.Rel(absRoot, absSP)
	if err != nil || isOutsideRel(rel) {
		rel, err = filepath.Rel(realRoot, absSP)
		if err != nil || isOutsideRel(rel) {
			return "", fmt.Errorf("%w: %s", ErrPathOutsideRoot, sp)
		}
	}
	if rel == "." {
		return "", fmt.Errorf("%w: %s", ErrInvalidEntry, sp)
	}
	return rel, nil
}

func collectResolvedSources(absRoot, realRoot string, sourcePaths []string) ([]resolvedSource, error) {
	resolved := make([]resolvedSource, 0, len(sourcePaths))
	seenKeys := make(map[string]bool, len(sourcePaths))
	seenReal := make(map[string]bool, len(sourcePaths))
	for _, sp := range sourcePaths {
		rel, err := resolveSourceRelPath(absRoot, realRoot, sp)
		if err != nil {
			return nil, err
		}
		realSP, realKey, err := resolveContainedSourcePath(realRoot, rel)
		if err != nil {
			if errors.Is(err, ErrPathOutsideRoot) || errors.Is(err, ErrInvalidEntry) {
				return nil, fmt.Errorf("%w: %s", err, sp)
			}
			return nil, fmt.Errorf("source path %s: %w", sp, err)
		}
		key := filepath.ToSlash(rel)
		if seenKeys[key] || seenReal[realKey] {
			return nil, fmt.Errorf("%w: %s", ErrDuplicateSource, key)
		}
		seenKeys[key] = true
		seenReal[realKey] = true
		resolved = append(resolved, resolvedSource{key: key, realSP: realSP})
	}
	sort.Slice(resolved, func(i, j int) bool {
		return resolved[i].key < resolved[j].key
	})
	return resolved, nil
}

func hashResolvedSources(resolved []resolvedSource) (map[string]string, error) {
	srcHashes := make(map[string]string, len(resolved))
	for _, r := range resolved {
		h, err := SHA256File(r.realSP)
		if err != nil {
			return nil, fmt.Errorf("source hash %s: %w", r.key, err)
		}
		srcHashes[r.key] = h
	}
	return srcHashes, nil
}

func ComputeFreezeManifest(req FreezeManifestInput) (FreezeManifest, error) {
	absRoot, realRoot, err := resolveRepoRoot(req.RepoRoot)
	if err != nil {
		return FreezeManifest{}, err
	}
	resolved, err := collectResolvedSources(absRoot, realRoot, req.SourcePaths)
	if err != nil {
		return FreezeManifest{}, err
	}
	pHash, err := SHA256File(req.PreregPath)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("prereg hash: %w", err)
	}
	lHash, err := SHA256File(req.LedgerPath)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("ledger hash: %w", err)
	}
	sHash, err := SHA256File(req.SnapshotPath)
	if err != nil {
		return FreezeManifest{}, fmt.Errorf("snapshot hash: %w", err)
	}
	srcHashes, err := hashResolvedSources(resolved)
	if err != nil {
		return FreezeManifest{}, err
	}
	return FreezeManifest{
		PreregSHA256:   pHash,
		LedgerSHA256:   lHash,
		SnapshotSHA256: sHash,
		SourceHashes:   srcHashes,
	}, nil
}

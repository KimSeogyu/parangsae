package forwardledger

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type Row[S any] struct {
	AsOfDate        string `json:"as_of_date"`
	ForwardPaperDay int    `json:"forward_paper_day"`
	State           S      `json:"state"`
}

func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func ReadRows[S any](ledgerPath string) ([]Row[S], error) {
	f, err := os.Open(ledgerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var rows []Row[S]
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row Row[S]
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("corrupt ledger row: %w", err)
		}
		rows = append(rows, row)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func AppendIdempotent[S any](ledgerPath, snapshotPath string, row *Row[S]) (bool, error) {
	if row == nil || row.AsOfDate == "" {
		return false, errors.New("row missing as_of_date")
	}
	rows, err := ReadRows[S](ledgerPath)
	if err != nil {
		return false, err
	}
	for _, existing := range rows {
		if existing.AsOfDate == row.AsOfDate {
			*row = existing
			if snapshotPath != "" {
				if _, statErr := os.Stat(snapshotPath); os.IsNotExist(statErr) {
					pretty, mErr := json.MarshalIndent(existing, "", "  ")
					if mErr != nil {
						return false, mErr
					}
					if wErr := WriteFileAtomic(snapshotPath, append(pretty, '\n'), 0o644); wErr != nil {
						return false, wErr
					}
				} else if statErr != nil {
					return false, statErr
				}
			}
			return false, nil
		}
	}

	row.ForwardPaperDay = len(rows)
	rawLine, err := json.Marshal(row)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(ledgerPath), 0o755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(ledgerPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return false, err
	}
	if _, err := f.Write(append(rawLine, '\n')); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}

	if snapshotPath != "" {
		pretty, err := json.MarshalIndent(row, "", "  ")
		if err != nil {
			return true, err
		}
		if err := WriteFileAtomic(snapshotPath, append(pretty, '\n'), 0o644); err != nil {
			return true, err
		}
	}
	return true, nil
}

func CombinedSourceSHA256(moduleDir string) (map[string]string, string, error) {
	fileHashes := map[string]string{}
	var paths []string
	err := filepath.WalkDir(moduleDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, rErr := filepath.Rel(moduleDir, path)
		if rErr != nil {
			return rErr
		}
		rel = filepath.ToSlash(rel)
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		sum := sha256.Sum256(data)
		fileHashes[rel] = hex.EncodeToString(sum[:])
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Strings(paths)
	var b strings.Builder
	for _, p := range paths {
		b.WriteString(p)
		b.WriteByte(':')
		b.WriteString(fileHashes[p])
		b.WriteByte('\n')
	}
	combined := sha256.Sum256([]byte(b.String()))
	return fileHashes, hex.EncodeToString(combined[:]), nil
}

func AssertParity(label string, got, want, tol float64) error {
	diff := math.Abs(got - want)
	if math.IsNaN(diff) || math.IsInf(diff, 0) || diff > tol {
		return fmt.Errorf("parity drift on %s: got=%.15g want=%.15g diff=%.3e tol=%.3e", label, got, want, diff, tol)
	}
	return nil
}

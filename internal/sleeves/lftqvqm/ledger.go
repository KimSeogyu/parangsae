package lftqvqm

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func ComputeSourceHashes(moduleDir string) (map[string]string, string, error) {
	hashes := make(map[string]string)
	var files []string
	err := filepath.WalkDir(moduleDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(moduleDir, path)
		if err != nil {
			return err
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Strings(files)
	combined := sha256.New()
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(moduleDir, rel))
		if err != nil {
			return nil, "", err
		}
		sum := sha256.Sum256(raw)
		hexStr := hex.EncodeToString(sum[:])
		hashes[rel] = hexStr
		combined.Write([]byte(rel))
		combined.Write([]byte(":"))
		combined.Write([]byte(hexStr))
		combined.Write([]byte("\n"))
	}
	return hashes, hex.EncodeToString(combined.Sum(nil)), nil
}

func ReadForwardLedger(ledgerPath string) ([]LiveAllocationSnapshot, error) {
	f, err := os.Open(ledgerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var rows []LiveAllocationSnapshot
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row LiveAllocationSnapshot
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

func snapshotFilePath(outDir, asOfDate string) string {
	dateTag := strings.ReplaceAll(asOfDate, "-", "_")
	return filepath.Join(outDir, fmt.Sprintf("latest_allocation_%s.json", dateTag))
}

func writeSnapshotIfNeeded(snapPath string, snap LiveAllocationSnapshot, appended bool) error {
	if !appended {
		if _, err := os.Stat(snapPath); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	rawJSON, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(snapPath, append(rawJSON, '\n'), 0o644)
}

func AppendForwardLedgerIdempotent(ledgerPath string, snapshot *LiveAllocationSnapshot) (bool, error) {
	if snapshot == nil || snapshot.AsOfDate == "" {
		return false, errors.New("snapshot missing as_of_date")
	}
	rows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.AsOfDate == snapshot.AsOfDate {
			*snapshot = row
			return false, nil
		}
	}
	snapshot.ForwardPaperDay = len(rows)
	raw, err := json.Marshal(snapshot)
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
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	return true, nil
}

func ShouldRebalance(priorRows []LiveAllocationSnapshot, lastBarDate string, forceRebalance bool) bool {
	if len(priorRows) == 0 || forceRebalance {
		return true
	}
	prior := priorRows[len(priorRows)-1]
	if len(lastBarDate) < 7 {
		return false
	}
	return IsSmartQuarterlyMonthEnd(lastBarDate) && prior.LastRebalanceMonth != lastBarDate[:7]
}

package instrpcta

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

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
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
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
	defer func() { _ = f.Close() }()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return false, err
	}
	return true, nil
}

func findPriorSnapshot(rows []LiveAllocationSnapshot, asOfDate string) (LiveAllocationSnapshot, bool) {
	for _, row := range rows {
		if row.AsOfDate == asOfDate {
			return row, true
		}
	}
	return LiveAllocationSnapshot{}, false
}

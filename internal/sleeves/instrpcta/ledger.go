package instrpcta

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
)

var ErrForwardLedgerOrder = errors.New("forward ledger: as_of_date out of order")

func ReadForwardLedger(ledgerPath string) ([]LiveAllocationSnapshot, error) {
	raw, err := os.ReadFile(ledgerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return parseForwardLedger(raw)
}

func parseForwardLedger(raw []byte) ([]LiveAllocationSnapshot, error) {
	var rows []LiveAllocationSnapshot
	scanner := bufio.NewScanner(bytes.NewReader(raw))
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
		existing, err := os.ReadFile(snapPath)
		if err == nil && json.Valid(existing) {
			return nil
		}
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	rawJSON, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return forward.WriteFileAtomic(snapPath, append(rawJSON, '\n'), 0o600)
}

func AppendForwardLedgerIdempotent(ledgerPath string, snapshot *LiveAllocationSnapshot) (bool, error) {
	if snapshot == nil || snapshot.AsOfDate == "" {
		return false, errors.New("snapshot missing as_of_date")
	}
	prior, err := os.ReadFile(ledgerPath)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	rows, err := parseForwardLedger(prior)
	if err != nil {
		return false, err
	}
	if row, found := findPriorSnapshot(rows, snapshot.AsOfDate); found {
		*snapshot = row
		return false, nil
	}
	if err := checkAsOfAfterLedger(rows, snapshot.AsOfDate); err != nil {
		return false, err
	}
	if err := requireTrailingNewline(ledgerPath, prior); err != nil {
		return false, err
	}
	snapshot.ForwardPaperDay = len(rows)
	if err := appendLedgerLine(ledgerPath, prior, snapshot); err != nil {
		return false, err
	}
	return true, nil
}

func requireTrailingNewline(ledgerPath string, prior []byte) error {
	if len(prior) > 0 && prior[len(prior)-1] != '\n' {
		return fmt.Errorf("corrupt ledger: %s does not end with a newline", ledgerPath)
	}
	return nil
}

func appendLedgerLine(ledgerPath string, prior []byte, snapshot *LiveAllocationSnapshot) error {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	next := make([]byte, 0, len(prior)+len(raw)+1)
	next = append(next, prior...)
	next = append(next, raw...)
	next = append(next, '\n')
	return forward.WriteFileAtomic(ledgerPath, next, 0o600)
}

func checkAsOfAfterLedger(rows []LiveAllocationSnapshot, asOfDate string) error {
	next, err := time.Parse("2006-01-02", asOfDate)
	if err != nil {
		return fmt.Errorf("%w: invalid as_of_date %q: %w", ErrForwardLedgerOrder, asOfDate, err)
	}
	for i, row := range rows {
		prev, err := time.Parse("2006-01-02", row.AsOfDate)
		if err != nil {
			return fmt.Errorf("%w: ledger row %d has invalid as_of_date %q: %w", ErrForwardLedgerOrder, i, row.AsOfDate, err)
		}
		if !next.After(prev) {
			return fmt.Errorf("%w: as_of_date %s is not after ledger row %d as_of_date %s", ErrForwardLedgerOrder, asOfDate, i, row.AsOfDate)
		}
	}
	return nil
}

func findPriorSnapshot(rows []LiveAllocationSnapshot, asOfDate string) (LiveAllocationSnapshot, bool) {
	for _, row := range rows {
		if row.AsOfDate == asOfDate {
			return row, true
		}
	}
	return LiveAllocationSnapshot{}, false
}

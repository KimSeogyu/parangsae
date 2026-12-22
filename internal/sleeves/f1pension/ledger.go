package f1pension

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type ForwardRunInput struct {
	Series    *MarketSeries
	OutDir    string
	ModuleDir string
	AsOfDate  string
	AsOfUTC   time.Time
}

func ReadForwardLedger(ledgerPath string) ([]ForwardLedgerRow, error) {
	f, err := os.Open(ledgerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var rows []ForwardLedgerRow
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row ForwardLedgerRow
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

func writeSnapshotIfNeeded(snapPath string, snap ForwardLedgerRow, appended bool) error {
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

func AppendForwardLedgerIdempotent(ledgerPath string, snapshot *ForwardLedgerRow) (bool, error) {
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

func findPriorRowByDate(rows []ForwardLedgerRow, asOfDate string) (ForwardLedgerRow, bool) {
	for _, row := range rows {
		if row.AsOfDate == asOfDate {
			return row, true
		}
	}
	return ForwardLedgerRow{}, false
}

func RunForwardLiveFromMarket(in ForwardRunInput) (ForwardLedgerRow, bool, error) {
	if err := os.MkdirAll(in.OutDir, 0o755); err != nil {
		return ForwardLedgerRow{}, false, err
	}
	ledgerPath := filepath.Join(in.OutDir, "forward_ledger.jsonl")
	snapPath := snapshotFilePath(in.OutDir, in.AsOfDate)

	priorRows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	if row, found := findPriorRowByDate(priorRows, in.AsOfDate); found {
		if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
			return ForwardLedgerRow{}, false, err
		}
		return row, false, nil
	}

	snap, err := BuildLiveForwardSnapshot(ForwardSnapshotInput{
		Series:    in.Series,
		AsOfDate:  in.AsOfDate,
		AsOfUTC:   in.AsOfUTC,
		ModuleDir: in.ModuleDir,
		PriorRows: priorRows,
	})
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	appended, err := AppendForwardLedgerIdempotent(ledgerPath, &snap)
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	if err := writeSnapshotIfNeeded(snapPath, snap, appended); err != nil {
		return ForwardLedgerRow{}, false, err
	}
	return snap, appended, nil
}

func RunForwardLive(outDir, moduleDir, asOfDate string) (ForwardLedgerRow, bool, error) {
	asOfParsed, err := time.Parse("2006-01-02", asOfDate)
	if err != nil {
		return ForwardLedgerRow{}, false, fmt.Errorf("invalid as-of date %q: %w", asOfDate, err)
	}
	nowUTC := time.Now().UTC()
	asOfUTC := asOfParsed.UTC().Add(23*time.Hour + 59*time.Minute)
	if asOfDate == nowUTC.Format("2006-01-02") {
		asOfUTC = nowUTC
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return ForwardLedgerRow{}, false, err
	}
	ledgerPath := filepath.Join(outDir, "forward_ledger.jsonl")
	snapPath := snapshotFilePath(outDir, asOfDate)

	priorRows, err := ReadForwardLedger(ledgerPath)
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	if row, found := findPriorRowByDate(priorRows, asOfDate); found {
		if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
			return ForwardLedgerRow{}, false, err
		}
		return row, false, nil
	}

	ms, err := FetchAndCacheLiveLookback(filepath.Join(outDir, "live_cache"), asOfDate, asOfUTC)
	if err != nil {
		return ForwardLedgerRow{}, false, err
	}
	return RunForwardLiveFromMarket(ForwardRunInput{
		Series:    ms,
		OutDir:    outDir,
		ModuleDir: moduleDir,
		AsOfDate:  asOfDate,
		AsOfUTC:   asOfUTC,
	})
}

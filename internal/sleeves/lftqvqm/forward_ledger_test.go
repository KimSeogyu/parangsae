package lftqvqm

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writelftqvqmLedgerRows(t *testing.T, path string, rows ...LiveAllocationSnapshot) []byte {
	t.Helper()
	var buf bytes.Buffer
	for _, r := range rows {
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("marshal ledger row: %v", err)
		}
		buf.Write(raw)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write ledger: %v", err)
	}
	return buf.Bytes()
}

func readlftqvqmFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

func TestAppendForwardLedgerRejectsAsOfNotAfterLedger(t *testing.T) {
	cases := []struct {
		name     string
		existing []LiveAllocationSnapshot
		asOf     string
	}{
		{
			name:     "backfill before last row",
			existing: []LiveAllocationSnapshot{{AsOfDate: "2026-12-20", LastMarketBarDate: "2026-12-18"}},
			asOf:     "2026-12-19",
		},
		{
			name: "backfill between rows of a reversed ledger",
			existing: []LiveAllocationSnapshot{
				{AsOfDate: "2026-12-20", LastMarketBarDate: "2026-12-18"},
				{AsOfDate: "2026-12-18", LastMarketBarDate: "2026-12-17"},
			},
			asOf: "2026-12-19",
		},
		{
			name:     "unparseable as_of that sorts after the ledger",
			existing: []LiveAllocationSnapshot{{AsOfDate: "2026-12-19", LastMarketBarDate: "2026-12-18"}},
			asOf:     "2026-12-9",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "forward_ledger.jsonl")
			before := writelftqvqmLedgerRows(t, path, tc.existing...)
			row := LiveAllocationSnapshot{AsOfDate: tc.asOf, LastMarketBarDate: "2026-12-21"}
			appended, err := AppendForwardLedgerIdempotent(path, &row)
			if !errors.Is(err, ErrForwardLedgerOrder) || appended {
				t.Fatalf("expected out-of-order as_of %s to be refused with ErrForwardLedgerOrder, got appended=%v err=%v", tc.asOf, appended, err)
			}
			if after := readlftqvqmFile(t, path); !bytes.Equal(before, after) {
				t.Fatalf("ledger changed after refused append:\n%s", after)
			}
		})
	}
}

func TestAppendForwardLedgerAcceptsSaturdayDayZeroThenLaterDates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "forward_ledger.jsonl")
	day0 := LiveAllocationSnapshot{AsOfDate: "2026-12-19", LastMarketBarDate: "2026-12-18"}
	appended, err := AppendForwardLedgerIdempotent(path, &day0)
	if err != nil || !appended || day0.ForwardPaperDay != 0 {
		t.Fatalf("saturday day-0 append failed: appended=%v day=%d err=%v", appended, day0.ForwardPaperDay, err)
	}
	day1 := LiveAllocationSnapshot{AsOfDate: "2026-12-21", LastMarketBarDate: "2026-12-21"}
	appended, err = AppendForwardLedgerIdempotent(path, &day1)
	if err != nil || !appended || day1.ForwardPaperDay != 1 {
		t.Fatalf("day-1 append failed: appended=%v day=%d err=%v", appended, day1.ForwardPaperDay, err)
	}
	again := LiveAllocationSnapshot{AsOfDate: "2026-12-19", LastMarketBarDate: "2026-12-21"}
	appended, err = AppendForwardLedgerIdempotent(path, &again)
	if err != nil || appended || again.LastMarketBarDate != "2026-12-18" {
		t.Fatalf("existing as_of must return the stored row: appended=%v row=%+v err=%v", appended, again, err)
	}
	rows, err := ReadForwardLedger(path)
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected 2 ledger rows, got %d err=%v", len(rows), err)
	}
}

func TestForwardLedgerAppendIsPrivateAndPreservesPriorBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "forward_ledger.jsonl")
	prior := writelftqvqmLedgerRows(t, path, LiveAllocationSnapshot{AsOfDate: "2026-12-19", LastMarketBarDate: "2026-12-18"})
	next := LiveAllocationSnapshot{AsOfDate: "2026-12-21", LastMarketBarDate: "2026-12-21"}
	appended, err := AppendForwardLedgerIdempotent(path, &next)
	if err != nil || !appended {
		t.Fatalf("append failed: appended=%v err=%v", appended, err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat ledger: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("ledger mode = %o, want 600", st.Mode().Perm())
	}
	after := readlftqvqmFile(t, path)
	if !bytes.HasPrefix(after, prior) {
		t.Fatalf("prior ledger bytes were rewritten")
	}
	if lines := strings.Split(strings.TrimRight(string(after), "\n"), "\n"); len(lines) != 2 {
		t.Fatalf("expected 2 ledger lines, got %d", len(lines))
	}

	snapPath := snapshotFilePath(dir, next.AsOfDate)
	if err := writeSnapshotIfNeeded(snapPath, next, true); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	st, err = os.Stat(snapPath)
	if err != nil {
		t.Fatalf("stat snapshot: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode = %o, want 600", st.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestForwardLedgerAppendRefusesTornTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "forward_ledger.jsonl")
	torn := []byte(`{"as_of_date":"2026-12-19","last_market_bar_date":"2026-12-18"}`)
	if err := os.WriteFile(path, torn, 0o644); err != nil {
		t.Fatalf("write torn ledger: %v", err)
	}
	next := LiveAllocationSnapshot{AsOfDate: "2026-12-21", LastMarketBarDate: "2026-12-21"}
	appended, err := AppendForwardLedgerIdempotent(path, &next)
	if err == nil || appended {
		t.Fatalf("append onto a ledger without trailing newline must fail, got appended=%v err=%v", appended, err)
	}
	if after := readlftqvqmFile(t, path); !bytes.Equal(after, torn) {
		t.Fatalf("torn ledger was modified: %s", after)
	}
}

func TestTruncatedSnapshotIsRewrittenFromLedgerRow(t *testing.T) {
	dir := t.TempDir()
	row := LiveAllocationSnapshot{AsOfDate: "2026-12-19", LastMarketBarDate: "2026-12-18", GeneratedAtUTC: "2026-12-19T12:00:00Z"}
	snapPath := snapshotFilePath(dir, row.AsOfDate)
	if err := os.WriteFile(snapPath, []byte(`{"as_of_date": "2026-12-19", "forward_pa`), 0o644); err != nil {
		t.Fatalf("write truncated snapshot: %v", err)
	}
	if err := writeSnapshotIfNeeded(snapPath, row, false); err != nil {
		t.Fatalf("writeSnapshotIfNeeded: %v", err)
	}
	var got LiveAllocationSnapshot
	if err := json.Unmarshal(readlftqvqmFile(t, snapPath), &got); err != nil {
		t.Fatalf("snapshot still not valid JSON: %v", err)
	}
	if got.AsOfDate != row.AsOfDate || got.GeneratedAtUTC != row.GeneratedAtUTC {
		t.Fatalf("snapshot not rebuilt from ledger row: %+v", got)
	}
	st, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("stat snapshot: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("rewritten snapshot mode = %o, want 600", st.Mode().Perm())
	}
}

func TestRunForwardLiveRefusesBackfillBeforeFetching(t *testing.T) {
	outDir := t.TempDir()
	ledgerPath := filepath.Join(outDir, "forward_ledger.jsonl")
	before := writelftqvqmLedgerRows(t, ledgerPath, LiveAllocationSnapshot{AsOfDate: "2026-12-20", LastMarketBarDate: "2026-12-18"})
	_, appended, err := RunForwardLive(DefaultEngineConfig(outDir, ".", "2026-12-19"))
	if !errors.Is(err, ErrForwardLedgerOrder) || appended {
		t.Fatalf("backfilled as_of must be refused before any fetch, got appended=%v err=%v", appended, err)
	}
	if after := readlftqvqmFile(t, ledgerPath); !bytes.Equal(before, after) {
		t.Fatalf("ledger changed after refused backfill")
	}
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatalf("read out dir: %v", err)
	}
	if len(entries) != 1 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("refused backfill created files before failing: %v", names)
	}
}

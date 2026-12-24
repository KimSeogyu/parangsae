package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/report"
)

func TestCourtFailsABetaAuditThatNeverTrades(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	etf := buildWave1CETFStreamFile(t, dir)
	for name, args := range map[string][]string{
		"empty_stream":              {"--strategy=etf_equal_weight", "--stream=" + empty},
		"strategy_without_its_data": {"--strategy=tender", "--stream=" + etf},
	} {
		t.Run(name, func(t *testing.T) {
			receipt := filepath.Join(dir, name+".json")
			if rc := run(append([]string{"court", "--track=beta_audit", "--market=KRX_ETF", "--receipt-out=" + receipt}, args...)); rc != 1 {
				t.Errorf("exit = %d, want 1", rc)
			}
			raw, err := os.ReadFile(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"status": "AUDIT_FAIL"`) || !strings.Contains(string(raw), "zero fills executed") {
				t.Errorf("receipt must be AUDIT_FAIL for zero fills, got %s", raw)
			}
		})
	}
}

func TestCompareMarksOnlyTheStrategyThatNeverTradesAsFailed(t *testing.T) {
	t.Parallel()
	stream := buildWave1CETFStreamFile(t, t.TempDir())
	cf, err := parseCompareFlags([]string{"--strategies=etf_equal_weight,tender", "--market=KRX_ETF", "--stream=" + stream})
	if err != nil {
		t.Fatal(err)
	}
	req, code := buildCompareRequest(cf, []string{"etf_equal_weight", "tender"}, slog.New(slog.DiscardHandler))
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	rep, err := report.Compare(req)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]court.Status{"etf_equal_weight": court.StatusAuditPass, "tender": court.StatusAuditFail}
	for _, row := range rep.Rows {
		if row.Status != want[row.Name] {
			t.Errorf("%s = %s, want %s", row.Name, row.Status, want[row.Name])
		}
	}
}

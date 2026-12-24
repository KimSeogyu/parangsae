package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp5TenderFiling(rceptNo string) opendart.ListItem {
	return opendart.ListItem{
		CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
		ReportNm: "공개매수신고서", RceptNo: rceptNo, RceptDt: rceptNo[:8],
	}
}

func wp5Disclosures(recs []streamjsonl.Record) []string {
	var out []string
	for _, r := range recs {
		if r.Kind == "disclosure" && r.Disclosure != nil {
			out = append(out, r.Disclosure.RceptNo)
		}
	}
	return out
}

func TestWP5SurvivorshipSameDayFilingIsPendingAndPartialBarIsNotCoverage(t *testing.T) {
	t.Parallel()
	m := wp5PartialSessionMarket(t)
	m.filings = []opendart.ListItem{wp5TenderFiling("20241226000001"), wp5TenderFiling("20241227000001")}
	srv := m.start()
	dir := t.TempDir()
	streamPath := filepath.Join(dir, "s.jsonl")
	var logBuf bytes.Buffer
	err := runCollectWithEnv([]string{
		"--from=20241220",
		"--to=20241227",
		"--detail-ty=D004",
		"--symbols=005930:KRX_KOSPI",
		"--kis",
		"--out-dir=" + filepath.Join(dir, "out"),
		"--stream-out=" + streamPath,
	}, wp5Env(t, srv, wp5KST(2024, time.December, 27, 10, 0)), wp5Logger(&logBuf))
	if err != nil {
		t.Fatalf("expected same-day and prior-EOD filings to be pending, not survivorship gaps: %v", err)
	}
	recs := wp5ReadStream(t, streamPath)
	if got := strings.Join(wp5Disclosures(recs), ","); got != "20241226000001,20241227000001" {
		t.Fatalf("expected both pending filings in the stream, got %q", got)
	}
	for _, d := range wp5BarDates(recs, "005930") {
		if d == "2024-12-27" {
			t.Fatal("in-session bar must not be emitted or count as coverage")
		}
	}
	if !strings.Contains(logBuf.String(), "20241226000001") || !strings.Contains(logBuf.String(), "pending") {
		t.Fatalf("expected pending filings recorded in collect log, got %s", logBuf.String())
	}
}

func TestWP5SurvivorshipWindowEndFilingIsPending(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.kisRows["005930"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 20), timeline.MakeDate(2024, time.December, 30), 50_000)
	m.corpCodes["005930"] = "00126380"
	m.filings = []opendart.ListItem{wp5TenderFiling("20241230000001"), wp5TenderFiling("20241231000001")}
	srv := m.start()
	dir := t.TempDir()
	streamPath := filepath.Join(dir, "s.jsonl")
	err := runCollectWithEnv([]string{
		"--from=20241220",
		"--to=20241231",
		"--detail-ty=D004",
		"--symbols=005930:KRX_KOSPI",
		"--kis",
		"--out-dir=" + filepath.Join(dir, "out"),
		"--stream-out=" + streamPath,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), wp5Logger(nil))
	if err != nil {
		t.Fatalf("expected window-end filings of a symbol trading through the window end to be pending: %v", err)
	}
	if got := strings.Join(wp5Disclosures(wp5ReadStream(t, streamPath)), ","); got != "20241230000001,20241231000001" {
		t.Fatalf("expected window-end filings in the stream, got %q", got)
	}
}

func TestWP5SurvivorshipMissingBlocksAndAllowFlagKeepsFilings(t *testing.T) {
	t.Parallel()
	m := newWP5Market(t)
	m.kisRows["005930"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 16), timeline.MakeDate(2024, time.December, 20), 50_000)
	m.corpCodes["005930"] = "00126380"
	m.filings = []opendart.ListItem{wp5TenderFiling("20241223000001"), wp5TenderFiling("20241230000001")}
	srv := m.start()
	dir := t.TempDir()
	env := wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0))
	args := []string{
		"--from=20241216",
		"--to=20241231",
		"--detail-ty=D004",
		"--symbols=005930:KRX_KOSPI",
		"--kis",
		"--out-dir=" + filepath.Join(dir, "out"),
	}
	err := runCollectWithEnv(append(append([]string(nil), args...), "--stream-out="+filepath.Join(dir, "gap.jsonl")), env, wp5Logger(nil))
	if !errors.Is(err, ErrSurvivorshipGap) {
		t.Fatalf("expected filings after the symbol stopped trading to block, got %v", err)
	}
	if !strings.Contains(err.Error(), "20241223000001") || !strings.Contains(err.Error(), "20241230000001") {
		t.Fatalf("expected both missing filings named (window-end filing of a dead symbol is not pending), got %v", err)
	}

	streamPath := filepath.Join(dir, "allowed.jsonl")
	var logBuf bytes.Buffer
	if err := runCollectWithEnv(append(append([]string(nil), args...), "--allow-missing-delisted", "--stream-out="+streamPath), env, wp5Logger(&logBuf)); err != nil {
		t.Fatalf("expected --allow-missing-delisted to write the stream: %v", err)
	}
	if got := strings.Join(wp5Disclosures(wp5ReadStream(t, streamPath)), ","); got != "20241223000001,20241230000001" {
		t.Fatalf("--allow-missing-delisted must keep uncovered filings in the stream, got %q", got)
	}
	if !strings.Contains(logBuf.String(), "20241223000001") {
		t.Fatalf("expected bypassed survivorship gaps to be logged, got %s", logBuf.String())
	}
}

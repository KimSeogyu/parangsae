package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestW2CourtReportsQuarantinedFilingsOfBothStreams(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	streamWithUnreadable := func(name string, d timeline.Date, rceptNo string) string {
		path := filepath.Join(dir, name)
		body := wp4JoinLines(
			wp4BarLine(d, "005930", 15_000, 15_000, 15_000, 15_000),
			wp4DisclosureLine(t, d, "005930", event.FamilyBuyback, rceptNo, "", quarantineAcquireName, "본문 별첨 참조"),
		)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cf := courtFlags{
		streamPath:  streamWithUnreadable("dev.jsonl", timeline.MakeDate(2024, time.December, 16), "20241216000004"),
		holdoutPath: streamWithUnreadable("holdout.jsonl", timeline.MakeDate(2025, time.January, 2), "20250102000005"),
	}
	var logs bytes.Buffer
	if _, err := loadCourtStreams(cf, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
		t.Fatal(err)
	}
	for _, rceptNo := range []string{"20241216000004", "20250102000005"} {
		if !strings.Contains(logs.String(), rceptNo) {
			t.Fatalf("court must name the unreadable filing %s before judging\n%s", rceptNo, logs.String())
		}
	}
}

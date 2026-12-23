package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8bL4FilingAfterCloseDuringDowntimeIsListedFromWatermark(t *testing.T) {
	t.Parallel()
	fri := timeline.MakeDate(2026, time.December, 18)
	mon := timeline.MakeDate(2026, time.December, 21)

	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	v.setDartByRange(nil)
	c := newWP8bClockedRunner(t, v, f)
	if err := c.poll(wp8bKST(fri, 10, 0, 0)); err != nil {
		t.Fatalf("friday session poll: %v", err)
	}
	if err := c.wal.Close(); err != nil {
		t.Fatal(err)
	}

	item := wp8bTenderItem(t, v, fri, 21)
	v.setDartByRange([]opendart.ListItem{item})

	c2 := newWP8bClockedRunner(t, v, f)
	if err := c2.poll(wp8bKST(mon, 9, 5, 0)); err != nil {
		t.Fatalf("monday first poll: %v", err)
	}
	queries := v.listQueries()
	last := queries[len(queries)-1]
	if last.bgn != fri.Compact() || last.end != mon.Compact() {
		t.Fatalf("monday list must cover the friday watermark through today, got bgn=%s end=%s", last.bgn, last.end)
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("filing made friday 18:30 while the runner was down: %d entry order(s) on monday, want 1", got)
	}
	if cids := wp8bEntryCIDs(t, c2.wal); len(cids) != 1 || wp8bRceptFromCID(cids[0]) != item.RceptNo {
		t.Fatalf("monday entry must be keyed to the friday filing %s, got %v", item.RceptNo, cids)
	}
}

func TestWP8bL4FailedListDoesNotAdvanceWatermark(t *testing.T) {
	t.Parallel()
	fri := timeline.MakeDate(2026, time.December, 18)
	mon := timeline.MakeDate(2026, time.December, 21)
	tue := timeline.MakeDate(2026, time.December, 22)

	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	v.setDartByRange(nil)
	c := newWP8bClockedRunner(t, v, f)
	if err := c.poll(wp8bKST(fri, 10, 0, 0)); err != nil {
		t.Fatalf("friday session poll: %v", err)
	}
	item := wp8bTenderItem(t, v, fri, 22)
	v.setDartByRange([]opendart.ListItem{item})
	v.setDartFail(true)
	if err := c.poll(wp8bKST(mon, 9, 5, 0)); err == nil {
		t.Fatal("monday poll with a failing disclosure list must report failure, not an empty list")
	}
	if got := len(v.buyPosts()); got != 0 {
		t.Fatalf("failed list must not produce entries, got %d", got)
	}
	v.setDartFail(false)
	if err := c.poll(wp8bKST(tue, 9, 5, 0)); err != nil {
		t.Fatalf("tuesday poll: %v", err)
	}
	queries := v.listQueries()
	last := queries[len(queries)-1]
	if last.bgn != fri.Compact() {
		t.Fatalf("a failed monday list must keep the friday watermark, tuesday queried bgn=%s", last.bgn)
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("friday filing must still be entered once the list recovers, got %d entries", got)
	}
}

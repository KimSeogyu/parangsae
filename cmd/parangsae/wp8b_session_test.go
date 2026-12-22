package main

import (
	"os"
	"testing"
	"time"

	"parangsae/internal/ingest/opendart"
	"parangsae/internal/timeline"
)

var wp8bProductionSessionWindows = krxRegularSessionWindows

func wp8bLegacyTestsAssumeOpenMarket(time.Time) liveSessionWindows {
	return liveSessionWindows{marketOrders: true, cancels: true}
}

func wp8bClosedMarket(time.Time) liveSessionWindows {
	return liveSessionWindows{}
}

func TestMain(m *testing.M) {
	liveSessionWindowsAt = wp8bLegacyTestsAssumeOpenMarket
	os.Exit(m.Run())
}

func wp8bSetSessionWindows(t *testing.T, windows func(time.Time) liveSessionWindows) {
	t.Helper()
	prev := liveSessionWindowsAt
	liveSessionWindowsAt = windows
	t.Cleanup(func() { liveSessionWindowsAt = prev })
}

func TestWP8bL3ProductionSessionWindowsFollowKRXRegularSession(t *testing.T) {
	tue := timeline.MakeDate(2026, time.December, 22)
	cases := []struct {
		label  string
		at     time.Time
		orders bool
		cancel bool
	}{
		{"tue 08:59:59 pre-open", wp8bKST(tue, 8, 59, 59), false, false},
		{"tue 09:00:00 open", wp8bKST(tue, 9, 0, 0), true, true},
		{"tue 12:00:00", wp8bKST(tue, 12, 0, 0), true, true},
		{"tue 15:19:59", wp8bKST(tue, 15, 19, 59), true, true},
		{"tue 15:20:00 closing call", wp8bKST(tue, 15, 20, 0), false, true},
		{"tue 15:29:59 closing call", wp8bKST(tue, 15, 29, 59), false, true},
		{"tue 15:30:00 close", wp8bKST(tue, 15, 30, 0), false, false},
		{"tue 18:30:00 after hours", wp8bKST(tue, 18, 30, 0), false, false},
		{"tue 02:00:00 night", wp8bKST(tue, 2, 0, 0), false, false},
		{"christmas 10:00", wp8bKST(timeline.MakeDate(2026, time.December, 25), 10, 0, 0), false, false},
		{"saturday 10:00", wp8bKST(timeline.MakeDate(2026, time.December, 26), 10, 0, 0), false, false},
		{"year-end closure 10:00", wp8bKST(timeline.MakeDate(2026, time.December, 31), 10, 0, 0), false, false},
		{"monday 10:00", wp8bKST(timeline.MakeDate(2026, time.December, 28), 10, 0, 0), true, true},
	}
	for _, tc := range cases {
		got := wp8bProductionSessionWindows(tc.at)
		if got.marketOrders != tc.orders || got.cancels != tc.cancel {
			t.Fatalf("%s: production windows orders=%v cancels=%v, want orders=%v cancels=%v", tc.label, got.marketOrders, got.cancels, tc.orders, tc.cancel)
		}
	}
}

func TestWP8bL3RunLiveDefersEntryWhileOrderWindowClosed(t *testing.T) {
	v, f := wp8bSetupLive(t, 50_000_000)
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	v.setDart([]opendart.ListItem{wp8bTenderItem(t, v, today, 31)}, "")

	wp8bSetSessionWindows(t, wp8bClosedMarket)
	if rc, out := wp8bRun(t, f.args(v)); rc != 0 {
		t.Fatalf("closed-session run exit %d, want 0\n%s", rc, out)
	}
	if got := v.orderPostCount(); got != 0 {
		t.Fatalf("runLive sent %d order(s) while the order window was closed", got)
	}

	v.setDart(nil, "")
	wp8bSetSessionWindows(t, wp8bLegacyTestsAssumeOpenMarket)
	if rc, out := wp8bRun(t, f.args(v)); rc != 0 {
		t.Fatalf("next-session run exit %d, want 0\n%s", rc, out)
	}
	if got := v.orderPostCount(); got != 1 {
		t.Fatalf("deferred entry must be dispatched by the next process once the window opens, posts=%d", got)
	}
}

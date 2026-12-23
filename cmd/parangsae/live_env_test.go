package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestConcurrentLiveRunsKeepTheirOwnClockCredentialsWindowsAndOutput(t *testing.T) {
	t.Parallel()
	type liveCase struct {
		name    string
		day     timeline.Date
		windows func(time.Time) liveSessionWindows
		noCreds bool
		rc      int
		posts   int
	}
	var cases []liveCase
	for i, day := range []timeline.Date{timeline.MakeDate(2026, time.November, 16), timeline.MakeDate(2026, time.December, 21)} {
		cases = append(cases,
			liveCase{fmt.Sprintf("open_%d", i), day, wp8bLegacyTestsAssumeOpenMarket, false, 0, 1},
			liveCase{fmt.Sprintf("closed_%d", i), day, wp8bClosedMarket, false, 0, 0},
			liveCase{fmt.Sprintf("no_credentials_%d", i), day, wp8bLegacyTestsAssumeOpenMarket, true, 1, 0},
		)
	}
	type liveOutcome struct {
		rc  int
		out string
	}
	venues := make([]*wp8bVenue, len(cases))
	files := make([]wp8bLiveFiles, len(cases))
	for i, tc := range cases {
		venues[i], files[i] = wp8bSetupLive(t, 50_000_000)
		venues[i].setDart([]opendart.ListItem{wp8bTenderItem(t, venues[i], tc.day, 31)}, "")
		files[i].windows = tc.windows
		if tc.noCreds {
			clear(files[i].creds)
		}
	}
	outcomes := make([]chan liveOutcome, len(cases))
	for i, tc := range cases {
		outcomes[i] = make(chan liveOutcome, 1)
		go func() {
			rc, out := files[i].runAt(t, wp8bKST(tc.day, 10, 0, 0), files[i].args(venues[i]))
			outcomes[i] <- liveOutcome{rc, out}
		}()
	}
	for i, tc := range cases {
		got := <-outcomes[i]
		if got.rc != tc.rc || venues[i].orderPostCount() != tc.posts {
			t.Errorf("%s: rc=%d orders=%d, want rc=%d orders=%d\n%s", tc.name, got.rc, venues[i].orderPostCount(), tc.rc, tc.posts, got.out)
		}
		if missing := strings.Contains(got.out, "load kis config failed"); missing != tc.noCreds {
			t.Errorf("%s: credentials missing=%v, want %v\n%s", tc.name, missing, tc.noCreds, got.out)
		}
		if passed := strings.Count(got.out, "startup reconciliation passed"); passed != 1-tc.rc {
			t.Errorf("%s: its output holds %d startup lines, want only its own\n%s", tc.name, passed, got.out)
		}
		if tc.noCreds {
			continue
		}
		_, st, err := loadLiveSnapshot(files[i].ledger)
		if err != nil {
			t.Fatal(err)
		}
		if st.currentKSTDay != tc.day.Compact() {
			t.Errorf("%s: the run booked day %s, want its own clock's %s", tc.name, st.currentKSTDay, tc.day.Compact())
		}
	}
}

func TestLiveCommandOrderWindowFollowsTheKRXSessionAtAnyTimeOfDay(t *testing.T) {
	t.Parallel()
	windows := commandLiveEnv().windows
	tradingDay, holiday := timeline.MakeDate(2026, time.December, 22), timeline.MakeDate(2026, time.December, 25)
	for _, tc := range []struct {
		at     time.Time
		orders bool
	}{
		{wp8bKST(tradingDay, 8, 59, 59), false},
		{wp8bKST(tradingDay, 10, 0, 0), true},
		{wp8bKST(tradingDay, 15, 20, 0), false},
		{wp8bKST(holiday, 10, 0, 0), false},
	} {
		if got := windows(tc.at).marketOrders; got != tc.orders {
			t.Errorf("at %s the live command accepts market orders = %v, want %v", tc.at, got, tc.orders)
		}
	}
}

func TestLiveCommandOpensAndClosesWithTheKRXSession(t *testing.T) {
	setMockLiveCreds(t)
	for {
		before := krxRegularSessionWindows(time.Now())
		v, f := wp8bSetupLive(t, 50_000_000)
		today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UnixMicro()))
		v.setDart([]opendart.ListItem{wp8bTenderItem(t, v, today, 31)}, "")
		if rc := run(f.args(v)); rc != 0 {
			t.Fatalf("live --once exit %d, want 0", rc)
		}
		if krxRegularSessionWindows(time.Now()) != before {
			continue
		}
		want := 0
		if before.marketOrders {
			want = 1
		}
		if got := v.orderPostCount(); got != want {
			t.Fatalf("the live command sent %d order(s) with session windows %+v, want %d", got, before, want)
		}
		return
	}
}

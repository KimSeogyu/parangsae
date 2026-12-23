package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liveSyncGateOutcome struct {
	posts      int
	halted     bool
	pollErr    error
	secondSeen bool
}

func runLiveSyncGateScenario(t *testing.T, statusUnavailable bool) liveSyncGateOutcome {
	t.Helper()
	v, f := wp8bSetupLive(t, 50_000_000)
	day := timeline.MakeDate(2026, time.December, 21)
	end := instrument.AddKRXTradingDays(day, 10)
	first := v.addFiling(t, wp8bFiling{sym: "005930", corpCode: "00126380", corpName: "삼성전자", filed: day, seq: 11, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, day, end, "")})
	v.setDart([]opendart.ListItem{first}, "")
	c := newWP8bClockedRunner(t, v, f)
	if err := c.poll(wp8bKST(day, 10, 0, 0)); err != nil {
		t.Fatalf("setup poll: %v", err)
	}
	if v.orderPostCount() != 1 {
		t.Fatalf("setup: expected one acked entry POST, got %d", v.orderPostCount())
	}
	v.mu.Lock()
	v.ccldFail = statusUnavailable
	v.spotWon["000660"] = 60_000
	v.mu.Unlock()
	second := v.addFiling(t, wp8bFiling{sym: "000660", corpCode: "00164779", corpName: "SK하이닉스", filed: day, seq: 12, reportNm: "공개매수신고서", xml: wp8bOfferXML(66_000, day, end, "")})
	v.setDart([]opendart.ListItem{first, second}, "")
	err := c.poll(wp8bKST(day, 10, 1, 0))
	return liveSyncGateOutcome{posts: v.orderPostCount(), halted: c.guard.IsHalted(), pollErr: err, secondSeen: c.runner.state.seenRcept[second.RceptNo]}
}

func TestLiveSkipsNewEntriesWhileAnAckedOrderStatusIsUnavailable(t *testing.T) {
	t.Parallel()
	if control := runLiveSyncGateScenario(t, false); control.posts != 2 || control.pollErr != nil {
		t.Fatalf("control: with a clean sync the second offer must be entered, posts=%d err=%v", control.posts, control.pollErr)
	}
	got := runLiveSyncGateScenario(t, true)
	if got.pollErr == nil {
		t.Fatal("a poll whose working-order sync failed must report failure")
	}
	if got.posts != 1 {
		t.Fatalf("an entry was sent while the acked order's status was unavailable: order POSTs=%d, want 1", got.posts)
	}
	if got.halted {
		t.Fatal("a single transient status failure must not halt the executor")
	}
	if got.secondSeen {
		t.Fatal("the blocked filing must stay unseen so the next poll retries it")
	}
}

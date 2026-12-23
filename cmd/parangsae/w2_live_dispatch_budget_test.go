package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2DelayedVenue(t *testing.T, next http.HandlerFunc, delays map[string]time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d := delays[r.URL.Path]; d > 0 {
			time.Sleep(d)
		}
		next(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func w2RequireNoHalt(t *testing.T, f wp8bLiveFiles, out string) {
	t.Helper()
	for _, k := range wp8bWALKinds(t, f.wal) {
		if strings.HasPrefix(k, "HALT") || strings.Contains(k, "Unknown") {
			t.Fatalf("an order ran out of time in flight: %s\n%s", k, out)
		}
	}
}

func TestW2LiveDueExitGoesOutAfterTheFilingListUsedUpThePoll(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	led := w2SettledLedger(50_000_000)
	w2ApplyFill(t, led, ledger.SideBuy, "005930", 10, 60_000, w2Mon, w2Mon)
	st := newLiveRuntimeState()
	st.targetExit["005930"] = w2Tue
	st.symbolMarket["005930"] = instrument.MarketKRXKOSPI
	w2SaveLedger(t, f, led, st)
	v.setAccount(49_400_000, map[string]int64{"005930": 10})
	slow := w2DelayedVenue(t, v.serve, map[string]time.Duration{"/api/list.json": 1500 * time.Millisecond})
	rc, out := wp8bRunAt(t, wp8bKST(w2Tue, 10, 0, 0), append(f.args(v), "--dart-base-url="+slow.URL, "--poll-timeout=1s"))
	if rc != 1 || !strings.Contains(out, "opendart list poll failed") {
		t.Fatalf("setup: the filing list must time out, rc=%d\n%s", rc, out)
	}
	if got := len(w2SellPosts(v)); got != 1 {
		t.Fatalf("a due exit must not depend on the time the filing list left over, sells=%d\n%s", got, out)
	}
	w2RequireNoHalt(t, f, out)
}

func TestW2LiveAdapterGivesEveryOrderItsOwnTime(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	universe := wp8bETFUniverse()
	v, f := wp8bSetupLive(t, 100_000_000)
	cv := newWP8bChartVenue(t, v, wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Mon, 80)))
	cv.onOrder = func() { time.Sleep(600 * time.Millisecond) }
	rc, out := wp8bRunAt(t, wp8bKST(w2Tue, 15, 21, 0), f.adapterArgs(cv.srv.URL, "etf_risk_parity", universe, "--poll-timeout=2s"))
	if rc != 0 || v.orderPostCount() != len(universe) {
		t.Fatalf("five 600ms orders in a 2s poll: rc=%d accepted=%d\n%s", rc, v.orderPostCount(), out)
	}
	w2RequireNoHalt(t, f, out)
}

func TestW2LiveWithdrawalCancelGetsItsOwnTime(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
	c, _ := w2EnterTender(t, v, f, offer, w2OfferDay)
	if err := c.wal.Close(); err != nil {
		t.Fatal(err)
	}
	withdrawal := w2TenderFiling(t, v, w2OfferDay, 22, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(offer.RceptNo))
	v.setDartByRange([]opendart.ListItem{offer, withdrawal})
	slowDart := w2DelayedVenue(t, v.serve, map[string]time.Duration{"/api/list.json": time.Second})
	slowKIS := w2DelayedVenue(t, v.serve, map[string]time.Duration{"/uapi/domestic-stock/v1/trading/order-rvsecncl": 1200 * time.Millisecond})
	rc, out := wp8bRunAt(t, wp8bKST(w2OfferDay, 10, 5, 0), append(f.args(v), "--kis-base-url="+slowKIS.URL, "--dart-base-url="+slowDart.URL, "--poll-timeout=2s"))
	if rc != 0 || !wp8bHasWAL(wp8bWALKinds(t, f.wal), "CANCEL_CONFIRMED/Canceled") {
		t.Fatalf("a 1.2s cancel sent with at most 1s of poll time left must still be confirmed: rc=%d\n%s", rc, out)
	}
	w2RequireNoHalt(t, f, out)
}

func TestW2LiveShutdownSendsNoWithdrawalCancel(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 50_000_000)
	offer := w2TenderFiling(t, v, w2OfferDay, 21, "공개매수신고서", "갑홀딩스", wp8bOfferXML(66_000, w2OfferDay, w2SessionsAfterOffer(12), ""))
	c, _ := w2EnterTender(t, v, f, offer, w2OfferDay)
	cancelWindow := wp8bProductionSessionWindows
	wp8bSetSessionWindows(t, wp8bClosedMarket)
	withdrawal := w2TenderFiling(t, v, w2OfferDay, 22, "공개매수철회신고서", "갑홀딩스", w2WithdrawalXML(offer.RceptNo))
	v.setDartByRange([]opendart.ListItem{offer, withdrawal})
	if err := c.poll(wp8bKST(w2OfferDay, 10, 1, 0)); err != nil {
		t.Fatal(err)
	}
	wp8bSetSessionWindows(t, cancelWindow)
	stopped, stop := context.WithCancel(context.Background())
	stop()
	now := wp8bKST(w2OfferDay, 10, 2, 0)
	c.nowUs = timeline.UtcMicros(now.UnixMicro())
	_ = c.runner.pollOnce(stopped, now)
	if entries := c.runner.uniqueWALOrderEntries(); len(entries) != 1 || entries[0].State != execution.StateAcked || c.guard.IsHalted() {
		t.Fatalf("a poll after shutdown must leave the working order alone, got %+v halted=%v", entries, c.guard.IsHalted())
	}
	if err := c.poll(now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if entries := c.runner.uniqueWALOrderEntries(); entries[0].State != execution.StateCanceled {
		t.Fatalf("the withdrawal must still cancel the order on the next live poll, state=%s", entries[0].State)
	}
}

func TestW2LiveShutdownLetsTheOrderInFlightFinishAndSendsNoMore(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	universe := wp8bETFUniverse()
	v, f := wp8bSetupLive(t, 100_000_000)
	cv := newWP8bChartVenue(t, v, wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Mon, 80)))
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, nil, cv.srv.URL)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	cv.onOrder = func() {
		stop()
		time.Sleep(200 * time.Millisecond)
	}
	now := wp8bKST(w2Tue, 15, 21, 0)
	c.nowUs = timeline.UtcMicros(now.UnixMicro())
	_ = c.runner.pollOnce(ctx, now)
	entries := c.runner.uniqueWALOrderEntries()
	if len(entries) != 1 || entries[0].State != execution.StateAcked || c.guard.IsHalted() {
		t.Fatalf("shutdown during the first submit must leave one acknowledged order, got %+v halted=%v", entries, c.guard.IsHalted())
	}
}

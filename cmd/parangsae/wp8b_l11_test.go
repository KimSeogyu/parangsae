package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8bL11AdapterCapShrinksBuyQtyToMaxOrderKRW(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	mon := timeline.MakeDate(2026, time.December, 21)
	days := wp8bSessionsEndingAt(mon, 80)
	bars := wp8bSynthBars(wp8bTrendPaths(wp8bETFUniverse()), days)
	cv := newWP8bChartVenue(t, v, bars)
	closeWon := map[string]int64{}
	for sym, series := range bars {
		closeWon[sym] = series[len(series)-1].RawClose.Ticks() / fixed.Scale
		v.setSpot(sym, closeWon[sym])
	}

	const capWon = 5_000_000
	rc, out := f.runAt(t, wp8bKST(timeline.MakeDate(2026, time.December, 22), 15, 21, 0), f.adapterArgs(cv.srv.URL, "etf_risk_parity", wp8bETFUniverse(), fmt.Sprintf("--max-order-krw=%d", capWon)))
	if rc != 0 {
		t.Fatalf("capped run rc=%d\n%s", rc, out)
	}
	if strings.Contains(out, "notional_cap") || strings.Contains(out, "ErrOrderNotionalCap") {
		t.Fatalf("over-cap buys must be shrunk before dispatch, not rejected by the executor\n%s", out)
	}
	posts := v.posts()
	if len(posts) != len(wp8bETFUniverse()) {
		t.Fatalf("risk parity must buy every universe ETF under the cap, posted %d\n%s", len(posts), out)
	}
	for _, p := range posts {
		var qty int64
		if _, err := fmt.Sscanf(p["ORD_QTY"], "%d", &qty); err != nil || qty <= 0 {
			t.Fatalf("bad ORD_QTY in %v", p)
		}
		limit := wp8bBuyLimitWon(closeWon[p["PDNO"]], instrument.MarketKRXETF, w2Tue)
		if p["ORD_UNPR"] != fmt.Sprint(limit) || qty*limit > capWon || (qty+1)*limit <= capWon {
			t.Fatalf("%s qty %d at a limit of %s won is not the largest whole qty under the %d won cap at a limit of %d won", p["PDNO"], qty, p["ORD_UNPR"], capWon, limit)
		}
	}
	if !strings.Contains(out, "capped live adapter buy at --max-order-krw") {
		t.Fatalf("cap shrink must be logged explicitly\n%s", out)
	}
}

func TestWP8bL11AdapterIntentIsStableAndRetriesOnlyWithinTheAttemptBudget(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	mon := timeline.MakeDate(2026, time.December, 21)
	tue := timeline.MakeDate(2026, time.December, 22)
	days := wp8bSessionsEndingAt(mon, 80)
	cv := newWP8bChartVenue(t, v, wp8bSynthBars(wp8bTrendPaths(wp8bETFUniverse()), days))
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", wp8bETFUniverse(), nil, cv.srv.URL)

	cv.setRejectNext(1)
	if err := c.poll(wp8bKST(tue, 15, 20, 5)); err != nil {
		t.Fatalf("first closing-call poll: %v", err)
	}
	book := c.runner.state.adapter.book
	if len(book) != len(wp8bETFUniverse()) {
		t.Fatalf("expected one buy per ETF, book=%d", len(book))
	}
	if cv.rejectedCount() != 1 || v.orderPostCount() != len(book)-1 {
		t.Fatalf("first poll: rejected=%d accepted=%d", cv.rejectedCount(), v.orderPostCount())
	}
	for i := 0; i < 4; i++ {
		if err := c.poll(wp8bKST(tue, 15, 20, 35+30*i)); err != nil {
			t.Fatalf("follow-up poll %d: %v", i, err)
		}
	}
	if v.orderPostCount() != len(book) {
		t.Fatalf("the rejected intent must be retried once and accepted intents must not be resent: accepted=%d book=%d", v.orderPostCount(), len(book))
	}
	perIntent := map[string]int{}
	for _, intent := range wp8bPreSubmitIntentsOf(c.wal) {
		perIntent[intent]++
	}
	retried := 0
	for _, o := range book {
		intent := liveAdapterIntentID("kr_etf_risk_parity_v1", mon, o)
		switch perIntent[intent] {
		case 1:
		case 2:
			retried++
		default:
			t.Fatalf("intent %s has %d PRE_SUBMIT records", intent, perIntent[intent])
		}
	}
	if retried != 1 || len(perIntent) != len(book) {
		t.Fatalf("expected exactly one retried intent and no extra intents, got retried=%d intents=%v", retried, perIntent)
	}

	v2, f2 := wp8bSetupLive(t, 100_000_000)
	f2.windows = wp8bProductionSessionWindows
	cv2 := newWP8bChartVenue(t, v2, wp8bSynthBars(wp8bTrendPaths(wp8bETFUniverse()), days))
	c2 := newWP8bAdapterRunner(t, v2, f2, "etf_risk_parity", wp8bETFUniverse(), nil, cv2.srv.URL)
	cv2.setRejectNext(1000)
	for i := 0; i < 8; i++ {
		_ = c2.poll(wp8bKST(tue, 15, 20, 5+30*i))
	}
	if got, limit := cv2.rejectedCount(), len(c2.runner.state.adapter.book)*execution.DefaultMaxAttempts; got != limit {
		t.Fatalf("always-rejecting venue saw %d POSTs, want attempt budget %d across the window", got, limit)
	}
	_ = c2.poll(wp8bKST(tue, 15, 31, 0))
	if cv2.rejectedCount() != len(c2.runner.state.adapter.book)*execution.DefaultMaxAttempts {
		t.Fatalf("no POST may follow the closing call")
	}
}

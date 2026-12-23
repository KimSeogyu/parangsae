package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8bL6AdapterDecisionProgressesAcrossPollsUnderBrokerPacing(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 100_000_000)
	mon := timeline.MakeDate(2026, time.December, 21)
	inner := &wp8bBarFeed{bars: wp8bSynthBars(wp8bTrendPaths(wp8bETFUniverse()), wp8bSessionsEndingAt(mon, 80))}
	feed := &wp8bBudgetFeed{inner: inner}
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", wp8bETFUniverse(), feed, "")
	tue := timeline.MakeDate(2026, time.December, 22)
	for i := 0; i < 6 && (c.runner.state.adapter == nil || c.runner.state.adapter.decidedThrough != mon); i++ {
		feed.setBudget(2)
		_ = c.poll(wp8bKST(tue, 7, 0, 30*i))
	}
	if st := c.runner.state.adapter; st == nil || st.decidedThrough != mon {
		t.Fatalf("a poll budget of two symbol fetches must still finish a five-symbol decision within a few polls, state=%+v", st)
	}
	for _, m := range wp8bETFUniverse() {
		if got := feed.perSymbol[m.symbol]; got != 1 {
			t.Fatalf("%s fetched %d times for one session; completed fetches must carry over between polls", m.symbol, got)
		}
	}
}

func TestWP8bL6AdapterPersistsTheDecisionBeforeTheFirstOrderLeaves(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 100_000_000)
	mon := timeline.MakeDate(2026, time.December, 21)
	cv := newWP8bChartVenue(t, v, wp8bSynthBars(wp8bTrendPaths(wp8bETFUniverse()), wp8bSessionsEndingAt(mon, 80)))
	persistedAtFirstPost := false
	posts := 0
	cv.onOrder = func() {
		posts++
		if posts != 1 {
			return
		}
		_, st, err := loadLiveSnapshot(f.ledger)
		persistedAtFirstPost = err == nil && st.adapter != nil && st.adapter.decidedThrough == mon && len(st.adapter.book) > 0
	}
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", wp8bETFUniverse(), nil, cv.srv.URL)
	if err := c.poll(wp8bKST(timeline.MakeDate(2026, time.December, 22), 15, 21, 0)); err != nil {
		t.Fatalf("first-start poll inside the closing call: %v", err)
	}
	if posts == 0 || !persistedAtFirstPost {
		t.Fatalf("the decision book must be on disk before any order POST: posts=%d persisted=%v", posts, persistedAtFirstPost)
	}
}

func TestWP8bL6AdapterNextDecisionSeesItsOwnFills(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	v, f := wp8bSetupLive(t, 100_000_000)
	tue := timeline.MakeDate(2026, time.December, 22)
	bars := wp8bSynthBars(wp8bTrendPaths(wp8bETFUniverse()), wp8bSessionsEndingAt(tue, 80))
	cv := newWP8bChartVenue(t, v, bars)
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", wp8bETFUniverse(), nil, cv.srv.URL)
	if err := c.poll(wp8bKST(tue, 15, 21, 0)); err != nil {
		t.Fatalf("closing-call poll: %v", err)
	}
	first := c.runner.state.adapter.book
	if len(first) != len(wp8bETFUniverse()) || v.orderPostCount() != len(first) {
		t.Fatalf("expected one dispatched buy per ETF, book=%d posts=%d", len(first), v.orderPostCount())
	}
	tueClose := map[string]int64{}
	for sym, series := range bars {
		tueClose[sym] = series[len(series)-1].RawClose.Ticks() / fixed.Scale
	}
	v.fillAllOpenAt(tueClose)
	if err := c.poll(wp8bKST(tue, 18, 0, 1)); err != nil {
		t.Fatalf("post-close decision poll: %v", err)
	}
	st := c.runner.state.adapter
	if st.decidedThrough != tue {
		t.Fatalf("expected a decision for %s, got %s", tue.ISO(), st.decidedThrough.ISO())
	}
	for _, o := range first {
		if got := livePosQty(c.runner.led, o.symbol); got != o.qty {
			t.Fatalf("%s: ledger holds %d after the fill, ordered %d", o.symbol, got.WholeInt(), o.qty.WholeInt())
		}
	}
	for _, o := range st.book {
		if o.side == ledger.SideBuy {
			t.Fatalf("decision after the fills re-bought %s x%d: the strategy did not see its own position", o.symbol, o.qty.WholeInt())
		}
	}
}

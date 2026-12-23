package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp8bWithholdingFeed struct {
	inner    *wp8bBarFeed
	mu       sync.Mutex
	withheld map[string]bool
	day      timeline.Date
	calls    int
}

func (f *wp8bWithholdingFeed) withhold(day timeline.Date, symbols ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.day = day
	f.withheld = make(map[string]bool, len(symbols))
	for _, s := range symbols {
		f.withheld[s] = true
	}
}

func (f *wp8bWithholdingFeed) release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withheld = nil
}

func (f *wp8bWithholdingFeed) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *wp8bWithholdingFeed) FetchDailyDualOHLCV(ctx context.Context, req kis.DualOHLCVRequest) ([]kis.DualDailyBar, error) {
	f.mu.Lock()
	f.calls++
	hide := f.withheld[req.Symbol]
	day := f.day
	f.mu.Unlock()
	rows, err := f.inner.FetchDailyDualOHLCV(ctx, req)
	if err != nil || !hide {
		return rows, err
	}
	out := rows[:0:0]
	for _, r := range rows {
		if r.Bar.Date != day {
			out = append(out, r)
		}
	}
	return out, nil
}

func wp8bPersistedAdapterJSON(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var snap liveLedgerSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(snap.StrategyState.Adapter)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func wp8bAllSymbols(u []liveUniverseMember) []string {
	out := make([]string, len(u))
	for i, m := range u {
		out[i] = m.symbol
	}
	return out
}

func TestWP8bAdapterSessionMissingOneSymbolBarIsNotDecidedUntilItIsPublished(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	universe := wp8bETFUniverse()
	days := wp8bSessionsEndingAt(timeline.MakeDate(2026, time.December, 18), 90)
	bars := wp8bSynthBars(wp8bRegimePaths(universe), days)
	initCash, _ := fixed.CashFromInt(100_000_000)
	res, rec := wp8bCourtRun(t, "etf_risk_parity", bars, initCash, instrument.MarketKRXETF)

	v, f := wp8bSetupLive(t, 100_000_000)
	feed := &wp8bWithholdingFeed{inner: &wp8bBarFeed{bars: bars}}
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, feed, "")
	decisionsWithOrders := 0
	var prevDecided timeline.Date
	for _, session := range days[5:] {
		c.runner.led = wp8bCourtLedgerAt(t, res, initCash, days, session)
		before := wp8bPersistedAdapterJSON(t, f.ledger)
		feed.withhold(session, "114800")
		if err := c.poll(wp8bKST(session, 18, 0, 1)); err == nil {
			t.Fatalf("session %s: poll with 114800's session bar missing must fail, it decided %+v", session.ISO(), c.runner.state.adapter)
		}
		if st := c.runner.state.adapter; st != nil && st.decidedThrough != prevDecided {
			t.Fatalf("session %s: a decision was recorded through %s on a universe missing 114800's session bar", session.ISO(), st.decidedThrough.ISO())
		}
		if after := wp8bPersistedAdapterJSON(t, f.ledger); !bytes.Equal(before, after) {
			t.Fatalf("session %s: the persisted adapter decision changed on a refused decision: %s -> %s", session.ISO(), before, after)
		}

		feed.release()
		callsBefore := feed.callCount()
		if err := c.poll(wp8bKST(session, 18, 5, 0)); err != nil {
			t.Fatalf("session %s: poll after the bar is published: %v", session.ISO(), err)
		}
		if got := feed.callCount() - callsBefore; got != 1 {
			t.Fatalf("session %s: the follow-up poll fetched %d symbols, want only the one that was missing", session.ISO(), got)
		}
		st := c.runner.state.adapter
		if st == nil || st.decidedThrough != session {
			t.Fatalf("session %s: no decision once every session bar was published: %+v", session.ISO(), st)
		}
		got := wp8bBookOrders(st)
		want := wp8bCourtOrdersOn(rec, session)
		if strings.Join(got, ";") != strings.Join(want, ";") {
			t.Fatalf("session %s: live book %v, court decision %v", session.ISO(), got, want)
		}
		if len(got) > 0 {
			decisionsWithOrders++
		}
		prevDecided = session
	}
	if decisionsWithOrders < 3 {
		t.Fatalf("scenario too weak: %d decisions with orders", decisionsWithOrders)
	}
}

func TestWP8bAdapterSessionBarsPublishedAfterTheFirstPollAreRefetched(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	universe := wp8bETFUniverse()
	mon := timeline.MakeDate(2026, time.December, 21)
	v, f := wp8bSetupLive(t, 100_000_000)
	feed := &wp8bWithholdingFeed{inner: &wp8bBarFeed{bars: wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(mon, 80))}}
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, feed, "")

	feed.withhold(mon, wp8bAllSymbols(universe)...)
	if err := c.poll(wp8bKST(mon, 18, 0, 1)); err == nil {
		t.Fatalf("a poll before any %s bar is published must fail", mon.ISO())
	}
	if c.runner.state.adapter != nil {
		t.Fatalf("decision recorded before the session bars were published: %+v", c.runner.state.adapter)
	}
	firstCalls := feed.callCount()

	feed.release()
	if err := c.poll(wp8bKST(mon, 18, 5, 0)); err != nil {
		t.Fatalf("poll after the session bars were published: %v", err)
	}
	if got := feed.callCount() - firstCalls; got != len(universe) {
		t.Fatalf("the follow-up poll fetched %d symbols, want all %d responses that lacked the session row", got, len(universe))
	}
	if st := c.runner.state.adapter; st == nil || st.decidedThrough != mon {
		t.Fatalf("late-published session bars must be decided on the next poll, state=%+v", st)
	}
}

func TestWP8bAdapterHaltedSessionRowStillDecides(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bProductionSessionWindows)
	universe := wp8bETFUniverse()
	mon := timeline.MakeDate(2026, time.December, 21)
	bars := wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(mon, 80))
	series := bars["114800"]
	last := &series[len(series)-1]
	prevClose := series[len(series)-2].RawClose
	zeroVol, _ := fixed.NewQty(0)
	last.RawOpen, last.RawHigh, last.RawLow, last.RawClose = prevClose, prevClose, prevClose, prevClose
	last.Volume = zeroVol
	last.IsHalted = true
	last.VerifiedRaw = false

	v, f := wp8bSetupLive(t, 100_000_000)
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, &wp8bBarFeed{bars: bars}, "")
	if err := c.poll(wp8bKST(mon, 18, 0, 1)); err != nil {
		t.Fatalf("a halted session row is a published bar and must not block the decision: %v", err)
	}
	if st := c.runner.state.adapter; st == nil || st.decidedThrough != mon {
		t.Fatalf("decision with a halted session row was not recorded: %+v", st)
	}
	for _, o := range c.runner.state.adapter.book {
		if o.symbol == "114800" {
			t.Fatalf("halted 114800 must not be routed, book=%v", wp8bBookOrders(c.runner.state.adapter))
		}
	}
}

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8bS3LiveStrategyAllowlistAndOnHoldRefusal(t *testing.T) {
	t.Parallel()
	keys := []string{"etf_cta", "etf_risk_parity", "residual_mom"}
	for _, c := range w2etfCases() {
		keys = append(keys, c.key)
	}
	for _, key := range keys {
		name, factory, err := resolveLiveAdapterStrategy(key)
		if err != nil {
			t.Fatalf("bar strategy %s must be selectable live: %v", key, err)
		}
		courtFactory, _ := resolveStrategyFactory(key)
		if name != courtFactory().Name() || factory().Name() != name {
			t.Fatalf("%s resolved to %q, court strategy is %q", key, name, courtFactory().Name())
		}
	}
	for _, key := range []string{"long_short_pair", "nxt_post_disclosure", "flow_smart_money"} {
		if _, _, err := resolveLiveAdapterStrategy(key); err == nil || !strings.Contains(err.Error(), "on hold") {
			t.Fatalf("on-hold strategy %s must be refused as on hold, got %v", key, err)
		}
	}
	for _, key := range []string{"buyback_cliff", "dividend_carry", "cb_refix"} {
		if _, _, err := resolveLiveAdapterStrategy(key); err == nil || !strings.Contains(err.Error(), "disclosure-fact feed") {
			t.Fatalf("event strategy %s must be refused with its missing feed named, got %v", key, err)
		}
	}
	if _, _, err := resolveLiveAdapterStrategy("regime_switch"); err == nil || !strings.Contains(err.Error(), "series") {
		t.Fatalf("regime_switch must be refused with its missing series named, got %v", err)
	}
	for _, key := range []string{"tender", "bogus"} {
		if _, _, err := resolveLiveAdapterStrategy(key); err == nil {
			t.Fatalf("%s must not resolve through the bar adapter", key)
		}
	}
}

func TestWP8bS3RunLiveRefusesUnroutableStrategiesWithUsageExit(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 100_000_000)
	for _, key := range []string{"long_short_pair", "nxt_post_disclosure", "flow_smart_money", "regime_switch", "buyback_cliff"} {
		rc, out := f.run(t, f.adapterArgs(v.srv.URL, key, wp8bETFUniverse()))
		if rc != 2 || !strings.Contains(out, "invalid --strategy") {
			t.Fatalf("%s: rc=%d, want usage exit 2 with invalid --strategy\n%s", key, rc, out)
		}
	}
	if rc, out := f.run(t, f.adapterArgs(v.srv.URL, "etf_cta", nil)); rc != 2 || !strings.Contains(out, "invalid --universe") {
		t.Fatalf("bar strategy without --universe: rc=%d\n%s", rc, out)
	}
	if rc, out := f.run(t, append(f.args(v), "--universe=069500:KRX_ETF")); rc != 2 || !strings.Contains(out, "--universe applies only to bar strategies") {
		t.Fatalf("--universe with tender: rc=%d\n%s", rc, out)
	}
	if got := v.orderPostCount(); got != 0 {
		t.Fatalf("refused strategies sent %d order(s)", got)
	}
}

type wp8bParityCase struct {
	key      string
	universe []liveUniverseMember
	paths    func([]liveUniverseMember) []wp8bPricePath
	costMkt  instrument.Market
	tif      execution.TimeInForce
}

func wp8bParityCases() []wp8bParityCase {
	return []wp8bParityCase{
		{"etf_cta", wp8bETFUniverse(), wp8bRegimePaths, instrument.MarketKRXETF, execution.TIFMOC},
		{"etf_risk_parity", wp8bETFUniverse(), wp8bRegimePaths, instrument.MarketKRXETF, execution.TIFMOC},
		{"residual_mom", wp8bStockUniverse(), wp8bTrendPaths, instrument.MarketKRXKOSPI, execution.TIFDay},
	}
}

type wp8bParityStats struct {
	decisionsWithOrders int
	sells               int
	stopped             bool
}

func wp8bAssertAdapterCourtParity(t *testing.T, tc wp8bParityCase, firstLive int, restartEachSession bool) wp8bParityStats {
	t.Helper()
	days := wp8bSessionsEndingAt(timeline.MakeDate(2026, time.December, 18), 90)
	bars := wp8bSynthBars(tc.paths(tc.universe), days)
	initCash, _ := fixed.CashFromInt(100_000_000)
	res, rec := wp8bCourtRun(t, tc.key, bars, initCash, tc.costMkt)
	final := wp8bCourtLedgerAt(t, res, initCash, days, days[len(days)-1])
	if final.Cash != res.FinalLedger.Cash || len(final.Positions) != len(res.FinalLedger.Positions) {
		t.Fatalf("court ledger replay drifted: cash %d vs %d", final.Cash.Ticks(), res.FinalLedger.Cash.Ticks())
	}

	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	c := newWP8bAdapterRunner(t, v, f, tc.key, tc.universe, &wp8bBarFeed{bars: bars}, "")
	var stats wp8bParityStats
	for _, session := range days[firstLive:] {
		if restartEachSession {
			_, st, err := loadLiveSnapshot(f.ledger)
			if err != nil {
				t.Fatalf("reload snapshot before %s: %v", session.ISO(), err)
			}
			c.runner.state = st
		}
		c.runner.led = wp8bCourtLedgerAt(t, res, initCash, days, session)
		if err := c.poll(wp8bKST(session, 18, 0, 1)); err != nil {
			t.Fatalf("decision poll %s: %v", session.ISO(), err)
		}
		st := c.runner.state.adapter
		if st == nil || st.decidedThrough != session {
			t.Fatalf("live adapter did not decide session %s: %+v", session.ISO(), st)
		}
		got := wp8bBookOrders(st)
		want := wp8bCourtOrdersOn(rec, session)
		if strings.Join(got, ";") != strings.Join(want, ";") {
			t.Fatalf("session %s: live book %v, court decision %v", session.ISO(), got, want)
		}
		for _, o := range st.book {
			if o.tif != tc.tif {
				t.Fatalf("session %s: %s routed with tif %d, court tif %d", session.ISO(), o.symbol, o.tif, tc.tif)
			}
			if o.side == ledger.SideSell {
				stats.sells++
			}
		}
		if len(got) > 0 {
			stats.decisionsWithOrders++
		}
		if len(st.path.stoppedPeaks) > 0 {
			stats.stopped = true
		}
	}
	if stats.decisionsWithOrders < 3 || stats.sells == 0 {
		t.Fatalf("scenario too weak: %d decisions with orders, %d sells", stats.decisionsWithOrders, stats.sells)
	}
	if got := v.orderPostCount(); got != 0 {
		t.Fatalf("decision polls at 18:00 KST sent %d order(s)", got)
	}
	return stats
}

func TestWP8bS3AdapterDecisionsMatchCourtOnTheSameBars(t *testing.T) {
	t.Parallel()
	for _, tc := range wp8bParityCases() {
		t.Run(tc.key, func(t *testing.T) {
			t.Parallel()
			stats := wp8bAssertAdapterCourtParity(t, tc, 5, false)
			if tc.key == "etf_cta" && !stats.stopped {
				t.Fatalf("etf_cta scenario never tripped the trailing stop")
			}
		})
	}
}

func TestWP8bS3AuctionWindowsMapCourtFillModel(t *testing.T) {
	t.Parallel()
	tue := timeline.MakeDate(2026, time.December, 22)
	cases := []struct {
		label   string
		at      time.Time
		opening bool
		closing bool
	}{
		{"tue 08:29:59", wp8bKST(tue, 8, 29, 59), false, false},
		{"tue 08:30:00 opening call", wp8bKST(tue, 8, 30, 0), true, false},
		{"tue 08:59:59 opening call", wp8bKST(tue, 8, 59, 59), true, false},
		{"tue 09:00:00 continuous", wp8bKST(tue, 9, 0, 0), false, false},
		{"tue 15:19:59 continuous", wp8bKST(tue, 15, 19, 59), false, false},
		{"tue 15:20:00 closing call", wp8bKST(tue, 15, 20, 0), false, true},
		{"tue 15:29:59 closing call", wp8bKST(tue, 15, 29, 59), false, true},
		{"tue 15:30:00 closed", wp8bKST(tue, 15, 30, 0), false, false},
		{"saturday 08:45", wp8bKST(timeline.MakeDate(2026, time.December, 26), 8, 45, 0), false, false},
		{"christmas 15:25", wp8bKST(timeline.MakeDate(2026, time.December, 25), 15, 25, 0), false, false},
	}
	for _, tc := range cases {
		got := wp8bProductionSessionWindows(tc.at)
		if got.openingAuction != tc.opening || got.closingAuction != tc.closing {
			t.Fatalf("%s: opening=%v closing=%v, want opening=%v closing=%v", tc.label, got.openingAuction, got.closingAuction, tc.opening, tc.closing)
		}
		if liveAdapterWindowOpen(execution.TIFMOC, got) != tc.closing || liveAdapterWindowOpen(execution.TIFDay, got) != tc.opening {
			t.Fatalf("%s: MOC must route to the closing call and DAY to the opening call", tc.label)
		}
	}
	if liveAdapterWindowOpen(execution.TIFGTC, liveSessionWindows{marketOrders: true, cancels: true, openingAuction: true, closingAuction: true}) {
		t.Fatalf("GTC must never be routable by the live adapter")
	}
}

func TestWP8bS3RunLiveDispatchesEachBarStrategyInItsAuction(t *testing.T) {
	t.Parallel()
	tue := timeline.MakeDate(2026, time.December, 22)
	mon := timeline.MakeDate(2026, time.December, 21)
	cases := []struct {
		key      string
		universe []liveUniverseMember
		paths    func([]liveUniverseMember) []wp8bPricePath
		idleAt   time.Time
		sendAt   time.Time
		ordDvsn  string
		ordUnpr  string
	}{
		{"etf_cta", wp8bETFUniverse(), wp8bTrendPaths, wp8bKST(tue, 8, 45, 0), wp8bKST(tue, 15, 25, 0), "00", "60600"},
		{"etf_risk_parity", wp8bETFUniverse(), wp8bTrendPaths, wp8bKST(tue, 12, 0, 0), wp8bKST(tue, 15, 21, 0), "00", "60600"},
		{"residual_mom", wp8bStockUniverse(), wp8bTrendPaths, wp8bKST(tue, 15, 25, 0), wp8bKST(tue, 8, 45, 0), "01", "0"},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 100_000_000)
			f.windows = wp8bProductionSessionWindows
			days := wp8bSessionsEndingAt(mon, 80)
			cv := newWP8bChartVenue(t, v, wp8bSynthBars(tc.paths(tc.universe), days))

			if rc, out := f.runAt(t, tc.idleAt, f.adapterArgs(cv.srv.URL, tc.key, tc.universe)); rc != 0 {
				t.Fatalf("decision run outside the auction: rc=%d\n%s", rc, out)
			}
			if got := v.orderPostCount(); got != 0 {
				t.Fatalf("%s sent %d order(s) outside its auction window", tc.key, got)
			}
			_, st, err := loadLiveSnapshot(f.ledger)
			if err != nil || st.adapter == nil || st.adapter.decidedThrough != mon || len(st.adapter.book) == 0 {
				t.Fatalf("decision for %s must be persisted before the window opens: err=%v state=%+v", mon.ISO(), err, st)
			}

			if rc, out := f.runAt(t, tc.sendAt, f.adapterArgs(cv.srv.URL, tc.key, tc.universe)); rc != 0 {
				t.Fatalf("dispatch run inside the auction: rc=%d\n%s", rc, out)
			}
			posts := v.posts()
			if len(posts) != len(st.adapter.book) {
				t.Fatalf("%s posted %d order(s), persisted book has %d", tc.key, len(posts), len(st.adapter.book))
			}
			inUniverse := map[string]bool{}
			for _, m := range tc.universe {
				inUniverse[m.symbol] = true
			}
			for _, p := range posts {
				if !inUniverse[p["PDNO"]] || p["ORD_DVSN"] != tc.ordDvsn || p["ORD_UNPR"] != tc.ordUnpr || p["wp8b_side"] != "02" {
					t.Fatalf("unexpected order POST %v", p)
				}
			}
			factory, _ := resolveStrategyFactory(tc.key)
			prefix := factory().Name() + ":" + mon.Compact() + ":"
			for _, intent := range wp8bPreSubmitIntents(t, f.wal) {
				if !strings.HasPrefix(intent, prefix) {
					t.Fatalf("intent %q is not keyed by strategy and decision session %s", intent, prefix)
				}
			}

			if rc, out := f.runAt(t, wp8bKST(timeline.MakeDate(2026, time.December, 26), tc.sendAt.Hour(), tc.sendAt.Minute(), 0), f.adapterArgs(cv.srv.URL, tc.key, tc.universe)); rc != 0 {
				t.Fatalf("weekend run: rc=%d\n%s", rc, out)
			}
			if got := v.orderPostCount(); got != len(posts) {
				t.Fatalf("weekend run sent %d extra order(s)", got-len(posts))
			}
		})
	}
}

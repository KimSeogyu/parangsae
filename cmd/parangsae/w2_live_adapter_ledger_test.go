package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	w2Mon = timeline.MakeDate(2026, time.December, 21)
	w2Tue = timeline.MakeDate(2026, time.December, 22)
	w2Wed = timeline.MakeDate(2026, time.December, 23)
)

func w2SettledLedger(won int64) *ledger.Ledger {
	cash, err := fixed.CashFromInt(won)
	if err != nil {
		panic(err)
	}
	return ledger.New(cash, ledger.AccountingFIFO)
}

func TestW2LiveAdapterRefusesALedgerHoldingOutsideTheUniverse(t *testing.T) {
	t.Parallel()
	universe := wp8bETFUniverse()
	closingCall := wp8bKST(w2Tue, 15, 21, 0)

	t.Run("existing_ledger_state", func(t *testing.T) {
		v, f := wp8bSetupLive(t, 100_000_000)
		f.windows = wp8bProductionSessionWindows
		led := w2SettledLedger(100_600_000)
		w2ApplyFill(t, led, ledger.SideBuy, "005930", 10, 60_000, w2Mon, w2Mon)
		w2SaveLedger(t, f, led, newLiveRuntimeState())
		v.setAccount(100_000_000, map[string]int64{"005930": 10})
		cv := newWP8bChartVenue(t, v, wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Mon, 80)))
		rc, out := f.runAt(t, closingCall, f.adapterArgs(cv.srv.URL, "etf_risk_parity", universe))
		if rc != 2 || !strings.Contains(out, "005930") || !strings.Contains(out, "outside --universe") {
			t.Fatalf("a ledger holding 005930 outside --universe must be refused by name: rc=%d\n%s", rc, out)
		}
		if got := v.orderPostCount(); got != 0 {
			t.Fatalf("refused start sent %d order(s)", got)
		}
	})

	t.Run("bootstrap_leaves_no_ledger_state", func(t *testing.T) {
		v, f := wp8bSetupLive(t, 100_000_000)
		f.windows = wp8bProductionSessionWindows
		if err := os.Remove(f.ledger); err != nil {
			t.Fatal(err)
		}
		v.setAccount(100_000_000, map[string]int64{"005930": 10})
		cv := newWP8bChartVenue(t, v, wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Mon, 80)))
		rc, out := f.runAt(t, closingCall, f.adapterArgs(cv.srv.URL, "etf_risk_parity", universe, "--bootstrap-from-broker"))
		if rc != 2 || !strings.Contains(out, "005930") || !strings.Contains(out, "outside --universe") {
			t.Fatalf("bootstrapping 005930 outside --universe must be refused by name: rc=%d\n%s", rc, out)
		}
		if got := v.orderPostCount(); got != 0 {
			t.Fatalf("refused bootstrap sent %d order(s)", got)
		}
		if _, err := os.Stat(f.ledger); !os.IsNotExist(err) {
			t.Fatalf("a refused bootstrap must not write a ledger snapshot, stat err=%v", err)
		}
	})

	t.Run("universe_member_dropped_on_restart", func(t *testing.T) {
		v, f := wp8bSetupLive(t, 100_000_000)
		f.windows = wp8bProductionSessionWindows
		bars := wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Tue, 80))
		cv := newWP8bChartVenue(t, v, bars)
		c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, nil, cv.srv.URL)
		if err := c.poll(closingCall); err != nil {
			t.Fatalf("entry poll: %v", err)
		}
		v.fillAllOpenAt(w2BarWon(bars, w2Tue, 10_000))
		if err := c.poll(wp8bKST(w2Tue, 15, 31, 0)); err != nil {
			t.Fatalf("fill poll: %v", err)
		}
		entries := v.orderPostCount()
		if err := c.wal.Close(); err != nil {
			t.Fatal(err)
		}
		v.setAccount(c.runner.led.Cash.Ticks()/fixed.Scale, w2HeldWhole(c.runner.led))
		rc, out := f.runAt(t, wp8bKST(w2Tue, 18, 5, 0), f.adapterArgs(cv.srv.URL, "etf_risk_parity", universe[:4], "--cash-tolerance-krw=1000"))
		if rc != 2 || !strings.Contains(out, "360750") || !strings.Contains(out, "outside --universe") {
			t.Fatalf("dropping the held 360750 from --universe must be refused by name: rc=%d\n%s", rc, out)
		}
		_, st, err := loadLiveSnapshot(f.ledger)
		if err != nil {
			t.Fatal(err)
		}
		if st.adapter.decidedThrough != w2Mon || v.orderPostCount() != entries {
			t.Fatalf("a refused start must neither decide nor dispatch: decided=%s posts=%d want %d", st.adapter.decidedThrough.ISO(), v.orderPostCount(), entries)
		}
	})

	t.Run("before_each_decision", func(t *testing.T) {
		v, f := wp8bSetupLive(t, 100_000_000)
		f.windows = wp8bProductionSessionWindows
		c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, &wp8bBarFeed{bars: wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Mon, 80))}, "")
		w2ApplyFill(t, c.runner.led, ledger.SideBuy, "005930", 10, 60_000, w2Mon, w2Mon)
		if err := c.poll(wp8bKST(w2Mon, 18, 0, 1)); err == nil {
			t.Fatal("a decision over a holding outside --universe must fail the poll")
		}
		if c.runner.state.adapter != nil {
			t.Fatalf("a refused decision was recorded: %v", wp8bBookOrders(c.runner.state.adapter))
		}
	})
}

func TestW2RebalanceStrategiesRefuseToSizeOnAnUnmarkedHolding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		key      string
		universe []liveUniverseMember
	}{
		{"etf_cta", wp8bETFUniverse()},
		{"etf_risk_parity", wp8bETFUniverse()},
		{"residual_mom", wp8bStockUniverse()},
	} {
		t.Run(tc.key, func(t *testing.T) {
			days := wp8bSessionsEndingAt(w2Mon, 60)
			bars := wp8bSynthBars(wp8bTrendPaths(tc.universe), days)
			factory, err := resolveStrategyFactory(tc.key)
			if err != nil {
				t.Fatal(err)
			}
			led := w2SettledLedger(100_000_000)
			w2ApplyFill(t, led, ledger.SideBuy, "999990", 10, 60_000, days[0], days[0])
			ad := newLiveStrategyAdapter(factory())
			var seq uint64
			byDay := make(map[timeline.Date][]pit.MarketBar)
			for _, series := range bars {
				for _, b := range series {
					byDay[b.Date] = append(byDay[b.Date], b)
				}
			}
			var orders []execution.OrderRequest
			for _, day := range days {
				orders, err = ad.EvaluateCycle(liveEvalRequest{led: led, availableCashTicks: led.Cash.Ticks(), decision: timeline.NewDecisionTime(day.KSTMarketCloseMicros()), date: day, facts: liveAdapterDayFacts(day, liveAdapterDay{bars: byDay[day]}, &seq)})
			}
			if err == nil || !strings.Contains(err.Error(), "999990") || len(orders) != 0 {
				t.Fatalf("equity with an unmarked holding must fail the decision by symbol, got orders=%d err=%v", len(orders), err)
			}
		})
	}
}

func TestW2LiveAdapterDecidesWhileAHoldingHasNoEarlyWarmupMark(t *testing.T) {
	t.Parallel()
	universe := wp8bETFUniverse()
	held := universe[4].symbol
	halt := func(series []pit.MarketBar, from, to int) {
		zero, _ := fixed.NewQty(0)
		for i := from; i < to; i++ {
			series[i].RawOpen, series[i].RawHigh, series[i].RawLow, series[i].RawClose = series[from-1].RawClose, series[from-1].RawClose, series[from-1].RawClose, series[from-1].RawClose
			series[i].Volume, series[i].IsHalted, series[i].VerifiedRaw = zero, true, false
		}
	}
	for _, tc := range []struct {
		name     string
		shape    func(series []pit.MarketBar) []pit.MarketBar
		acquired int
		prior    bool
	}{
		{"new_listing_bought_after_listing", func(s []pit.MarketBar) []pit.MarketBar { return s[len(s)-30:] }, 5, false},
		{"halted_when_the_window_opens", func(s []pit.MarketBar) []pit.MarketBar { halt(s, 15, 30); return s }, 75, false},
		{"halted_when_the_window_opens_with_adapter_state", func(s []pit.MarketBar) []pit.MarketBar { halt(s, 15, 30); return s }, 75, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 100_000_000)
			f.windows = wp8bProductionSessionWindows
			bars := wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Mon, 80))
			full := bars[held]
			lot := full[len(full)-1-tc.acquired]
			lotDate, lotWon := lot.Date, lot.RawClose.Ticks()/fixed.Scale
			bars[held] = tc.shape(full)
			led := w2SettledLedger(100_000_000)
			w2ApplyFill(t, led, ledger.SideBuy, held, 10, lotWon, lotDate, lotDate)
			st := newLiveRuntimeState()
			if tc.prior {
				st.adapter = &liveAdapterState{strategy: "kr_etf_risk_parity_v1", decidedThrough: instrument.AddKRXTradingDays(w2Mon, -1)}
			}
			w2SaveLedger(t, f, led, st)
			c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, &wp8bBarFeed{bars: bars}, "")
			if err := c.poll(wp8bKST(w2Mon, 18, 0, 1)); err != nil {
				t.Fatalf("warm-up sessions without a mark must not block the decision: %v", err)
			}
			if got := c.runner.state.adapter; got == nil || got.decidedThrough != w2Mon || len(got.book) == 0 {
				t.Fatalf("no decision recorded: %+v", got)
			}
		})
	}
}

func w2PreEntryPeakBars(universe []liveUniverseMember) map[string][]pit.MarketBar {
	return wp8bSynthBars([]wp8bPricePath{{member: universe[0], baseWon: 30_000, stepBps: func(i int) int64 {
		switch {
		case i == 40:
			return -1500
		case i < 40:
			return 30 + wp8bWiggle(i)
		default:
			return 15 + wp8bWiggle(i)
		}
	}}}, wp8bSessionsEndingAt(w2Mon, 80))
}

func TestW2LiveCTAFirstStartIgnoresThePeakBeforeTheLotWasAcquired(t *testing.T) {
	t.Parallel()
	universe := wp8bETFUniverse()[:1]
	sym := universe[0].symbol
	bars := w2PreEntryPeakBars(universe)
	series := bars[sym]
	last := series[len(series)-1].RawClose.Ticks() / fixed.Scale

	t.Run("ledger_state_without_adapter_state", func(t *testing.T) {
		v, f := wp8bSetupLive(t, 100_000_000)
		f.windows = wp8bProductionSessionWindows
		entry := series[len(series)-6]
		led := w2SettledLedger(100_000_000)
		w2ApplyFill(t, led, ledger.SideBuy, sym, 98_000_000/last, entry.RawClose.Ticks()/fixed.Scale, entry.Date, entry.Date)
		w2SaveLedger(t, f, led, newLiveRuntimeState())
		c := newWP8bAdapterRunner(t, v, f, "etf_cta", universe, &wp8bBarFeed{bars: bars}, "")
		if err := c.poll(wp8bKST(w2Mon, 18, 0, 1)); err != nil {
			t.Fatal(err)
		}
		st := c.runner.state.adapter
		if len(st.book) != 0 || len(st.path.stoppedPeaks) != 0 {
			t.Fatalf("a position above its entry price was stopped on a pre-entry peak: book=%v stopped=%v", wp8bBookOrders(st), st.path.stoppedPeaks)
		}
		if peak := st.path.peaks[sym].Ticks() / fixed.Scale; peak >= series[39].RawClose.Ticks()/fixed.Scale || peak < last {
			t.Fatalf("trailing peak %d must come from the sessions since the lot was acquired", peak)
		}
	})

	t.Run("bootstrap_from_broker", func(t *testing.T) {
		v, f := wp8bSetupLive(t, 100_000_000)
		f.windows = wp8bProductionSessionWindows
		if err := os.Remove(f.ledger); err != nil {
			t.Fatal(err)
		}
		v.setSpot(sym, last)
		v.setAccount(2_000_000, map[string]int64{sym: 98_000_000 / last})
		cv := newWP8bChartVenue(t, v, bars)
		rc, out := f.runAt(t, wp8bKST(w2Tue, 15, 21, 0), f.adapterArgs(cv.srv.URL, "etf_cta", universe, "--bootstrap-from-broker"))
		if rc != 0 {
			t.Fatalf("bootstrap run rc=%d\n%s", rc, out)
		}
		if posts := v.posts(); len(posts) != 0 {
			t.Fatalf("a bootstrapped position at target weight must stay untouched, sent %v", posts)
		}
		_, st, err := loadLiveSnapshot(f.ledger)
		if err != nil {
			t.Fatal(err)
		}
		if len(st.adapter.path.stoppedPeaks) != 0 || st.adapter.path.peaks[sym].Ticks()/fixed.Scale != last {
			t.Fatalf("the trailing peak must restart at the decision close %d, got peaks=%v stopped=%v", last, st.adapter.path.peaks, st.adapter.path.stoppedPeaks)
		}
		if !strings.Contains(out, "trailing-stop peaks restart") || !strings.Contains(out, sym) {
			t.Fatalf("the restarted trailing stop must be logged by symbol\n%s", out)
		}
	})
}

func TestW2LiveAdapterUnpersistedDecisionIsHeldUntilItIsSaved(t *testing.T) {
	t.Parallel()
	universe := wp8bETFUniverse()
	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	bars := wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Mon, 80))
	cv := newWP8bChartVenue(t, v, bars)
	feed := &wp8bBarFeed{bars: bars}
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, feed, cv.srv.URL)
	blocker := filepath.Join(f.dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.runner.ledgerStatePath = filepath.Join(blocker, "ledger.json")
	for i := range 2 {
		if err := c.poll(wp8bKST(w2Tue, 15, 21, 30*i)); err == nil {
			t.Fatalf("poll %d with an unwritable --ledger-state must fail", i)
		}
		if got := v.orderPostCount(); got != 0 {
			t.Fatalf("poll %d sent %d order(s) from a decision that was never saved", i, got)
		}
	}
	if feed.calls != len(universe) {
		t.Fatalf("a failed save must keep the fetched session bars, fetched %d symbols for a universe of %d", feed.calls, len(universe))
	}
	c.runner.ledgerStatePath = f.ledger
	if err := c.poll(wp8bKST(w2Tue, 15, 22, 0)); err != nil {
		t.Fatalf("poll after the disk recovers: %v", err)
	}
	if got := v.orderPostCount(); got != len(universe) {
		t.Fatalf("the saved decision must go out in the same closing call, sent %d order(s) want %d", got, len(universe))
	}
}

func TestW2LiveAdapterCapHoldsAtTheDispatchPrice(t *testing.T) {
	t.Parallel()
	const capWon = 5_000_000
	universe := wp8bETFUniverse()
	for mode, flags := range map[string][]string{
		"paper": nil,
		"live":  {"--mode=live", "--confirm-live", "--max-daily-loss-krw=1000000", "--allow-unverified"},
	} {
		t.Run(mode, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 100_000_000)
			f.windows = wp8bProductionSessionWindows
			bars := wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Mon, 80))
			cv := newWP8bChartVenue(t, v, bars)
			spot := w2BarWon(bars, w2Mon, 11_000)
			for sym, won := range spot {
				v.setSpot(sym, won)
			}
			rc, out := f.runAt(t, wp8bKST(w2Tue, 15, 21, 0), f.adapterArgs(cv.srv.URL, "etf_risk_parity", universe, append([]string{"--max-order-krw=5000000"}, flags...)...))
			if rc != 0 || v.orderPostCount() != len(universe) || !strings.Contains(out, "\"mode\":\""+mode+"\"") {
				t.Fatalf("rc=%d posts=%d\n%s", rc, v.orderPostCount(), out)
			}
			for _, p := range v.posts() {
				limit := wp8bBuyLimitWon(spot[p["PDNO"]], instrument.MarketKRXETF, w2Tue)
				if qty := w2OrdQty(t, p); p["ORD_DVSN"] != "00" || p["ORD_UNPR"] != fmt.Sprint(limit) || qty*limit > capWon || (qty+1)*limit <= capWon {
					t.Fatalf("%v is not a limit buy at %d won of the largest quantity under the %d won cap", p, limit, capWon)
				}
				if !strings.Contains(out, fmt.Sprintf("\"limit_price_ticks\":%d", limit*fixed.Scale)) {
					t.Fatalf("the dispatch log does not show the limit of %d won\n%s", limit, out)
				}
			}
		})
	}
}

func TestW2LiveAdapterCappedRetryStaysWithinTheApprovedQuantity(t *testing.T) {
	t.Parallel()
	universe := wp8bETFUniverse()[:1]
	sym := universe[0].symbol
	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	bars := wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Mon, 80))
	cv := newWP8bChartVenue(t, v, bars)
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, nil, cv.srv.URL)
	c.runner.maxOrderKRW, _ = fixed.NotionalFromInt(5_000_000)
	high, low := w2BarWon(bars, w2Mon, 12_000)[sym], w2BarWon(bars, w2Mon, 9_000)[sym]
	v.setSpot(sym, high)
	cv.setRejectNext(1)
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 0)); err != nil {
		t.Fatal(err)
	}
	if cv.rejectedCount() != 1 {
		t.Fatalf("setup: expected one rejected attempt, got %d", cv.rejectedCount())
	}
	v.setSpot(sym, low)
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 30)); err != nil {
		t.Fatal(err)
	}
	if v.orderPostCount() != 1 {
		t.Fatalf("a retry at a lower price must not outgrow the approved intent and close it, accepted=%d", v.orderPostCount())
	}
	if first, retry := w2OrdQty(t, cv.rejected[0]), w2OrdQty(t, v.posts()[0]); retry != first {
		t.Fatalf("retry quantity %d, approved %d", retry, first)
	}
	for won, unpr := range map[int64]string{high: cv.rejected[0]["ORD_UNPR"], low: v.posts()[0]["ORD_UNPR"]} {
		if want := wp8bBuyLimitWon(won, instrument.MarketKRXETF, w2Tue); unpr != fmt.Sprint(want) {
			t.Fatalf("limit %s at a price of %d won, want %d", unpr, won, want)
		}
	}
}

type w2NoSpotQuotes struct{ failing bool }

func (q *w2NoSpotQuotes) FetchSymbolMeta(context.Context, string) (kis.SymbolMeta, error) {
	return kis.SymbolMeta{}, errors.New("no symbol meta")
}

func (q *w2NoSpotQuotes) FetchCurrentPrice(context.Context, string) (fixed.Price, error) {
	if q.failing {
		return fixed.Price{}, errors.New("quote outage")
	}
	return fixed.PriceFromInt(20_000)
}

func (q *w2NoSpotQuotes) FetchSessionQuote(ctx context.Context, symbol string) (kis.SessionQuote, error) {
	return fakeSessionQuote(ctx, q, symbol)
}

func TestW2LiveAdapterQuoteOutageHoldsClosingCallBuysButNotSells(t *testing.T) {
	t.Parallel()
	for name, capWon := range map[string]int64{"with --max-order-krw": 5_000_000, "without a cap": 0} {
		t.Run(name, func(t *testing.T) { w2RequireQuoteOutageHoldsOnlyTheBuy(t, capWon) })
	}
}

func w2RequireQuoteOutageHoldsOnlyTheBuy(t *testing.T, capWon int64) {
	t.Helper()
	universe := wp8bETFUniverse()[:2]
	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	led := w2SettledLedger(100_000_000)
	w2ApplyFill(t, led, ledger.SideBuy, universe[0].symbol, 10, 20_000, w2Mon, w2Mon)
	ten, _ := fixed.QtyFromInt(10)
	px, _ := fixed.PriceFromInt(20_000)
	st := newLiveRuntimeState()
	st.adapter = &liveAdapterState{strategy: "kr_etf_risk_parity_v1", decidedThrough: w2Mon, book: []liveAdapterOrder{
		{symbol: universe[0].symbol, market: instrument.MarketKRXETF, side: ledger.SideSell, tif: execution.TIFMOC, qty: ten, expected: px, reduceOnly: true},
		{symbol: universe[1].symbol, market: instrument.MarketKRXETF, side: ledger.SideBuy, tif: execution.TIFMOC, qty: ten, expected: px},
	}}
	w2SaveLedger(t, f, led, st)
	c := newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, &wp8bBarFeed{}, "")
	quotes := &w2NoSpotQuotes{failing: true}
	c.runner.quotes = quotes
	c.runner.maxOrderKRW, _ = fixed.NotionalFromInt(capWon)
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 0)); err == nil {
		t.Fatal("a buy held back by a quote outage must fail the poll")
	}
	if len(w2SellPosts(v)) != 1 || len(v.buyPosts()) != 0 {
		t.Fatalf("quote outage: sells=%d buys=%d, want the sell alone", len(w2SellPosts(v)), len(v.buyPosts()))
	}
	if sell := w2SellPosts(v)[0]; sell["ORD_DVSN"] != "01" || sell["ORD_UNPR"] != "0" {
		t.Fatalf("a closing-call sell must stay a market order, got %v", sell)
	}
	quotes.failing = false
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 30)); err != nil {
		t.Fatal(err)
	}
	if len(v.buyPosts()) != 1 {
		t.Fatalf("the held buy must go out once quotes recover, buys=%d", len(v.buyPosts()))
	}
	if buy := v.buyPosts()[0]; buy["ORD_DVSN"] != "00" || buy["ORD_UNPR"] != "20200" {
		t.Fatalf("a closing-call buy must be a limit order 1%% above the price, got %v", buy)
	}
}

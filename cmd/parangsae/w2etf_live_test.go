package main

import (
	"context"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2etfDualFeed struct {
	dual map[string][]kis.DualDailyBar
}

func (f w2etfDualFeed) FetchDailyDualOHLCV(_ context.Context, req kis.DualOHLCVRequest) ([]kis.DualDailyBar, error) {
	var out []kis.DualDailyBar
	for _, db := range f.dual[req.Symbol] {
		if !db.Bar.Date.Before(req.FromDate) && !db.Bar.Date.After(req.ToDate) {
			out = append(out, db)
		}
	}
	return out, nil
}

type w2etfAdjustment struct {
	symbol  string
	session int
	payout  int64
	split   int64
	idle    bool
}

func w2etfUniverseMembers(c w2etfStrategyCase) []liveUniverseMember {
	var out []liveUniverseMember
	for _, sym := range c.streamSymbols() {
		out = append(out, liveUniverseMember{symbol: sym, market: instrument.MarketKRXETF})
	}
	slices.SortFunc(out, func(a, b liveUniverseMember) int { return strings.Compare(a.symbol, b.symbol) })
	return out
}

func w2etfStepBps(asset, session int) int64 {
	phase := (session + 17*asset) / 45
	drift := int64(12)
	if (phase+asset)%2 == 1 {
		drift = -11
	}
	amplitude := int64(20 + 15*((asset+phase)%5))
	return drift + amplitude*int64((session+asset)%3-1)
}

func w2etfDualBars(c w2etfStrategyCase, days []timeline.Date, adjustments []w2etfAdjustment) map[string][]kis.DualDailyBar {
	out := make(map[string][]kis.DualDailyBar)
	for i, sym := range c.streamSymbols() {
		volume := int64(400_000)
		if i == 1 {
			volume = 2_000
		}
		won := int64(20_000 + 1_500*i)
		bars := make([]kis.DualDailyBar, len(days))
		factor := make([]float64, len(days))
		var prev int64
		for k, d := range days {
			factor[k] = 1
			if k > 0 {
				step := w2etfStepBps(i, k)
				if sym == w2etfCash {
					step = int64(k % 2)
				}
				won = won * (10_000 + step) / 10_000
			}
			for _, adj := range adjustments {
				if adj.symbol != sym || adj.session != k {
					continue
				}
				if adj.payout > 0 {
					factor[k-1] *= float64(prev-adj.payout) / float64(prev)
					won -= adj.payout
				}
				if adj.split > 0 {
					factor[k-1] /= float64(adj.split)
					won, prev = won/adj.split, prev/adj.split
				}
			}
			cur := wp8bSnapTick(won, instrument.MarketKRXETF, d)
			open := cur
			if prev > 0 {
				open = wp8bSnapTick(prev, instrument.MarketKRXETF, d)
			}
			bars[k] = kis.DualDailyBar{Bar: pit.MarketBar{
				Date: d, Symbol: sym, Market: instrument.MarketKRXETF, RawOpen: open, RawClose: cur,
				RawHigh: wp9Px(max(open.Ticks(), cur.Ticks()) / fixed.Scale), RawLow: wp9Px(min(open.Ticks(), cur.Ticks()) / fixed.Scale),
				PrevClose: open, Volume: wp9Qty(volume), VerifiedRaw: true,
			}}
			won = cur.Ticks() / fixed.Scale
			prev = won
		}
		cumulative := 1.0
		for k := len(days) - 1; k >= 0; k-- {
			cumulative *= factor[k]
			bars[k].AdjClose = wp9Px(int64(math.Round(float64(bars[k].Bar.RawClose.Ticks()) / float64(fixed.Scale) * cumulative)))
		}
		for _, adj := range adjustments {
			if adj.symbol == sym && adj.idle {
				b := &bars[adj.session].Bar
				b.RawOpen, b.RawHigh, b.RawLow = b.RawClose, b.RawClose, b.RawClose
				b.Volume, b.IsHalted, b.VerifiedRaw = fixed.Qty{}, true, false
			}
		}
		out[sym] = bars
	}
	return out
}

func w2etfCourtStream(t *testing.T, dual map[string][]kis.DualDailyBar, days []timeline.Date) (*timeline.Stream, []ledger.CorpAction) {
	t.Helper()
	var facts []timeline.Fact
	var actions []ledger.CorpAction
	symbols := make([]string, 0, len(dual))
	for sym := range dual {
		symbols = append(symbols, sym)
	}
	slices.Sort(symbols)
	for _, sym := range symbols {
		bars, recs, err := ReconcileSymbolTimeline(reconcileRequest{symbol: sym, market: instrument.MarketKRXETF, fromDate: days[0], toDate: days[len(days)-1], kisDualBars: dual[sym]})
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range bars {
			rec, err := streamjsonl.BarRecord(b)
			if err != nil {
				t.Fatal(err)
			}
			recs = append(recs, rec)
		}
		for _, rec := range recs {
			fact, err := rec.Fact()
			if err != nil {
				t.Fatal(err)
			}
			fact.Seq = uint64(len(facts) + 1)
			facts = append(facts, fact)
			if act, ok := fact.Payload.(ledger.CorpAction); ok {
				actions = append(actions, act)
			}
		}
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return stream, actions
}

func w2etfLedgerAt(t *testing.T, res *engine.RunResult, actions []ledger.CorpAction, days []timeline.Date, upTo timeline.Date) *ledger.Ledger {
	t.Helper()
	cash, err := fixed.CashFromInt(100_000_000)
	if err != nil {
		t.Fatal(err)
	}
	led := ledger.New(cash, ledger.AccountingFIFO)
	next := 0
	for _, d := range days {
		if d.After(upTo) {
			break
		}
		if err := led.SettlePending(d); err != nil {
			t.Fatal(err)
		}
		for _, act := range actions {
			if act.Date == d {
				if err := led.ApplyCorpAction(act); err != nil {
					t.Fatal(err)
				}
			}
		}
		for next < len(res.Fills) && res.Fills[next].Date == d {
			if err := led.ApplyFill(res.Fills[next]); err != nil {
				t.Fatal(err)
			}
			next++
		}
	}
	return led
}

func w2etfFirstMonthEndFrom(days []timeline.Date, from int) int {
	for i := from; ; i++ {
		if monthIndex(days[i+1]) != monthIndex(days[i]) {
			return i
		}
	}
}

type w2etfParityRun struct {
	c        w2etfStrategyCase
	days     []timeline.Date
	dual     map[string][]kis.DualDailyBar
	actions  int
	sessions []timeline.Date
}

func (p w2etfParityRun) requireLiveMatchesCourt(t *testing.T) (map[timeline.Date]bool, int) {
	t.Helper()
	stream, actions := w2etfCourtStream(t, p.dual, p.days)
	if len(actions) != p.actions {
		t.Fatalf("reconciler derived %d corporate actions, want all %d: %+v", len(actions), p.actions, actions)
	}
	rec := &wp8bCourtRecorder{inner: w2etfStrategy(t, p.c.key)}
	res, err := engine.Run(stream, rec, w2etfConfig(1000))
	if err != nil {
		t.Fatal(err)
	}
	if final := w2etfLedgerAt(t, res, actions, p.days, p.days[len(p.days)-1]); final.Cash != res.FinalLedger.Cash {
		t.Fatalf("replayed court ledger cash %d, want %d", final.Cash.Ticks(), res.FinalLedger.Cash.Ticks())
	}
	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	live := newWP8bAdapterRunner(t, v, f, p.c.key, w2etfUniverseMembers(p.c), w2etfDualFeed{dual: p.dual}, "")
	decisions, sells := make(map[timeline.Date]bool), 0
	for _, session := range p.sessions {
		_, st, err := loadLiveSnapshot(f.ledger)
		if err != nil {
			t.Fatal(err)
		}
		live.runner.state = st
		live.runner.led = w2etfLedgerAt(t, res, actions, p.days, session)
		if err := live.poll(wp8bKST(session, 18, 0, 1)); err != nil {
			t.Fatalf("decision poll %s: %v", session.ISO(), err)
		}
		got, want := wp8bBookOrders(live.runner.state.adapter), wp8bCourtOrdersOn(rec, session)
		if !slices.Equal(got, want) {
			t.Fatalf("session %s: live book %v, court decision %v", session.ISO(), got, want)
		}
		if len(got) > 0 {
			decisions[session] = true
		}
		for _, o := range live.runner.state.adapter.book {
			if o.side == ledger.SideSell {
				sells++
			}
		}
	}
	return decisions, sells
}

func TestW2ETFAdapterMatchesCourtThroughRestartsDistributionsAndSplits(t *testing.T) {
	t.Parallel()
	days := wp8bSessionsEndingAt(timeline.MakeDate(2026, time.December, 18), 362)
	firstLive := w2etfFirstMonthEndFrom(days, 302)
	secondMonthEnd := w2etfFirstMonthEndFrom(days, firstLive+1)
	for _, c := range w2etfCases() {
		t.Run(c.key, func(t *testing.T) {
			t.Parallel()
			dual := w2etfDualBars(c, days, []w2etfAdjustment{
				{symbol: c.assets[0], session: 150, payout: 400},
				{symbol: c.assets[2], session: 210, split: 5},
				{symbol: c.assets[3], session: secondMonthEnd, payout: 700},
				{symbol: c.assets[1], session: firstLive + 3, split: 2},
				{symbol: w2etfCash, session: secondMonthEnd + 2, payout: 300},
			})
			decisions, sells := w2etfParityRun{c: c, days: days, dual: dual, actions: 5, sessions: days[firstLive : secondMonthEnd+8]}.requireLiveMatchesCourt(t)
			if !decisions[days[firstLive]] || !decisions[days[secondMonthEnd]] || sells == 0 {
				t.Fatalf("scenario too weak: orders on %v and %d sells, want both month-ends and a sale", decisions, sells)
			}
			if c.key != "etf_equal_weight" && len(decisions) < 3 {
				t.Fatalf("scenario too weak: no order worked between the month-ends: %v", decisions)
			}
		})
	}
}

func TestW2ETFLiveKeepsDecidingWhenADistributionMeetsAZeroVolumeSession(t *testing.T) {
	t.Parallel()
	days := wp8bSessionsEndingAt(timeline.MakeDate(2026, time.December, 18), 362)
	firstLive := w2etfFirstMonthEndFrom(days, 302)
	monthEnd := w2etfFirstMonthEndFrom(days, firstLive+1)
	for _, key := range []string{"etf_equal_weight", "etf_risk_parity_v2"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			c := w2etfStrategyCase{key, w2etfMultiAsset}
			dual := w2etfDualBars(c, days, []w2etfAdjustment{
				{symbol: "136340", session: firstLive - 20, idle: true},
				{symbol: "136340", session: firstLive - 19, payout: 700},
				{symbol: "148070", session: firstLive + 4, idle: true},
				{symbol: "148070", session: firstLive + 5, payout: 800},
				{symbol: "143850", session: monthEnd, idle: true},
				{symbol: "143850", session: monthEnd, payout: 900},
			})
			decisions, _ := w2etfParityRun{c: c, days: days, dual: dual, actions: 3, sessions: days[firstLive : monthEnd+4]}.requireLiveMatchesCourt(t)
			if !decisions[days[firstLive]] || !decisions[days[monthEnd]] {
				t.Fatalf("both month-ends must rebalance, orders on %v", decisions)
			}
		})
	}
}

func TestW2ETFLiveRefusesAUniverseThatDiffersFromThePinnedOne(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 100_000_000)
	for _, c := range w2etfCases() {
		pinned := w2etfUniverseMembers(c)
		asStock := slices.Clone(pinned)
		asStock[0].market = instrument.MarketKRXKOSPI
		for label, universe := range map[string][]liveUniverseMember{
			"missing": pinned[1:],
			"foreign": append(slices.Clone(pinned), liveUniverseMember{symbol: "114800", market: instrument.MarketKRXETF}),
			"market":  asStock,
		} {
			rc, out := f.run(t, f.adapterArgs(v.srv.URL, c.key, universe))
			if rc != 2 || !strings.Contains(out, "invalid --universe") {
				t.Fatalf("%s with a %s symbol: rc=%d, want usage exit 2\n%s", c.key, label, rc, out)
			}
		}
	}
	if got := v.orderPostCount(); got != 0 {
		t.Fatalf("refused universes sent %d order(s)", got)
	}
}

func TestW2ETFFirstLiveRunMidMonthTradesTheLastCompletedMonthInTheClosingAuction(t *testing.T) {
	t.Parallel()
	c := w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}
	monday, tuesday := timeline.MakeDate(2026, time.December, 21), timeline.MakeDate(2026, time.December, 22)
	bars := make(map[string][]pit.MarketBar)
	for sym, dual := range w2etfDualBars(c, wp8bSessionsEndingAt(monday, 310), nil) {
		for _, db := range dual {
			bars[sym] = append(bars[sym], db.Bar)
		}
	}
	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	cv := newWP8bChartVenue(t, v, bars)
	args := f.adapterArgs(cv.srv.URL, c.key, w2etfUniverseMembers(c), "--poll-timeout=2m")
	if rc, out := f.runAt(t, wp8bKST(tuesday, 12, 0, 0), args); rc != 0 {
		t.Fatalf("decision run rc=%d\n%s", rc, out)
	}
	_, st, err := loadLiveSnapshot(f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.adapter.book) != len(w2etfMultiAsset) || v.orderPostCount() != 0 {
		t.Fatalf("book %v with %d posts, want twelve persisted buys and nothing sent at noon", wp8bBookOrders(st.adapter), v.orderPostCount())
	}
	if rc, out := f.runAt(t, wp8bKST(tuesday, 15, 21, 0), args); rc != 0 {
		t.Fatalf("closing auction run rc=%d\n%s", rc, out)
	}
	if got := v.orderPostCount(); got != len(w2etfMultiAsset) {
		t.Fatalf("closing auction sent %d orders, want %d", got, len(w2etfMultiAsset))
	}
}

func TestW2ETFSnapshotRejectsAPoisonedMonthlyPlan(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.json")
	cash, err := fixed.CashFromInt(10_000_000)
	if err != nil {
		t.Fatal(err)
	}
	st := newLiveRuntimeState()
	st.adapter = &liveAdapterState{
		strategy: "kr_etf_equal_weight_v1", decidedThrough: timeline.MakeDate(2026, time.December, 18),
		path: liveAdapterPathState{plan: monthlyETFPlan{decidedOn: timeline.MakeDate(2026, time.November, 30), targetShares: map[string]int64{"069500": 12, w2etfCash: 0}}},
	}
	if err := saveLiveSnapshot(path, ledger.New(cash, ledger.AccountingFIFO), st); err != nil {
		t.Fatal(err)
	}
	_, got, err := loadLiveSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	plan := got.adapter.path.plan
	if plan.decidedOn != st.adapter.path.plan.decidedOn || len(plan.targetShares) != 2 || plan.targetShares["069500"] != 12 {
		t.Fatalf("monthly plan lost across a restart: %+v", plan)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, swap := range map[string][2]string{
		"holiday":  {`"decided_on": "2026-11-30"`, `"decided_on": "2026-11-29"`},
		"future":   {`"decided_on": "2026-11-30"`, `"decided_on": "2026-12-21"`},
		"negative": {`"069500": 12`, `"069500": -12`},
		"symbol":   {`"069500": 12`, `"KODEX": 12`},
	} {
		poisoned := strings.Replace(string(raw), swap[0], swap[1], 1)
		if poisoned == string(raw) {
			t.Fatalf("%s: mutation did not apply\n%s", name, raw)
		}
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(poisoned), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := loadLiveSnapshot(p); err == nil {
			t.Fatalf("%s: a poisoned monthly plan must be rejected on load", name)
		}
	}
}

func TestW2ETFPathStateIsRefusedByTheWrongStrategy(t *testing.T) {
	t.Parallel()
	plan := liveAdapterPathState{plan: monthlyETFPlan{decidedOn: timeline.MakeDate(2026, time.November, 30), targetShares: map[string]int64{"069500": 1}}}
	stops := liveAdapterPathState{peaks: map[string]fixed.Price{"069500": wp9Px(30_000)}}
	cta := &etfCTAStrat{hist: newBarHistory(5)}
	for label, err := range map[string]error{
		"plan into etf_cta":          importLiveAdapterPathState(cta, plan),
		"plan into etf_risk_parity":  importLiveAdapterPathState(w2etfStrategy(t, "etf_risk_parity"), plan),
		"stops into a monthly plan":  importLiveAdapterPathState(w2etfStrategy(t, "etf_equal_weight"), stops),
		"no plan at all":             importLiveAdapterPathState(w2etfStrategy(t, "etf_equal_weight"), liveAdapterPathState{}),
		"plan of the other universe": importLiveAdapterPathState(w2etfStrategy(t, "etf_sector_lowvol"), plan),
	} {
		if err == nil {
			t.Fatalf("%s must be refused", label)
		}
	}
	if err := importLiveAdapterPathState(w2etfStrategy(t, "etf_equal_weight"), plan); err != nil {
		t.Fatalf("the owning strategy must restore its plan: %v", err)
	}
}

func TestW2ETFFirstLivePlanCountsHoldingsBookedToday(t *testing.T) {
	t.Parallel()
	c := w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}
	tuesday := timeline.MakeDate(2026, time.December, 22)
	days := wp8bSessionsEndingAt(timeline.MakeDate(2026, time.December, 21), 310)
	dual := w2etfDualBars(c, days, nil)
	held := c.assets[0]
	px := dual[held][len(days)-1].Bar.RawClose.Ticks() / fixed.Scale
	planWithLotsOf := func(acquired timeline.Date) map[string]int64 {
		v, f := wp8bSetupLive(t, 100_000_000)
		f.windows = wp8bProductionSessionWindows
		led := w2SettledLedger(100_000_000)
		w2ApplyFill(t, led, ledger.SideBuy, held, 80_000_000/px, px, acquired, acquired)
		live := newWP8bAdapterRunner(t, v, f, c.key, w2etfUniverseMembers(c), w2etfDualFeed{dual: dual}, "")
		live.runner.led = led
		if err := live.poll(wp8bKST(tuesday, 12, 0, 0)); err != nil {
			t.Fatalf("holding acquired %s: %v", acquired.ISO(), err)
		}
		return live.runner.state.adapter.path.plan.targetShares
	}
	seasoned, bootstrapped := planWithLotsOf(days[len(days)-40]), planWithLotsOf(tuesday)
	if len(seasoned) == 0 || !maps.Equal(seasoned, bootstrapped) {
		t.Fatalf("the first plan must size on the whole account whatever date its lots carry\nlots of an earlier session: %v\nlots booked today by --bootstrap-from-broker: %v", seasoned, bootstrapped)
	}
}

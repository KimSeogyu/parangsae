package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/sim"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestSimStartedAcrossTheMomentTheRowBecomesFinalNeverLatchesAHalt(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight", simPayout(t, simStockETF, simDec28, 300)))
	r.startAndBuy(10_000_000)
	files := []string{"account.json", "ledger.json", "orders.wal.jsonl"}
	before := make(map[string][]byte)
	for _, name := range files {
		before[name] = r.read(name)
	}
	want := simDistribution(simStockETF, simDec28, 300, r.holdingTicks(simStockETF))
	refused, bookedByThePoll := 0, 0
	for crossAfter := 0; ; crossAfter++ {
		for _, name := range files {
			r.restore(name, before[name])
		}
		r.quotes.now = wp8bKST(simDec28, 18, 0, 0)
		calls := 0
		rc, out := r.runWithClock(t, func() time.Time {
			calls++
			if calls <= crossAfter {
				return wp8bKST(simDec28, 17, 59, 59)
			}
			return wp8bKST(simDec28, 18, 0, 0)
		}, r.args())
		if rc != 0 {
			refused++
			if rc != 1 || !strings.Contains(out, sim.ErrDistributionDue.Error()) {
				t.Fatalf("crossing after %d clock reads: rc=%d\n%s", crossAfter, rc, out)
			}
		}
		if reconciled, credited := strings.Index(out, "startup reconciliation passed"), strings.Index(out, "simulated distribution credited to the ledger"); reconciled >= 0 && credited > reconciled {
			bookedByThePoll++
			r.requireBookedOnBothSides(want)
		}
		r.mustAt(simDec28, 18, 5)
		r.requireBookedOnBothSides(want)
		if calls <= crossAfter {
			break
		}
	}
	if refused == 0 || bookedByThePoll == 0 {
		t.Fatalf("scenario too weak: %d crossings met a distribution that was due but not booked, %d were booked by the running poll", refused, bookedByThePoll)
	}
}

func simLedgerRunner(t *testing.T, booked ...sim.Distribution) (*liveRunner, *simScriptedHoldings) {
	t.Helper()
	v, f := wp8bSetupLive(t, 10_000_000)
	c := newWP8bAdapterRunner(t, v, f, "etf_equal_weight", w2etfUniverseMembers(w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}), w2etfDualFeed{}, "")
	holdings := &simScriptedHoldings{booked: booked, errs: []error{nil}}
	c.runner.holdings, c.runner.state.venue = holdings, liveVenueSim
	return c.runner, holdings
}

func simPaid(won, qty int64) sim.Distribution {
	return sim.Distribution{
		Symbol: simStockETF, ExDate: simDec28, CashPerShareTicks: won * fixed.Scale, QtyTicks: qty * fixed.Scale, CashTicks: won * qty * fixed.Scale, Provenance: sim.DistributionProvenance,
	}
}

func TestSimLedgerRefusesADistributionThatTheAccountDoesNotHold(t *testing.T) {
	t.Parallel()
	for name, account := range map[string][]sim.Distribution{"missing": nil, "other amount": {simPaid(301, 40)}, "other shares": {simPaid(300, 41)}} {
		t.Run(name, func(t *testing.T) {
			runner, holdings := simLedgerRunner(t, simPaid(300, 40))
			if err := runner.bookSimDistributions(t.Context()); err != nil {
				t.Fatal(err)
			}
			cash := runner.led.Cash
			holdings.booked = account
			err := runner.pollOnce(t.Context(), wp8bKST(simDec28, 18, 1, 0))
			if err == nil || !strings.Contains(err.Error(), "that the simulated account does not hold") {
				t.Fatalf("want a refusal, got %v", err)
			}
			if runner.led.Cash != cash || runner.state.adapter != nil {
				t.Fatal("a refused poll changed the ledger or decided")
			}
		})
	}
}

func TestSimLedgerCreditThatCannotBeSavedIsRetriedOnce(t *testing.T) {
	t.Parallel()
	runner, _ := simLedgerRunner(t, simPaid(300, 40))
	path, cash := runner.ledgerStatePath, runner.led.Cash.Ticks()
	runner.ledgerStatePath = filepath.Join(t.TempDir(), "gone", "ledger.json")
	if err := os.WriteFile(filepath.Dir(runner.ledgerStatePath), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runner.bookSimDistributions(t.Context()); err == nil {
		t.Fatal("a ledger that cannot be saved must be an error")
	}
	if runner.led.Cash.Ticks() != cash || runner.led.DividendsEarned.Ticks() != 0 || len(runner.state.distributions) != 0 {
		t.Fatal("an unsaved credit stayed in the ledger")
	}
	runner.ledgerStatePath = path
	for range 2 {
		if err := runner.bookSimDistributions(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	led, st, err := loadLiveSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if led.Cash.Ticks() != cash+12_000*fixed.Scale || led.DividendsEarned.Ticks() != 12_000*fixed.Scale || len(st.distributions) != 1 {
		t.Fatalf("saved cash %d, distributions %+v", led.Cash.Ticks(), st.distributions)
	}
}

func TestSimLedgerSnapshotIsRefusedWhenItsDistributionsDoNotAddUp(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight", simPayout(t, simStockETF, simDec28, 300)))
	r.startAndBuy(10_000_000)
	r.mustAt(simDec28, 18, 1)
	good := r.read("ledger.json")
	type document = map[string]any
	book := func(m document) document { return m["distributions"].(document) }
	first := func(m document) document { return book(m)["booked"].([]any)[0].(document) }
	for name, change := range map[string]func(m document){
		"no field":        func(m document) { delete(m, "distributions") },
		"null field":      func(m document) { m["distributions"] = nil },
		"empty section":   func(m document) { m["distributions"] = document{} },
		"no list":         func(m document) { delete(book(m), "booked") },
		"null list":       func(m document) { book(m)["booked"] = nil },
		"no opening":      func(m document) { delete(book(m), "opening_cash_ticks") },
		"null opening":    func(m document) { book(m)["opening_cash_ticks"] = nil },
		"other opening":   func(m document) { book(m)["opening_cash_ticks"] = 1 },
		"unknown section": func(m document) { book(m)["note"] = "x" },
		"dropped":         func(m document) { book(m)["booked"] = []any{} },
		"repeated":        func(m document) { book(m)["booked"] = append(book(m)["booked"].([]any), first(m)) },
		"more per share":  func(m document) { first(m)["cash_per_share_ticks"] = 301 * fixed.Scale },
		"more cash":       func(m document) { first(m)["cash_ticks"] = 1 },
		"closed day":      func(m document) { first(m)["ex_date"] = "2026-12-25" },
		"unmarked":        func(m document) { first(m)["provenance"] = "" },
		"as opening cash": func(m document) { first(m)["in_opening_cash"] = true },
		"unknown field":   func(m document) { first(m)["note"] = "x" },
		"other venue":     func(m document) { delete(m["strategy_state"].(document), "venue") },
	} {
		var m document
		if err := json.Unmarshal(good, &m); err != nil {
			t.Fatal(err)
		}
		change(m)
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		r.restore("ledger.json", raw)
		if _, _, err := loadLiveSnapshot(r.path("ledger.json")); err == nil {
			t.Fatalf("%s: the snapshot was accepted", name)
		}
	}
}

func TestPaperAndLiveLedgersCarryNoDistributions(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "ledger.json")
	st := newLiveRuntimeState()
	led := ledger.New(fixed.NewCash(1_000_000*fixed.Scale), ledger.AccountingFIFO)
	if err := saveLiveSnapshot(path, led, st); err != nil {
		t.Fatal(err)
	}
	if raw := simReadFile(t, path); strings.Contains(raw, "distributions") {
		t.Fatalf("the KIS snapshot format changed\n%s", raw)
	}
	if _, _, err := loadLiveSnapshot(path); err != nil {
		t.Fatal(err)
	}
	plain := simReadFile(t, path)
	for _, named := range []string{`"distributions": null`, `"Distributions": null`, `"distributions": {}`, `"distributions": []`, `"distributions": {"opening_cash_ticks": 0, "booked": []}`} {
		if err := os.WriteFile(path, []byte(strings.Replace(plain, "{", "{"+named+",", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := loadLiveSnapshot(path); err == nil || !strings.Contains(err.Error(), "distributions") {
			t.Fatalf("a KIS snapshot with %s was accepted: %v", named, err)
		}
	}
	st.distributions = []liveBookedDistribution{{Distribution: simPaid(300, 40)}}
	if err := saveLiveSnapshot(path, led, st); err == nil {
		t.Fatal("a KIS ledger must not hold a simulated distribution")
	}
	runner := &liveRunner{led: led, state: newLiveRuntimeState()}
	if err := runner.bookSimDistributions(t.Context()); err != nil || led.DividendsEarned.Ticks() != 0 {
		t.Fatalf("paper and live book no distribution: %v", err)
	}
}

func TestSimDerivationNamesWhyItRefuses(t *testing.T) {
	t.Parallel()
	dual := simDualThroughJanuary("etf_equal_weight", w2etfAdjustment{symbol: simStockETF, session: 200, split: 5})[simStockETF]
	actions, err := simCorporateActions(simStockETF, dual[0].Bar.Market, dual[190:210])
	if err != nil || len(actions) != 1 || actions[0].Kind != ledger.CorpSplit {
		t.Fatalf("want the split of the court data, got %+v, %v", actions, err)
	}
	falling := append(dual[:0:0], dual[190:195]...)
	falling[4].AdjClose = wp9Px(1)
	if _, err := simCorporateActions(simStockETF, dual[0].Bar.Market, falling); !errors.Is(err, sim.ErrCorporateAction) || !errors.Is(err, ErrUnmappedKISAdjFactorJump) {
		t.Fatalf("a falling factor is a corporate action nobody can name, got %v", err)
	}
	falling[4].Bar.RawHigh = wp9Px(1)
	if _, err := simCorporateActions(simStockETF, dual[0].Bar.Market, falling); !errors.Is(err, sim.ErrMarketData) {
		t.Fatalf("a broken bar is not a corporate action, got %v", err)
	}
}

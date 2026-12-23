package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	simStockETF = "069500"
	simBondETF  = "148070"
)

var simLastSession = timeline.MakeDate(2027, time.February, 26)

func simPayout(t *testing.T, symbol string, exDate timeline.Date, won int64) w2etfAdjustment {
	t.Helper()
	session := slices.Index(wp8bSessionsEndingAt(simLastSession, 365), exDate)
	if session < 1 {
		t.Fatalf("%s is not a session of the fixture", exDate.ISO())
	}
	return w2etfAdjustment{symbol: symbol, session: session, payout: won}
}

type simBookedDistribution struct {
	Symbol            string        `json:"symbol"`
	ExDate            timeline.Date `json:"ex_date"`
	CashPerShareTicks int64         `json:"cash_per_share_ticks"`
	QtyTicks          int64         `json:"qty_ticks"`
	CashTicks         int64         `json:"cash_ticks"`
	Provenance        string        `json:"provenance"`
}

func (r *simRun) distributionsIn(name string) []simBookedDistribution {
	r.t.Helper()
	var doc struct {
		Distributions json.RawMessage `json:"distributions"`
	}
	var book struct {
		Booked []simBookedDistribution `json:"booked"`
	}
	if err := json.Unmarshal(r.read(name), &doc); err != nil {
		r.t.Fatal(err)
	}
	target := any(&book)
	if name == "account.json" {
		target = &book.Booked
	}
	if err := json.Unmarshal(doc.Distributions, target); err != nil {
		r.t.Fatal(err)
	}
	return book.Booked
}

func (r *simRun) holdingTicks(symbol string) int64 {
	r.t.Helper()
	return r.account().Holdings[symbol].QtyTicks
}

func simDistribution(symbol string, exDate timeline.Date, won, qtyTicks int64) simBookedDistribution {
	return simBookedDistribution{
		Symbol: symbol, ExDate: exDate, CashPerShareTicks: won * fixed.Scale, QtyTicks: qtyTicks, CashTicks: won * qtyTicks, Provenance: "derived",
	}
}

func (r *simRun) requireBookedOnBothSides(want ...simBookedDistribution) {
	r.t.Helper()
	for _, name := range []string{"account.json", "ledger.json"} {
		if got := r.distributionsIn(name); !slices.Equal(got, want) {
			r.t.Fatalf("%s holds distributions\n%+v, want\n%+v", name, got, want)
		}
	}
	var total int64
	for _, d := range want {
		total += d.CashTicks
	}
	led, _, err := loadLiveSnapshot(r.path("ledger.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	if led.DividendsEarned.Ticks() != total {
		r.t.Fatalf("ledger earned %d ticks of distributions, want %d", led.DividendsEarned.Ticks(), total)
	}
	r.requireLedgerEqualsAccount()
}

func (r *simRun) startAndBuy(cashWon int64) {
	r.t.Helper()
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", fmt.Sprintf("--sim-initial-cash-krw=%d", cashWon))
	r.mustAt(simDec23, 15, 21)
	r.mustAt(simDec23, 18, 1)
	r.mustAt(simDec24, 18, 1)
}

func (r *simRun) courtCashPerShare(symbol string, exDate timeline.Date) int64 {
	r.t.Helper()
	_, actions := w2etfCourtStream(r.t, r.quotes.dual, wp8bSessionsEndingAt(simLastSession, 365))
	for _, act := range actions {
		if act.Symbol == symbol && act.Date == exDate {
			return act.CashPerShare.Ticks() / fixed.Scale
		}
	}
	r.t.Fatalf("the court data has no distribution of %s on %s", symbol, exDate.ISO())
	return 0
}

func (r *simRun) requireSameDistributionsAsTheCourt(cashWon int64) {
	r.t.Helper()
	days := wp8bSessionsEndingAt(simLastSession, 365)
	_, actions := w2etfCourtStream(r.t, r.quotes.dual, days)
	const extraWon = 1_000_000_000
	led := ledger.New(fixed.NewCash((cashWon+extraWon)*fixed.Scale), ledger.AccountingFIFO)
	last := timeline.DateFromKSTMicros(timeline.UtcMicros(r.quotes.now.UnixMicro()))
	for _, d := range days {
		if d.After(last) {
			break
		}
		for _, act := range actions {
			if act.Date == d {
				if err := led.ApplyCorpAction(act); err != nil {
					r.t.Fatal(err)
				}
			}
		}
		for _, o := range r.ordersOf(d) {
			if o.Fill.QtyTicks == 0 {
				continue
			}
			ev := ledger.FillEvent{Date: d, SettleDate: instrument.AddKRXTradingDays(d, 2), Symbol: o.Symbol, Side: ledger.Side(o.Side)}
			var errs [4]error
			ev.Qty, errs[0] = fixed.NewQty(o.Fill.QtyTicks)
			ev.Price, errs[1] = fixed.NewPrice(o.Fill.PriceTicks)
			ev.Fee, errs[2] = fixed.NewNotional(o.Fill.FeeTicks)
			ev.Tax, errs[3] = fixed.NewNotional(o.Fill.TaxTicks)
			if i := slices.IndexFunc(errs[:], func(err error) bool { return err != nil }); i >= 0 {
				r.t.Fatal(errs[i])
			}
			if err := led.ApplyFill(ev); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	pending, err := led.PendingCash()
	if err != nil {
		r.t.Fatal(err)
	}
	simulated, _, err := loadLiveSnapshot(r.path("ledger.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	if led.DividendsEarned != simulated.DividendsEarned || led.DividendsEarned.Ticks() == 0 {
		r.t.Fatalf("the court ledger earns %d ticks on the same fills, the simulation %d", led.DividendsEarned.Ticks(), simulated.DividendsEarned.Ticks())
	}
	if got := led.Cash.Ticks() + pending.Ticks() - extraWon*fixed.Scale; got != r.account().CashTicks {
		r.t.Fatalf("the court ledger holds %d ticks on the same fills, the simulated account %d", got, r.account().CashTicks)
	}
}

func TestSimHoldsThroughAnExDateBooksItOnBothSidesAndKeepsTrading(t *testing.T) {
	t.Parallel()
	for _, strategy := range []string{"etf_equal_weight", "etf_trend_10m"} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			r := newSimRun(t, strategy, simDualThroughJanuary(strategy, simPayout(t, simStockETF, simDec28, 300), simPayout(t, simBondETF, simDec28, 400)))
			r.startAndBuy(10_000_000)
			held := map[string]int64{simStockETF: r.holdingTicks(simStockETF), simBondETF: r.holdingTicks(simBondETF)}
			var want []simBookedDistribution
			for symbol, won := range map[string]int64{simStockETF: 300, simBondETF: 400} {
				if held[symbol] > 0 {
					want = append(want, simDistribution(symbol, simDec28, won, held[symbol]))
				}
			}
			slices.SortFunc(want, func(x, y simBookedDistribution) int { return strings.Compare(x.Symbol, y.Symbol) })
			if len(want) == 0 {
				t.Fatal("scenario too weak: nothing that pays is held")
			}
			for _, at := range [][2]int{{8, 0}, {10, 0}, {15, 45}, {17, 59}} {
				r.mustAt(simDec28, at[0], at[1])
				r.requireBookedOnBothSides()
			}
			cashBefore := r.account().CashTicks
			out := r.mustAt(simDec28, 18, 1)
			r.requireBookedOnBothSides(want...)
			var credited int64
			for _, d := range want {
				credited += d.CashTicks
				line := fmt.Sprintf("\"symbol\":%q,\"ex_date\":\"2026-12-28\",\"cash_per_share\":\"%d\",\"qty_whole\":%d,\"cash\":\"%d\",\"provenance\":\"derived\"", d.Symbol, d.CashPerShareTicks/fixed.Scale, d.QtyTicks/fixed.Scale, d.CashTicks/fixed.Scale)
				if !strings.Contains(out, line) {
					t.Fatalf("the log must name %s\n%s", line, out)
				}
			}
			if got := r.account().CashTicks - cashBefore; got != credited {
				t.Fatalf("cash rose by %d ticks, want %d", got, credited)
			}
			accountAfter := string(r.read("account.json"))
			r.mustAt(simDec28, 18, 5)
			r.mustAt(simDec28, 23, 0)
			r.mustAt(simDec29, 8, 0)
			if string(r.read("account.json")) != accountAfter {
				t.Fatal("a restart after the booking changed the simulated account")
			}
			for _, d := range []timeline.Date{simDec29, simDec30, simJan04, nextKRXSession(simJan04)} {
				r.mustAt(d, 15, 21)
				r.mustAt(d, 18, 1)
			}
			if len(r.ordersOf(simJan04)) == 0 {
				t.Fatal("the January rebalance sent no order")
			}
			r.requireBookedOnBothSides(want...)
			r.requireSameDistributionsAsTheCourt(10_000_000)
			r.quotes.requireQuotesOnly(t)
		})
	}
}

func TestSimCatchesUpOnEveryExDateItMissedInDateOrder(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight",
		simPayout(t, simStockETF, simDec30, 200), simPayout(t, simBondETF, simDec28, 400), simPayout(t, simStockETF, simDec28, 300), simPayout(t, simBondETF, simDec29, 100)))
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	r.mustAt(simDec23, 15, 21)
	r.mustAt(simDec24, 15, 21)
	r.mustAt(simDec24, 18, 1)
	stock, bond := r.holdingTicks(simStockETF), r.holdingTicks(simBondETF)
	if stock == 0 || bond == 0 {
		t.Fatal("scenario too weak: both ETFs must be held over their ex-dates")
	}
	r.mustAt(simJan04, 8, 0)
	perShare := func(symbol string, exDate timeline.Date, paidWon int64) int64 {
		derived := r.courtCashPerShare(symbol, exDate)
		if derived < paidWon-1 || derived > paidWon+1 {
			t.Fatalf("%s on %s derives %d KRW from a payout of %d", symbol, exDate.ISO(), derived, paidWon)
		}
		return derived
	}
	r.requireBookedOnBothSides(
		simDistribution(simStockETF, simDec28, perShare(simStockETF, simDec28, 300), stock), simDistribution(simBondETF, simDec28, perShare(simBondETF, simDec28, 400), bond),
		simDistribution(simBondETF, simDec29, perShare(simBondETF, simDec29, 100), bond), simDistribution(simStockETF, simDec30, perShare(simStockETF, simDec30, 200), stock),
	)
	r.mustAt(simJan04, 15, 21)
	r.mustAt(simJan04, 18, 1)
	r.requireSameDistributionsAsTheCourt(10_000_000)
}

func TestSimCrashAroundADistributionNeitherLosesNorRepeatsIt(t *testing.T) {
	t.Parallel()
	for name, undo := range map[string][]string{
		"before either file was saved":      {"account.json", "ledger.json"},
		"after the account was saved":       {"ledger.json"},
		"after both files were saved":       {},
		"with an account from a backup":     {"account.json"},
		"account saved and days of outage":  {"ledger.json"},
		"neither saved and days of outage ": {"account.json", "ledger.json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight", simPayout(t, simStockETF, simDec28, 300)))
			r.startAndBuy(10_000_000)
			before := map[string][]byte{"account.json": r.read("account.json"), "ledger.json": r.read("ledger.json")}
			r.mustAt(simDec28, 18, 1)
			for _, file := range undo {
				r.restore(file, before[file])
			}
			want := simDistribution(simStockETF, simDec28, 300, r.holdingTicks(simStockETF))
			if strings.Contains(name, "outage") {
				r.mustAt(simJan04, 8, 0)
			} else {
				r.mustAt(simDec28, 18, 5)
			}
			r.requireBookedOnBothSides(want)
			r.mustAt(simJan04, 15, 21)
			r.mustAt(simJan04, 18, 1)
			r.requireBookedOnBothSides(want)
		})
	}
}

func TestSimBooksADistributionLateWhenKISMovesTheFactorLate(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight", simPayout(t, simStockETF, simDec28, 300)))
	r.quotes.lateFactor = map[string]time.Time{simStockETF: wp8bKST(simDec29, 12, 0, 0)}
	r.startAndBuy(10_000_000)
	r.mustAt(simDec28, 18, 1)
	r.requireBookedOnBothSides()
	out := r.mustAt(simDec29, 18, 1)
	r.requireBookedOnBothSides(simDistribution(simStockETF, simDec28, 300, r.holdingTicks(simStockETF)))
	if !strings.Contains(out, "\"level\":\"WARN\",\"msg\":\"simulated distribution booked after its ex-date session\"") {
		t.Fatalf("a late booking must be logged\n%s", out)
	}
	r.mustAt(simDec30, 18, 1)
	r.mustAt(simJan04, 15, 21)
}

func (r *simRun) monthlyTargets() (timeline.Date, map[string]int64) {
	r.t.Helper()
	_, st, err := loadLiveSnapshot(r.path("ledger.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	plan := st.adapter.path.plan
	return plan.decidedOn, plan.targetShares
}

func (r *simRun) equalWeightTargets(session timeline.Date, equityTicks int64) map[string]int64 {
	r.t.Helper()
	strat := newMonthlyETFStrat(monthlyETFSpecs[0])
	for symbol := range r.quotes.dual {
		px, err := fixed.NewPrice(simRawClose(r.t, r.quotes.dual, symbol, session))
		if err != nil {
			r.t.Fatal(err)
		}
		strat.hist.add(symbol, session, px)
	}
	weights, err := strat.rule.weightsBps(strat.hist, strat.universe, monthIndex(session))
	if err != nil {
		r.t.Fatal(err)
	}
	out, err := strat.sizeTargets(fixed.NewCash(equityTicks), weights)
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *simRun) equityTicks(session timeline.Date) int64 {
	r.t.Helper()
	acct := r.account()
	equity := acct.CashTicks
	for symbol, h := range acct.Holdings {
		equity += simRawClose(r.t, r.quotes.dual, symbol, session) * (h.QtyTicks / fixed.Scale)
	}
	return equity
}

func TestSimMonthlyPlanIsSizedWithTheCreditAndKeptAfterwards(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simLiquid(simDualThroughJanuary("etf_equal_weight",
		simPayout(t, simStockETF, simDec28, 300), simPayout(t, simStockETF, simDec30, 700))))
	r.startAndBuy(100_000_000)
	decidedOn, before := r.monthlyTargets()
	r.mustAt(simDec28, 18, 1)
	if day, after := r.monthlyTargets(); day != decidedOn || !equalTargets(before, after) {
		t.Fatalf("a credit inside the month changed the plan of %s from %v to %v of %s", decidedOn.ISO(), before, after, day.ISO())
	}
	r.mustAt(simDec29, 18, 1)
	r.mustAt(simDec30, 18, 1)
	day, targets := r.monthlyTargets()
	booked := r.distributionsIn("ledger.json")
	if day != simDec30 || len(booked) != 2 {
		t.Fatalf("the month-end plan is of %s with %d distributions booked", day.ISO(), len(booked))
	}
	equity := r.equityTicks(simDec30)
	if want := r.equalWeightTargets(simDec30, equity); !equalTargets(targets, want) {
		t.Fatalf("the plan is %v, want %v from an equity that includes the credit", targets, want)
	}
	if without := r.equalWeightTargets(simDec30, equity-booked[1].CashTicks); equalTargets(targets, without) {
		t.Fatal("scenario too weak: the credit does not change any target")
	}
	r.mustAt(simJan04, 15, 21)
	r.mustAt(simJan04, 18, 1)
	r.requireLedgerEqualsAccount()
}

func equalTargets(x, y map[string]int64) bool {
	for symbol := range x {
		if x[symbol] != y[symbol] {
			return false
		}
	}
	return len(x) == len(y)
}

func TestSimStopsAtAStepThatIsOrCouldBeASplit(t *testing.T) {
	t.Parallel()
	plain := simDualThroughJanuary("etf_equal_weight")
	prior := simRawClose(t, plain, simStockETF, simDec24) / fixed.Scale
	split := simPayout(t, simStockETF, simDec28, 0)
	split.split = 2
	for name, adj := range map[string]w2etfAdjustment{
		"split":                               split,
		"a payout that looks like 21 for 20":  simPayout(t, simStockETF, simDec28, (prior+10)/21),
		"a payout that looks like 11 for 10":  simPayout(t, simStockETF, simDec28, (prior+5)/11),
		"more than the derivation calls cash": simPayout(t, simStockETF, simDec28, prior*12/100),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight", adj))
			r.startAndBuy(10_000_000)
			r.mustAt(simDec28, 8, 0)
			account, led := string(r.read("account.json")), string(r.read("ledger.json"))
			for _, at := range [][2]int{{18, 1}, {23, 0}} {
				rc, out := r.at(simDec28, at[0], at[1])
				if rc != 1 || !strings.Contains(out, "this simulated account cannot continue") || !strings.Contains(out, simStockETF+" ") || !strings.Contains(out, "2026-12-28") {
					t.Fatalf("run at %v after the step: rc=%d\n%s", at, rc, out)
				}
			}
			if string(r.read("account.json")) != account || string(r.read("ledger.json")) != led {
				t.Fatal("a refused run changed the account or the ledger")
			}
		})
	}
}

func TestSimBootstrapTakesBookedDistributionsAsOpeningCash(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight",
		simPayout(t, simStockETF, simDec28, 300), simPayout(t, simStockETF, simDec29, 200), simPayout(t, simStockETF, simDec30, 100)))
	r.startAndBuy(10_000_000)
	r.mustAt(simDec28, 18, 1)
	for _, name := range []string{"orders.wal.jsonl", "ledger.json"} {
		r.remove(name)
	}
	r.mustAt(simDec29, 18, 1, "--bootstrap-from-broker")
	qty := r.holdingTicks(simStockETF)
	want := []simBookedDistribution{simDistribution(simStockETF, simDec28, 300, qty), simDistribution(simStockETF, simDec29, 200, qty)}
	if got := r.distributionsIn("ledger.json"); !slices.Equal(got, want) {
		t.Fatalf("the new ledger must know both booked distributions, got %+v", got)
	}
	good := r.read("ledger.json")
	for name, change := range map[string]func(booked []any) []any{
		"an opening distribution is lost":     func(booked []any) []any { return booked[1:] },
		"all opening distributions are lost":  func([]any) []any { return []any{} },
		"an opening distribution became new":  func(booked []any) []any { booked[0].(map[string]any)["in_opening_cash"] = false; return booked },
		"an opening distribution is repeated": func(booked []any) []any { return append(booked, booked[0]) },
	} {
		r.edit("ledger.json", func(m map[string]any) {
			book := m["distributions"].(map[string]any)
			book["booked"] = change(book["booked"].([]any))
		})
		t.Log(name)
		r.requireRefusedUnchanged(simDec29, 18, 3, "load --ledger-state failed", "distribution")
		r.restore("ledger.json", good)
	}
	r.mustAt(simDec30, 18, 1)
	want = append(want, simDistribution(simStockETF, simDec30, 100, qty))
	if got := r.distributionsIn("ledger.json"); !slices.Equal(got, want) {
		t.Fatalf("the ledger holds %+v, want %+v", got, want)
	}
	led, _, err := loadLiveSnapshot(r.path("ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	if led.DividendsEarned.Ticks() != want[2].CashTicks {
		t.Fatalf("only the distribution booked after the bootstrap is income of this ledger, got %d", led.DividendsEarned.Ticks())
	}
	r.requireLedgerEqualsAccount()
}

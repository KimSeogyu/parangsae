package main

import (
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (r *simRun) requireRefusedUnchanged(d timeline.Date, hh, mm int, want ...string) {
	r.t.Helper()
	account, led := string(r.read("account.json")), string(r.read("ledger.json"))
	rc, out := r.at(d, hh, mm)
	if rc != 1 {
		r.t.Fatalf("run at %s %02d:%02d must be refused, rc=%d\n%s", d.ISO(), hh, mm, rc, out)
	}
	for _, part := range want {
		if !strings.Contains(out, part) {
			r.t.Fatalf("the refusal does not say %q\n%s", part, out)
		}
	}
	if string(r.read("account.json")) != account || string(r.read("ledger.json")) != led {
		r.t.Fatal("a refused run changed the account or the ledger")
	}
}

func TestSimBooksNothingFromAReadThatTheFactorMovedIn(t *testing.T) {
	t.Parallel()
	exDate := timeline.MakeDate(2027, time.January, 27)
	r := newSimRun(t, "etf_equal_weight", simTestDual("etf_equal_weight", simLastSession, 365, simPayout(t, simStockETF, exDate, 300)))
	bought := instrument.AddKRXTradingDays(exDate, -129)
	r.mustAt(instrument.AddKRXTradingDays(bought, -1), 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=100000000")
	r.mustAt(bought, 15, 21)
	r.mustAt(bought, 18, 1)
	r.mustAt(instrument.AddKRXTradingDays(exDate, -1), 18, 1)
	held := r.holdingTicks(simStockETF)
	if held == 0 {
		t.Fatal("scenario too weak: the ETF that pays is not held")
	}
	r.quotes.lateFactor = map[string]time.Time{simStockETF: wp8bKST(simLastSession, 23, 0, 0)}
	r.quotes.onChart = func(query url.Values) {
		if query.Get("FID_INPUT_ISCD") == simStockETF && query.Get("FID_ORG_ADJ_PRC") == "0" && query.Get("FID_INPUT_DATE_2") != exDate.Compact() {
			r.quotes.lateFactor = nil
		}
	}
	r.requireRefusedUnchanged(exDate, 18, 1, "startup check of simulated holdings failed", simStockETF, "conflicting duplicate OHLCV row")
	if r.quotes.lateFactor != nil {
		t.Fatal("scenario too weak: the holding was read in one page")
	}
	r.mustAt(exDate, 18, 5)
	r.requireBookedOnBothSides(simDistribution(simStockETF, exDate, 300, held))
	r.mustAt(nextKRXSession(exDate), 18, 1)
	r.requireBookedOnBothSides(simDistribution(simStockETF, exDate, 300, held))
}

func (r *simRun) edit(name string, change func(m map[string]any)) {
	r.t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.read(name), &m); err != nil {
		r.t.Fatal(err)
	}
	change(m)
	raw, err := json.Marshal(m)
	if err != nil {
		r.t.Fatal(err)
	}
	r.restore(name, raw)
}

func TestSimRefusesADistributionDatedAheadOfTheClock(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight", simPayout(t, simStockETF, simDec28, 300)))
	r.startAndBuy(10_000_000)
	r.mustAt(simDec28, 18, 1)
	want := simDistribution(simStockETF, simDec28, 300, r.holdingTicks(simStockETF))
	good := r.read("account.json")
	r.edit("account.json", func(m map[string]any) {
		d := m["distributions"].([]any)[0].(map[string]any)
		d["ex_date"], d["booked_at_us"] = "2026-12-30", wp8bKST(simDec30, 18, 0, 0).UnixMicro()
	})
	r.requireRefusedUnchanged(simDec28, 18, 5, "simulated account file is corrupt", "2026-12-30", "after the current time")
	r.restore("account.json", good)
	r.mustAt(simDec28, 18, 6)
	r.requireBookedOnBothSides(want)
}

func TestSimStopsWhenKISRevisesABookedDistribution(t *testing.T) {
	t.Parallel()
	plain := simDualThroughJanuary("etf_equal_weight")
	full := simDualThroughJanuary("etf_equal_weight", simPayout(t, simStockETF, simDec28, 300))
	prior := simRawClose(t, plain, simStockETF, simDec24) / fixed.Scale
	first := maps.Clone(full)
	first[simStockETF] = slices.Clone(full[simStockETF])
	for i, bar := range first[simStockETF] {
		if raw := bar.Bar.RawClose.Ticks() / fixed.Scale; bar.Bar.Date.Before(simDec28) {
			first[simStockETF][i].AdjClose = wp9Px((raw*(prior-100)*2/prior + 1) / 2)
		}
	}
	r := newSimRun(t, "etf_equal_weight", first)
	r.startAndBuy(10_000_000)
	r.mustAt(simDec28, 18, 1)
	want := simDistribution(simStockETF, simDec28, 100, r.holdingTicks(simStockETF))
	r.requireBookedOnBothSides(want)
	r.quotes.dual = full
	r.requireRefusedUnchanged(simDec29, 18, 1, simStockETF, "2026-12-28", "a distribution of 300 KRW", "100 KRW per share is booked")
	r.quotes.dual = first
	r.mustAt(simDec29, 18, 5)
	r.requireBookedOnBothSides(want)
}

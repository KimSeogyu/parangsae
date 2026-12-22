package main

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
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

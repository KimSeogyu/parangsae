package main

import (
	"os"
	"strings"
	"testing"

	"parangsae/internal/timeline"
)

func simTrendSoldOutBeforeAnExDate(t *testing.T) (*simRun, timeline.Date) {
	t.Helper()
	exDate := nextKRXSession(simJan04)
	session := -1
	for i, db := range simDualThroughJanuary("etf_trend_10m")["148070"] {
		if db.Bar.Date == exDate {
			session = i
		}
	}
	dual := simDualThroughJanuary("etf_trend_10m", w2etfAdjustment{symbol: "148070", session: session, payout: 300})
	for _, bars := range dual {
		for i := range bars {
			bars[i].Bar.Volume = wp9Qty(4_000_000)
		}
	}
	r := newSimRun(t, "etf_trend_10m", dual)
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=100000000")
	for _, d := range []timeline.Date{simDec23, simDec24, simDec28, simDec29, simDec30} {
		r.mustAt(d, 15, 21)
		r.mustAt(d, 18, 1)
	}
	held := r.account().Holdings["148070"].QtyTicks
	r.mustAt(simJan04, 15, 21)
	for _, o := range r.ordersOf(simJan04) {
		if o.Symbol == "148070" && o.QtyTicks == held && held > 0 {
			return r, exDate
		}
	}
	t.Fatal("scenario too weak: 148070 is not sold in full on 2027-01-04")
	return nil, exDate
}

func TestSimSoldPositionSurvivesALaterDistributionWhateverTheHostMissed(t *testing.T) {
	for name, poll := range map[string]bool{"polled on the sale evening": true, "off until the ex-date evening": false} {
		t.Run(name, func(t *testing.T) {
			r, exDate := simTrendSoldOutBeforeAnExDate(t)
			if poll {
				r.mustAt(simJan04, 18, 1)
			}
			r.mustAt(exDate, 18, 1)
			if h, held := r.account().Holdings["148070"]; held {
				t.Fatalf("148070 was sold in full but is still held: %+v", h)
			}
			r.mustAt(nextKRXSession(exDate), 15, 21)
			r.requireLedgerEqualsAccount()
		})
	}
}

func TestSimAccountCanBeBootstrappedAgainAfterItsWALIsLost(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	r.mustAt(simDec23, 15, 21)
	for _, name := range []string{"orders.wal.jsonl", "ledger.json"} {
		if err := os.Remove(r.path(name)); err != nil {
			t.Fatal(err)
		}
	}
	if rc, out := r.at(simDec23, 16, 0, "--bootstrap-from-broker"); rc != 1 || !strings.Contains(out, "still open") {
		t.Fatalf("orders without a final close must block the bootstrap: rc=%d\n%s", rc, out)
	}
	if _, err := os.Stat(r.path("ledger.json")); err == nil {
		t.Fatal("the refused bootstrap wrote a ledger")
	}
	r.mustAt(simJan04, 18, 1, "--bootstrap-from-broker")
	r.requireFilledAtTheClose(simDec23, 9)
	r.requireLedgerEqualsAccount()
	r.mustAt(nextKRXSession(simJan04), 15, 21)
}

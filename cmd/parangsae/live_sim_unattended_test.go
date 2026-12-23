package main

import (
	"net/url"
	"slices"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func TestSimAnIncompleteReadWhileAClosingOrderSettlesNeedsNoOperator(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.startAndBuy(30_000_000)
	r.mustAt(simDec28, 18, 1)
	r.mustAt(simDec29, 18, 1)
	r.mustAt(simDec30, 18, 1)
	held := r.holdingTicks(simStockETF)
	r.mustAt(simJan04, 15, 21)
	if i := slices.IndexFunc(r.ordersOf(simJan04), func(o simAccountOrder) bool { return o.Symbol == simStockETF }); i < 0 || held == 0 {
		t.Fatal("scenario too weak: the January rebalance does not trade a held ETF")
	}
	whole := r.quotes.dual[simStockETF]
	incomplete := slices.Clone(whole)
	for i, row := range incomplete {
		if row.Bar.Date == simDec28 {
			incomplete[i].AdjClose = fixed.Price{}
		}
	}
	served := 0
	r.quotes.onChart = func(query url.Values) {
		r.quotes.dual[simStockETF] = whole
		if query.Get("FID_INPUT_ISCD") == simStockETF && query.Get("FID_ORG_ADJ_PRC") == "0" && served == 0 {
			served++
			r.quotes.dual[simStockETF] = incomplete
		}
	}
	r.mustAt(simJan04, 18, 1)
	if served != 1 {
		t.Fatal("scenario too weak: the incomplete answer was never served")
	}
	r.mustAt(simJan04, 18, 3)
	r.requireFilledAtTheClose(simJan04, len(r.ordersOf(simJan04)))
	r.requireLedgerEqualsAccount()
	r.mustAt(nextKRXSession(simJan04), 15, 21)
}

func TestSimStartBehindTheLastBookingSaysWhenToStartAgain(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight", simPayout(t, simStockETF, simDec28, 300)))
	r.startAndBuy(10_000_000)
	r.mustAt(simDec28, 18, 1)
	r.requireRefusedUnchanged(simDec28, 18, 0, "after the current time 2026-12-28T18:00:00+09:00", "start again after 2026-12-28T18:01:00+09:00")
	r.mustAt(simDec28, 18, 1)
	r.requireBookedOnBothSides(simDistribution(simStockETF, simDec28, 300, r.holdingTicks(simStockETF)))
}

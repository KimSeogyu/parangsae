package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const simInvestedWon = 100_000_000

func newSimLimitRun(t *testing.T, strategy string) *simRun {
	t.Helper()
	r := newSimRun(t, strategy, simLiquid(simDualThroughJanuary(strategy)))
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", fmt.Sprintf("--sim-initial-cash-krw=%d", simInvestedWon))
	return r
}

func (r *simRun) dayIndex(symbol string, d timeline.Date) int {
	r.t.Helper()
	for i, db := range r.quotes.dual[symbol] {
		if db.Bar.Date == d {
			return i
		}
	}
	r.t.Fatalf("no row for %s on %s", symbol, d.ISO())
	return 0
}

func (r *simRun) dispatchPriceWon(symbol string, d timeline.Date) int64 {
	r.t.Helper()
	return r.quotes.dual[symbol][r.dayIndex(symbol, d)].Bar.RawOpen.Ticks() / fixed.Scale
}

func (r *simRun) movePrices(symbol string, d timeline.Date, dispatchWon, closeWon int64) {
	r.t.Helper()
	bars, i := r.quotes.dual[symbol], r.dayIndex(symbol, d)
	reshape := func(i int, openWon, closeWon int64) {
		b := &bars[i].Bar
		b.RawOpen, b.RawClose, bars[i].AdjClose = wp9Px(openWon), wp9Px(closeWon), wp9Px(closeWon)
		b.RawHigh, b.RawLow = wp9Px(max(openWon, closeWon)), wp9Px(min(openWon, closeWon))
	}
	reshape(i, dispatchWon, closeWon)
	reshape(i+1, closeWon, bars[i+1].Bar.RawClose.Ticks()/fixed.Scale)
	bars[i+1].Bar.PrevClose = wp9Px(closeWon)
}

func (r *simRun) limitWon(symbol string, d timeline.Date) int64 {
	r.t.Helper()
	return wp8bBuyLimitWon(r.dispatchPriceWon(symbol, d), instrument.MarketKRXETF, d)
}

func (r *simRun) requireAcceptedAtTheirLimits(session timeline.Date, want int, out string) {
	r.t.Helper()
	orders := r.ordersOf(session)
	if len(orders) != want {
		r.t.Fatalf("%s has %d simulated orders, want %d\n%s", session.ISO(), len(orders), want, out)
	}
	for _, o := range orders {
		limit := r.limitWon(o.Symbol, session)
		if o.State != "Acked" || o.Side != int(ledger.SideBuy) || o.LimitTicks != limit*fixed.Scale {
			r.t.Fatalf("%+v must be an open buy with a limit of %d won", o, limit)
		}
		dispatched := fmt.Sprintf("\"client_order_id\":%q", o.ClientOrderID)
		logged := 0
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, dispatched) && (strings.Contains(line, fmt.Sprintf("\"limit_price\":\"%d\"", limit)) || strings.Contains(line, fmt.Sprintf("\"limit_price_ticks\":%d,", o.LimitTicks)) || strings.Contains(line, fmt.Sprintf("\"limit_price_ticks\":%d}", o.LimitTicks))) {
				logged++
			}
		}
		if logged != 2 {
			r.t.Fatalf("the dispatch and the simulated order must both log the limit of %s, %d lines do\n%s", o.Symbol, logged, out)
		}
	}
}

func (r *simRun) refusedAsMarketOrders(orders []simAccountOrder) []string {
	r.t.Helper()
	free := int64(simInvestedWon) * fixed.Scale
	var refused []string
	for _, o := range orders {
		notional := r.dispatchPriceWon(o.Symbol, o.Session) * 13 / 10 * o.QtyTicks
		fee, err := fixed.MulDivCeil(notional, instrument.DefaultKRXSchedule(instrument.MarketKRXETF).BuyFeeBps.Int64(), fixed.BpsDenom)
		if err != nil {
			r.t.Fatal(err)
		}
		if notional+fee > free {
			refused = append(refused, o.Symbol)
			continue
		}
		free -= notional + fee
	}
	return refused
}

func (r *simRun) requireReconciledRestart(d timeline.Date) {
	r.t.Helper()
	r.mustAt(d, 8, 0)
	r.requireLedgerEqualsAccount()
	r.quotes.requireQuotesOnly(r.t)
}

func TestSimFullyInvestedPlanIsBoughtInOneClosingCallWhereMarketOrdersWouldBeRefused(t *testing.T) {
	t.Parallel()
	for strategy, want := range map[string]struct {
		buys            int
		refusedAsMarket []string
	}{
		"etf_equal_weight": {12, []string{"148070", "192090", "195930"}},
		"etf_trend_10m":    {5, []string{"153130"}},
	} {
		t.Run(strategy, func(t *testing.T) {
			r := newSimLimitRun(t, strategy)
			out := r.mustAt(simDec23, 15, 21)
			r.requireAcceptedAtTheirLimits(simDec23, want.buys, out)
			if got := r.refusedAsMarketOrders(r.ordersOf(simDec23)); !slices.Equal(got, want.refusedAsMarket) {
				t.Fatalf("as market orders %v would be refused, want %v", got, want.refusedAsMarket)
			}
			r.mustAt(simDec23, 18, 1)
			r.requireFilledAtTheClose(simDec23, want.buys)
			r.requireReconciledRestart(simDec24)
		})
	}
}

func TestSimCloseAtOrAboveTheLimitLeavesTheETFForTheNextSession(t *testing.T) {
	t.Parallel()
	r := newSimLimitRun(t, "etf_equal_weight")
	at, above := "069500", "195930"
	r.movePrices(at, simDec23, r.dispatchPriceWon(at, simDec23), r.limitWon(at, simDec23))
	r.movePrices(above, simDec23, r.dispatchPriceWon(above, simDec23), r.limitWon(above, simDec23)+5)
	r.requireAcceptedAtTheirLimits(simDec23, 12, r.mustAt(simDec23, 15, 21))
	out := r.mustAt(simDec23, 18, 1)
	missed := map[string]int64{}
	for _, o := range r.ordersOf(simDec23) {
		if o.State == "Filled" {
			continue
		}
		if o.State != "Expired" || o.EndReason != "close not below the limit price" || o.Fill.QtyTicks != 0 {
			t.Fatalf("unexpected end of %+v", o)
		}
		missed[o.Symbol] = o.QtyTicks
	}
	if len(missed) != 2 || missed[at] == 0 || missed[above] == 0 || r.holdingTicks(at) != 0 || r.holdingTicks(above) != 0 {
		t.Fatalf("only %s and %s must stay unbought, got %v\n%s", at, above, missed, out)
	}
	r.requireReconciledRestart(simDec24)
	r.requireAcceptedAtTheirLimits(simDec24, 2, r.mustAt(simDec24, 15, 21))
	r.mustAt(simDec24, 18, 1)
	r.requireFilledAtTheClose(simDec24, 2)
	for symbol, qty := range missed {
		if held := r.holdingTicks(symbol); held != qty {
			t.Fatalf("%s: %d ticks bought in the next session, %d were missed", symbol, held, qty)
		}
	}
	r.requireReconciledRestart(simDec28)
}

func TestSimPricesUpSinceTheDecisionLeaveTheLastBuyForTheNextSession(t *testing.T) {
	t.Parallel()
	const riseBps = 2 * (rebalanceReserveBps - closingCallBuyLimitBps)
	for strategy, want := range map[string]struct {
		buys int
		last string
	}{"etf_equal_weight": {12, "195930"}, "etf_trend_10m": {5, "153130"}} {
		t.Run(strategy, func(t *testing.T) {
			r := newSimLimitRun(t, strategy)
			for symbol := range r.quotes.dual {
				dispatch := wp8bSnapTick(r.dispatchPriceWon(symbol, simDec23)*(fixed.BpsDenom+riseBps)/fixed.BpsDenom, instrument.MarketKRXETF, simDec23)
				r.movePrices(symbol, simDec23, dispatch.Ticks()/fixed.Scale, simRawClose(t, r.quotes.dual, symbol, simDec23)/fixed.Scale)
			}
			out := r.mustAt(simDec23, 15, 21)
			r.requireAcceptedAtTheirLimits(simDec23, want.buys-1, out)
			if refused := simRefusedBuys(out); !slices.Equal(refused, []string{want.last}) {
				t.Fatalf("refused %v, want the last buy %s\n%s", refused, want.last, out)
			}
			r.mustAt(simDec23, 18, 1)
			r.requireFilledAtTheClose(simDec23, want.buys-1)
			r.requireReconciledRestart(simDec24)
			r.requireAcceptedAtTheirLimits(simDec24, 1, r.mustAt(simDec24, 15, 21))
			r.mustAt(simDec24, 18, 1)
			r.requireFilledAtTheClose(simDec24, 1)
			if r.holdingTicks(want.last) == 0 {
				t.Fatalf("%s is still not held", want.last)
			}
			r.requireReconciledRestart(simDec28)
		})
	}
}

func TestSimRestartsBetweenTheClosingCallAndTheFinalCloseChangeNoLimitOrder(t *testing.T) {
	t.Parallel()
	r := newSimLimitRun(t, "etf_equal_weight")
	r.mustAt(simDec23, 15, 21)
	account := string(r.read("account.json"))
	for _, at := range [][2]int{{15, 22}, {15, 29}, {15, 45}, {17, 59}} {
		r.mustAt(simDec23, at[0], at[1])
		if string(r.read("account.json")) != account {
			t.Fatalf("the restart at %v changed the simulated account", at)
		}
	}
	r.mustAt(simDec23, 18, 0)
	r.requireFilledAtTheClose(simDec23, 12)
	r.requireReconciledRestart(simDec24)
}

func TestSimCrashBeforeTheAnswerSendsTheSameQuantityAtAFreshLimit(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.crashDuringFirstSubmit(0)
	stale := r.limitWon("069500", simDec23)
	r.movePrices("069500", simDec23, stale, simRawClose(t, r.quotes.dual, "069500", simDec23)/fixed.Scale)
	if rc, out := r.at(simDec23, 15, 24); rc != 1 {
		t.Fatalf("rc=%d, want 1 while the order outcome is unknown\n%s", rc, out)
	}
	r.requireAcceptedAtTheirLimits(simDec23, 12, r.mustAt(simDec23, 15, 25, "--reset-halt"))
	retried := r.ordersFor("069500")
	if len(retried) != 1 || retried[0].LimitTicks <= stale*fixed.Scale {
		t.Fatalf("scenario too weak: the limit did not move from %d won: %+v", stale, retried)
	}
	lostAttempts := 0
	for _, line := range strings.Split(string(r.read("orders.wal.jsonl")), "\n") {
		if !strings.Contains(line, "PRE_SUBMIT") || !strings.Contains(line, fmt.Sprintf("\"limit_price_ticks\":%d,", stale*fixed.Scale)) || !strings.Contains(line, ":069500:buy") {
			continue
		}
		lostAttempts++
		if !strings.Contains(line, fmt.Sprintf("\"order_qty_ticks\":%d,", retried[0].QtyTicks)) {
			t.Fatalf("the retry has %d ticks, the lost attempt was %s", retried[0].QtyTicks, line)
		}
	}
	if lostAttempts != 1 {
		t.Fatalf("%d lost attempts at %d won are recorded, want 1", lostAttempts, stale)
	}
	r.mustAt(simDec23, 18, 1)
	r.requireFilledAtTheClose(simDec23, 12)
	r.requireReconciledRestart(simDec24)
}

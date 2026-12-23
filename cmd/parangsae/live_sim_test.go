package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	simDec22 = timeline.MakeDate(2026, time.December, 22)
	simDec23 = timeline.MakeDate(2026, time.December, 23)
	simDec24 = timeline.MakeDate(2026, time.December, 24)
	simDec28 = timeline.MakeDate(2026, time.December, 28)
	simDec29 = timeline.MakeDate(2026, time.December, 29)
	simDec30 = timeline.MakeDate(2026, time.December, 30)
	simJan04 = timeline.MakeDate(2027, time.January, 4)
	simJan05 = timeline.MakeDate(2027, time.January, 5)
	simJan06 = timeline.MakeDate(2027, time.January, 6)
	simJan07 = timeline.MakeDate(2027, time.January, 7)
)

func simDualThroughJanuary(strategy string, adjustments ...w2etfAdjustment) map[string][]kis.DualDailyBar {
	return simTestDual(strategy, timeline.MakeDate(2027, time.February, 26), 365, adjustments...)
}

func simRawClose(t *testing.T, dual map[string][]kis.DualDailyBar, symbol string, d timeline.Date) int64 {
	t.Helper()
	for _, db := range dual[symbol] {
		if db.Bar.Date == d {
			return db.Bar.RawClose.Ticks()
		}
	}
	t.Fatalf("no row for %s on %s", symbol, d.ISO())
	return 0
}

func simStates(orders []simAccountOrder) map[string]int {
	out := make(map[string]int)
	for _, o := range orders {
		out[o.State]++
	}
	return out
}

func simRefusedBuys(out string) []string {
	const marker = "insufficient simulated cash: a limit buy of "
	var symbols []string
	for _, line := range strings.Split(out, "\n") {
		if i := strings.Index(line, marker); i >= 0 {
			symbols = append(symbols, line[i+len(marker):i+len(marker)+6])
		}
	}
	return symbols
}

func (r *simRun) requireFilledAtTheClose(session timeline.Date, want int) {
	r.t.Helper()
	orders := r.ordersOf(session)
	if len(orders) != want {
		r.t.Fatalf("%s has %d simulated orders, want %d: %+v", session.ISO(), len(orders), want, orders)
	}
	for _, o := range orders {
		if o.State != "Filled" || o.Fill.QtyTicks != o.QtyTicks || o.Fill.PriceTicks != simRawClose(r.t, r.quotes.dual, o.Symbol, session) {
			r.t.Fatalf("%s order %+v must fill whole at that session's raw close", session.ISO(), o)
		}
		if isBuy := o.Side == int(ledger.SideBuy); isBuy != (o.LimitTicks > 0) || (isBuy && o.Fill.PriceTicks >= o.LimitTicks) {
			r.t.Fatalf("%s order %+v: a buy fills below its limit and a sell has none", session.ISO(), o)
		}
	}
}

func TestSimEqualWeightTradesReconcilesToTheWonAndNeverReachesTheTradingAPI(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	if out := r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000"); !strings.Contains(out, "\"session\":\"2026-12-22\",\"orders\":12") {
		t.Fatalf("the first evening must decide twelve buys\n%s", out)
	}
	out := r.mustAt(simDec23, 15, 21)
	if got, refused := simStates(r.ordersOf(simDec23)), simRefusedBuys(out); got["Acked"] != 12 || len(got) != 1 || len(refused) != 0 {
		t.Fatalf("closing call accepted %v and refused %v", got, refused)
	}
	if out := r.mustAt(simDec23, 15, 45); simStates(r.ordersOf(simDec23))["Acked"] != 12 || strings.Contains(out, "ERROR") {
		t.Fatalf("orders must stay acknowledged until the daily row is final\n%s", out)
	}
	r.mustAt(simDec24, 7, 30)
	r.requireFilledAtTheClose(simDec23, 12)
	for _, d := range []timeline.Date{simDec24, simDec28} {
		r.mustAt(d, 15, 21)
		r.mustAt(d, 18, 1)
		r.requireFilledAtTheClose(d, 0)
	}
	if held := len(r.account().Holdings); held != 12 {
		t.Fatalf("holds %d ETFs, want 12", held)
	}
	r.mustAt(simDec29, 18, 1)
	r.mustAt(simDec30, 18, 1)
	r.mustAt(simJan04, 15, 21)
	r.mustAt(simJan04, 18, 1)
	r.requireFilledAtTheClose(simJan04, 4)
	sells := 0
	for _, o := range r.ordersOf(simJan04) {
		if o.Side == int(ledger.SideSell) {
			sells++
		}
	}
	if sells == 0 {
		t.Fatal("scenario too weak: the January rebalance sold nothing")
	}
	r.mustAt(nextKRXSession(simJan04), 8, 0)
	r.requireLedgerEqualsAccount()
	r.quotes.requireQuotesOnly(t)
}

func (r *simRun) requireLedgerEqualsAccount() {
	r.t.Helper()
	led, st, err := loadLiveSnapshot(r.path("ledger.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	pending, err := led.PendingCash()
	if err != nil {
		r.t.Fatal(err)
	}
	slack, err := st.wholeWonCostSlackTicks()
	if err != nil {
		r.t.Fatal(err)
	}
	acct := r.account()
	if got := led.Cash.Ticks() + pending.Ticks() + slack; got != acct.CashTicks {
		r.t.Fatalf("ledger cash %d differs from simulated cash %d", got, acct.CashTicks)
	}
	if len(led.Positions) != len(acct.Holdings) {
		r.t.Fatalf("ledger holds %d symbols, account %d", len(led.Positions), len(acct.Holdings))
	}
	for symbol, h := range acct.Holdings {
		if got := livePosQty(led, symbol).Ticks(); got != h.QtyTicks {
			r.t.Fatalf("%s: ledger %d, account %d", symbol, got, h.QtyTicks)
		}
	}
}

func TestSimStartedAtTwoInTheMorningOfDecember23OrdersInThatDaysClosingCall(t *testing.T) {
	t.Parallel()
	for _, strategy := range []string{"etf_equal_weight", "etf_trend_10m"} {
		t.Run(strategy, func(t *testing.T) {
			r := newSimRun(t, strategy, simDualThroughJanuary(strategy))
			if out := r.mustAt(simDec23, 2, 0, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000"); !strings.Contains(out, "\"msg\":\"live adapter decision recorded\",\"simulated\":true,\"session\":\"2026-12-22\"") {
				t.Fatalf("the start itself must decide on the last completed session\n%s", out)
			}
			for _, at := range [][2]int{{8, 35}, {10, 0}, {15, 19}} {
				r.mustAt(simDec23, at[0], at[1])
			}
			if n := len(r.account().Orders); n != 0 {
				t.Fatalf("%d orders went out before the closing call", n)
			}
			r.mustAt(simDec23, 15, 20)
			if n := len(r.ordersOf(simDec23)); n == 0 {
				t.Fatal("no order went out in the first closing call")
			}
			r.quotes.requireQuotesOnly(t)
		})
	}
}

type simSessionResult struct {
	session  timeline.Date
	bought   int
	refused  []string
	idleBps  int64
	accepted int
}

func (r *simRun) tradeSession(d timeline.Date) simSessionResult {
	r.t.Helper()
	refused := simRefusedBuys(r.mustAt(d, 15, 21))
	r.mustAt(d, 18, 1)
	acct := r.account()
	equity := acct.CashTicks
	for symbol, h := range acct.Holdings {
		equity += simRawClose(r.t, r.quotes.dual, symbol, d) * (h.QtyTicks / fixed.Scale)
	}
	res := simSessionResult{session: d, refused: refused, idleBps: acct.CashTicks / (equity / fixed.BpsDenom)}
	for _, o := range r.ordersOf(d) {
		res.accepted++
		if o.Side == int(ledger.SideBuy) && o.Fill.QtyTicks > 0 {
			res.bought++
		}
	}
	return res
}

func simLiquid(dual map[string][]kis.DualDailyBar) map[string][]kis.DualDailyBar {
	for _, bars := range dual {
		for i := range bars {
			bars[i].Bar.Volume = wp9Qty(4_000_000)
		}
	}
	return dual
}

func TestSimLimitBuyingPowerFillsTheMonthlyPlansInTheirFirstSession(t *testing.T) {
	t.Parallel()
	for strategy, want := range map[string][]string{
		"etf_equal_weight": {
			"2026-12-23 bought=12 refused= idle=1.62%",
			"2026-12-24 bought=0 refused= idle=1.62%",
			"2026-12-28 bought=0 refused= idle=1.62%",
			"2026-12-29 bought=0 refused= idle=1.62%",
			"2026-12-30 bought=0 refused= idle=1.62%",
			"2027-01-04 bought=5 refused= idle=1.63%",
			"2027-01-05 bought=0 refused= idle=1.63%",
			"2027-01-06 bought=0 refused= idle=1.63%",
			"2027-01-07 bought=0 refused= idle=1.63%",
		},
		"etf_trend_10m": {
			"2026-12-23 bought=5 refused= idle=1.79%",
			"2026-12-24 bought=0 refused= idle=1.79%",
			"2026-12-28 bought=0 refused= idle=1.79%",
			"2026-12-29 bought=0 refused= idle=1.79%",
			"2026-12-30 bought=0 refused= idle=1.79%",
			"2027-01-04 bought=3 refused= idle=24.48%",
			"2027-01-05 bought=1 refused= idle=24.46%",
			"2027-01-06 bought=0 refused= idle=24.45%",
			"2027-01-07 bought=3 refused= idle=1.45%",
		},
	} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			r := newSimRun(t, strategy, simLiquid(simDualThroughJanuary(strategy)))
			r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=100000000")
			var got []string
			for _, d := range []timeline.Date{simDec23, simDec24, simDec28, simDec29, simDec30, simJan04, simJan05, simJan06, simJan07} {
				s := r.tradeSession(d)
				got = append(got, fmt.Sprintf("%s bought=%d refused=%s idle=%d.%02d%%", s.session.ISO(), s.bought, strings.Join(s.refused, "+"), s.idleBps/100, s.idleBps%100))
			}
			if !slices.Equal(got, want) {
				t.Fatalf("buying power outcome changed:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

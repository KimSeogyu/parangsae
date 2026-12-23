package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestClosingCallBuyLimitIsTheHighestTickAtMostOnePercentAboveThePrice(t *testing.T) {
	t.Parallel()
	for _, market := range []instrument.Market{instrument.MarketKRXETF, instrument.MarketKRXKOSPI, instrument.MarketKRXKOSDAQ} {
		for _, day := range []timeline.Date{timeline.MakeDate(2022, time.June, 2), w2Wed} {
			for won := int64(1); won <= 600_000; won += 1 + won/997 {
				price := wp9Px(won)
				if !instrument.IsOnKRXTickGrid(price, market, day) {
					continue
				}
				limit, err := closingCallBuyLimit(price, market, day)
				if err != nil {
					t.Fatal(err)
				}
				if want := wp8bBuyLimitWon(won, market, day); limit != wp9Px(want) || limit.Ticks() < price.Ticks() {
					t.Fatalf("market %d on %s: limit %d ticks for a price of %d won, want %d won", market, day.ISO(), limit.Ticks(), won, want)
				}
			}
		}
	}
}

type limitRetryCase struct {
	*wp8bClockedRunner
	venue *wp8bVenue
	chart *wp8bChartVenue
	sym   string
	log   *bytes.Buffer
}

func newLimitRetryCase(t *testing.T, spotWon int64) *limitRetryCase {
	t.Helper()
	universe := wp8bETFUniverse()[:1]
	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	cv := newWP8bChartVenue(t, v, wp8bSynthBars(wp8bTrendPaths(universe), wp8bSessionsEndingAt(w2Tue, 80)))
	c := &limitRetryCase{wp8bClockedRunner: newWP8bAdapterRunner(t, v, f, "etf_risk_parity", universe, nil, cv.srv.URL), venue: v, chart: cv, sym: universe[0].symbol, log: &bytes.Buffer{}}
	c.runner.logger = slog.New(slog.NewJSONHandler(c.log, nil))
	v.setSpot(c.sym, spotWon)
	return c
}

func (c *limitRetryCase) requireLimitBuys(t *testing.T, want ...[2]int64) {
	t.Helper()
	posts := c.venue.posts()
	if len(posts) != len(want) {
		t.Fatalf("%d orders were sent, want %d: %v\n%s", len(posts), len(want), posts, c.log)
	}
	for i, w := range want {
		if p := posts[i]; p["wp8b_side"] != "02" || p["ORD_DVSN"] != "00" || p["ORD_QTY"] != fmt.Sprint(w[0]) || p["ORD_UNPR"] != fmt.Sprint(w[1]) {
			t.Fatalf("order %d is %v, want a limit buy of %d at %d won", i, p, w[0], w[1])
		}
	}
	if strings.Contains(c.log.String(), "intent closed by the executor") {
		t.Fatalf("a moved limit closed the intent\n%s", c.log)
	}
}

func TestClosingCallBuyWaitsWhileItsLimitWouldPassTheUpperPriceLimit(t *testing.T) {
	t.Parallel()
	c := newLimitRetryCase(t, 20_000)
	c.venue.upperWon[c.sym] = 20_195
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 0)); err != nil {
		t.Fatalf("a held buy is not a failed poll: %v", err)
	}
	c.requireLimitBuys(t)
	if out := c.log.String(); !strings.Contains(out, "above the day's upper price limit") || !strings.Contains(out, "\"limit_price_ticks\":2020000000000,\"upper_limit_ticks\":2019500000000") {
		t.Fatalf("the held buy must be logged with both prices\n%s", out)
	}
	c.venue.setSpot(c.sym, 19_995)
	if err := c.poll(wp8bKST(w2Tue, 15, 22, 0)); err != nil {
		t.Fatal(err)
	}
	c.requireLimitBuys(t, [2]int64{c.decidedQty(t), 20_190})
	if e := c.lastEntry(t); e.RefPrice != wp9Px(20_190) || e.ExpectedPrice != wp9Px(19_995) {
		t.Fatalf("the executor must judge the order at its limit, got reference %d and expected %d ticks", e.RefPrice.Ticks(), e.ExpectedPrice.Ticks())
	}
}

func (c *limitRetryCase) decidedQty(t *testing.T) int64 {
	t.Helper()
	book := c.runner.state.adapter.book
	if len(book) != 1 || book[0].tif != execution.TIFMOC {
		t.Fatalf("scenario needs one closing-call buy, got %+v", book)
	}
	return book[0].qty.WholeInt()
}

func (c *limitRetryCase) lastEntry(t *testing.T) execution.OrderEntry {
	t.Helper()
	entries := c.runner.uniqueWALOrderEntries()
	if len(entries) == 0 {
		t.Fatal("no order was recorded")
	}
	return entries[len(entries)-1]
}

func TestClosingCallBuyAtExactlyTheUpperPriceLimitIsSent(t *testing.T) {
	t.Parallel()
	c := newLimitRetryCase(t, 20_000)
	c.venue.upperWon[c.sym] = 20_200
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 0)); err != nil {
		t.Fatal(err)
	}
	c.requireLimitBuys(t, [2]int64{c.decidedQty(t), 20_200})
}

func TestClosingCallBuyIsRetriedAtAFreshLimitAfterAPartialFill(t *testing.T) {
	t.Parallel()
	c := newLimitRetryCase(t, 20_000)
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 0)); err != nil {
		t.Fatal(err)
	}
	qty := c.decidedQty(t)
	c.venue.fillOrder("0000001", 30, 30*20_050, 20_050)
	c.venue.expireUnfilledAtClose()
	c.venue.setSpot(c.sym, 20_500)
	if err := c.poll(wp8bKST(w2Tue, 15, 22, 0)); err != nil {
		t.Fatal(err)
	}
	c.requireLimitBuys(t, [2]int64{qty, 20_200}, [2]int64{qty - 30, 20_705})
}

func TestClosingCallBuyIsRetriedAtAFreshLimitAfterAnUnknownOutcome(t *testing.T) {
	t.Parallel()
	c := newLimitRetryCase(t, 20_000)
	c.venue.setOrderMode(wp8bOrderHTTP500)
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 0)); err == nil || !c.guard.IsHalted() {
		t.Fatalf("setup: an answer without an outcome must halt, err=%v", err)
	}
	if err := c.poll(wp8bKST(w2Tue, 15, 24, 0)); err != nil {
		t.Fatal(err)
	}
	if e := c.lastEntry(t); e.State != execution.StatePendingNew || e.Sent {
		t.Fatalf("setup: the unknown order must resolve to unsent, got %+v", e)
	}
	c.operatorReset(t, w2Tue)
	c.venue.setOrderMode(wp8bOrderAck)
	c.venue.setSpot(c.sym, 20_500)
	if err := c.poll(wp8bKST(w2Tue, 15, 25, 0)); err != nil {
		t.Fatal(err)
	}
	qty := c.decidedQty(t)
	c.requireLimitBuys(t, [2]int64{qty, 20_200}, [2]int64{qty, 20_705})
}

func TestCappedClosingCallBuyRetriedAtAHigherPriceShrinksToTheCapAtItsFreshLimit(t *testing.T) {
	t.Parallel()
	c := newLimitRetryCase(t, 20_000)
	c.runner.maxOrderKRW, _ = fixed.NotionalFromInt(5_000_000)
	c.chart.setRejectNext(1)
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 0)); err != nil {
		t.Fatal(err)
	}
	c.venue.setSpot(c.sym, 24_000)
	if err := c.poll(wp8bKST(w2Tue, 15, 22, 0)); err != nil {
		t.Fatal(err)
	}
	qty := c.decidedQty(t)
	if first := c.chart.rejected; len(first) != 1 || first[0]["ORD_QTY"] != fmt.Sprint(qty) || first[0]["ORD_UNPR"] != "20200" || qty <= 5_000_000/24_240 {
		t.Fatalf("scenario too weak: rejected %v of %d decided shares", first, qty)
	}
	c.requireLimitBuys(t, [2]int64{5_000_000 / 24_240, 24_240})
}

type timedQuotes struct {
	liveQuoteProvider
	took       time.Duration
	answeredAt time.Time
}

func (q *timedQuotes) FetchSessionQuote(ctx context.Context, symbol string) (kis.SessionQuote, error) {
	time.Sleep(q.took)
	quote, err := q.liveQuoteProvider.FetchSessionQuote(ctx, symbol)
	q.answeredAt = time.Now()
	return quote, err
}

type deadlinePort struct {
	*kis.Client
	deadlines []time.Time
}

func (p *deadlinePort) SubmitOrder(ctx context.Context, req execution.OrderRequest) (execution.OrderReport, error) {
	deadline, _ := ctx.Deadline()
	p.deadlines = append(p.deadlines, deadline)
	return p.Client.SubmitOrder(ctx, req)
}

func TestClosingCallBuyKeepsItsFullTimeAfterASlowPriceLookup(t *testing.T) {
	c := newLimitRetryCase(t, 20_000)
	client := c.runner.quotes.(*kis.Client)
	quotes := &timedQuotes{liveQuoteProvider: client, took: 50 * time.Millisecond}
	port := &deadlinePort{Client: client}
	guard, err := execution.NewGuardedExecutor(port, execution.LiveSafetyFlags{Mode: execution.ModePaper}, c.wal)
	if err != nil {
		t.Fatal(err)
	}
	guard.SetClock(func() timeline.UtcMicros { return c.nowUs })
	c.runner.guard, c.runner.quotes, c.runner.pollTimeout = guard, quotes, 2*time.Second
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 0)); err != nil {
		t.Fatal(err)
	}
	c.requireLimitBuys(t, [2]int64{c.decidedQty(t), 20_200})
	if want := quotes.answeredAt.Add(liveOrderMinRemaining); port.deadlines[0].Before(want) {
		t.Fatalf("the order had %s less than its own %s after the price lookup", want.Sub(port.deadlines[0]), liveOrderMinRemaining)
	}
}

func TestClosingCallBuyThatMissedItsLimitIsDecidedAgainOnTheNextClose(t *testing.T) {
	t.Parallel()
	c := newLimitRetryCase(t, 20_000)
	if err := c.poll(wp8bKST(w2Tue, 15, 21, 0)); err != nil {
		t.Fatal(err)
	}
	first := c.decidedQty(t)
	if err := c.poll(wp8bKST(w2Tue, 18, 1, 0)); err != nil {
		t.Fatal(err)
	}
	if c.runner.state.adapter.decidedThrough != w2Mon {
		t.Fatal("the next decision must wait while KIS still shows the order as working")
	}
	c.venue.expireUnfilledAtClose()
	if err := c.poll(wp8bKST(w2Tue, 18, 2, 0)); err != nil {
		t.Fatal(err)
	}
	if c.runner.state.adapter.decidedThrough != w2Tue {
		t.Fatalf("the session is not decided\n%s", c.log)
	}
	c.venue.setSpot(c.sym, 20_500)
	if err := c.poll(wp8bKST(w2Wed, 15, 21, 0)); err != nil {
		t.Fatal(err)
	}
	c.requireLimitBuys(t, [2]int64{first, 20_200}, [2]int64{c.decidedQty(t), 20_705})
}

package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

type accountDocument = map[string]any

func (v *venue) reopenEdited(change func(m accountDocument)) error {
	v.t.Helper()
	if err := v.broker.Close(); err != nil {
		v.t.Fatal(err)
	}
	good, err := os.ReadFile(v.path)
	if err != nil {
		v.t.Fatal(err)
	}
	var m accountDocument
	if err := json.Unmarshal(good, &m); err != nil {
		v.t.Fatal(err)
	}
	change(m)
	edited, err := json.Marshal(m)
	if err != nil {
		v.t.Fatal(err)
	}
	if err := os.WriteFile(v.path, edited, 0o600); err != nil {
		v.t.Fatal(err)
	}
	b, openErr := Open(v.config())
	if openErr == nil {
		if err := b.Close(); err != nil {
			v.t.Fatal(err)
		}
	}
	if err := os.WriteFile(v.path, good, 0o600); err != nil {
		v.t.Fatal(err)
	}
	if v.broker, err = Open(v.config()); err != nil {
		v.t.Fatal(err)
	}
	return openErr
}

func TestADistributionIsPaidOnceWhicheverOrderSettlesFirst(t *testing.T) {
	const buy, sell = ledger.SideBuy, ledger.SideSell
	type leg struct {
		day, hour, minute int
		side              ledger.Side
		qty               int64
	}
	for name, tc := range map[string]struct {
		legs         []leg
		entitled     int64
		heldAfter    int64
		closingFills int64
	}{
		"a buy at the close before settles after a full sale on the ex-date": {
			legs: []leg{{22, 15, 25, buy, 50}, {23, 10, 0, sell, 100}}, entitled: 150, heldAfter: 50, closingFills: 50,
		},
		"a sale at the close before settles after the rest was sold on the ex-date": {
			legs: []leg{{22, 15, 25, sell, 60}, {23, 10, 0, sell, 40}}, entitled: 40, heldAfter: 0, closingFills: 60,
		},
		"a buy at the close before settles after another buy on the ex-date": {
			legs: []leg{{22, 10, 0, sell, 100}, {22, 15, 25, buy, 60}, {23, 10, 0, buy, 40}}, entitled: 60, heldAfter: 100, closingFills: 60,
		},
	} {
		t.Run(name, func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.holdBoughtOn21(100)
			v.publish(etf, 10_000, 22, nil)
			for i, l := range tc.legs {
				id := fmt.Sprintf("leg-%d", i)
				if l.minute == 25 {
					id = "closing"
				}
				v.trade(id, l.day, l.hour, l.minute, l.side, l.qty)
			}
			v.publish(etf, 10_000, 23, map[int]int64{23: 300})
			v.now = kst(23, 18, 0, 0)
			v.settleAll()
			v.wantOrder("closing", execution.StateFilled, tc.closingFills, "10000")
			v.wantBooked(paid(etf, 23, 300, tc.entitled))
			if held := v.account().Positions[etf].WholeInt(); held != tc.heldAfter {
				t.Fatalf("holds %d shares, want %d", held, tc.heldAfter)
			}
			v.publish(etf, 10_000, 24, map[int]int64{23: 300})
			v.now = kst(24, 18, 0, 0)
			v.reopen()
			v.wantBooked(paid(etf, 23, 300, tc.entitled))
		})
	}
}

func TestRandomOrdersSettledAtRandomTimesArePaidForEveryNightTheyWereHeld(t *testing.T) {
	sessions := []int{22, 23, 24, 28, 29, 30}
	for seed := range uint64(24) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 1))
			v := newVenue(t, 100_000_000)
			v.holdBoughtOn21(100)
			payouts := map[int]int64{}
			for _, day := range sessions {
				if rng.IntN(2) == 0 {
					payouts[day] = 100 * (1 + rng.Int64N(3))
				}
			}
			for _, day := range sessions {
				v.publish(etf, 10_000, day, payouts)
				for _, at := range [][2]int{{8, 40}, {10, 0}, {15, 25}, {18, 0}} {
					v.now = kst(day, at[0], at[1], 0)
					v.settleSome(rng)
					if at[0] == 18 && rng.IntN(3) == 0 {
						continue
					}
					if _, err := v.broker.VerifyHoldings(context.Background()); err != nil {
						t.Fatalf("%d %v: %v", day, at, err)
					}
					if at[0] < 18 && rng.IntN(2) == 0 {
						v.submitSome(rng)
					}
				}
			}
			v.now = kst(30, 22, 0, 0)
			v.settleAll()
			v.reopen()
			v.wantBooked(v.paidByFills(sessions, payouts)...)
		})
	}
}

func (v *venue) settleSome(rng *rand.Rand) {
	v.t.Helper()
	for _, o := range v.broker.state.Orders {
		if rng.IntN(3) == 0 {
			v.query(o.ClientOrderID)
		}
	}
}

func (v *venue) submitSome(rng *rand.Rand) {
	v.t.Helper()
	side, qty := ledger.SideBuy, 1+rng.Int64N(50)
	if held := v.broker.state.Holdings[etf].QtyTicks / fixed.Scale; held > 0 && rng.IntN(3) > 0 {
		side, qty = ledger.SideSell, held
		if rng.IntN(3) == 0 {
			qty = 1 + rng.Int64N(held)
		}
	}
	_, err := v.submit(fmt.Sprintf("random-%d", len(v.broker.state.Orders)), etf, side, qty)
	if err != nil && !errors.Is(err, execution.ErrOrderRejected) {
		v.t.Fatal(err)
	}
}

func (v *venue) paidByFills(sessions []int, payouts map[int]int64) []Distribution {
	v.t.Helper()
	var want []Distribution
	for _, day := range sessions {
		var held int64
		for _, o := range v.broker.state.Orders {
			if o.isOpen() {
				v.t.Fatalf("order %s is still open", o.ClientOrderID)
			}
			switch {
			case !o.Session.Before(dec(day)):
			case o.Side == ledger.SideBuy:
				held += o.Fill.QtyTicks / fixed.Scale
			default:
				held -= o.Fill.QtyTicks / fixed.Scale
			}
		}
		if payouts[day] > 0 && held > 0 {
			want = append(want, paid(etf, day, payouts[day], held))
		}
	}
	return want
}

func TestAnAccountEditedToHideANightOfAHoldingIsRefusedOnLoad(t *testing.T) {
	firstOrder := func(m accountDocument) accountDocument { return m["orders"].([]any)[0].(accountDocument) }
	sale := accountDocument{"symbol": etf, "market": instrument.MarketKRXETF, "since": "2026-12-21", "through": "2026-12-23"}
	release := func(change func(sold accountDocument)) func(m accountDocument) {
		return func(m accountDocument) {
			sold := accountDocument{}
			for k, x := range sale {
				sold[k] = x
			}
			change(sold)
			m["released_sales"] = []any{sold}
		}
	}
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 22, nil)
	wantRefused := func(name string, change func(m accountDocument)) {
		t.Helper()
		if err := v.reopenEdited(change); !errors.Is(err, ErrAccountCorrupt) {
			t.Fatalf("%s: want ErrAccountCorrupt, got %v", name, err)
		}
	}
	wantRefused("a later start of the holding", func(m accountDocument) {
		m["holdings"].(accountDocument)[etf].(accountDocument)["held_since"] = "2026-12-23"
	})
	wantRefused("another market of the holding", func(m accountDocument) {
		m["holdings"].(accountDocument)[etf].(accountDocument)["market"] = instrument.MarketKRXKOSPI
	})
	wantRefused("a release of shares still held", release(func(sold accountDocument) { delete(sold, "through") }))
	v.trade("exit", 23, 15, 25, ledger.SideSell, 100)
	v.publish(etf, 10_000, 23, nil)
	v.now = kst(23, 18, 0, 0)
	v.settleAll()
	v.wantBooked()
	wantRefused("a later session of the purchase", func(m accountDocument) { firstOrder(m)["session"] = "2026-12-23" })
	wantRefused("another call of the purchase", func(m accountDocument) { firstOrder(m)["call"] = callRegular })
	wantRefused("another market of the purchase", func(m accountDocument) { firstOrder(m)["market"] = instrument.MarketKRXKOSPI })
	wantRefused("a sale before the purchase", func(m accountDocument) {
		firstOrder(m)["session"], firstOrder(m)["accepted_at_us"] = "2026-12-24", kst(24, 15, 25, 0).UnixMicro()
		firstOrder(m)["fill"].(accountDocument)["booked_at_us"] = kst(24, 18, 0, 0).UnixMicro()
	})
	wantRefused("a release before the watch ends", release(func(accountDocument) {}))
	wantRefused("a release of a sale that no order shows", release(func(sold accountDocument) { sold["through"] = "2026-12-22" }))
	v.publish(etf, 10_000, 28, map[int]int64{23: 300})
	v.now = kst(28, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 300, 100))
}

func TestASaleIsWatchedUntilEveryEarlierOrderOfItsSymbolHasEnded(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 22, nil)
	limitUp := v.quotes.spot[etf]
	limitUp.UpperLimit = limitUp.Price
	v.quotes.spot[etf] = limitUp
	v.trade("closing", 22, 15, 25, ledger.SideBuy, 50)
	v.quote(etf, 10_000, 1_000_000)
	v.trade("exit", 23, 10, 0, ledger.SideSell, 100)
	v.publish(etf, 10_000, 30, map[int]int64{23: 300})
	v.now = kst(30, 18, 0, 0).AddDate(0, 2, 0)
	v.wantBooked()
	if len(v.broker.state.ReleasedSales) != 0 {
		t.Fatal("a sale was released while its distribution waits for an open order")
	}
	v.wantOrder("closing", execution.StateExpired, 0, "0")
	v.wantBooked(paid(etf, 23, 300, 100))
	if len(v.broker.state.ReleasedSales) != 1 {
		t.Fatal("the sale must be released once its watch is over and its distribution is booked")
	}
}

func TestASymbolKeepsOneMarket(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 22, nil)
	v.now = kst(22, 10, 0, 0)
	if _, err := v.broker.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "other-market", Symbol: etf, Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: shares(t, 10), Date: dec(22),
	}); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("want ErrOrderRejected, got %v", err)
	}
	v.reopen()
	if n := len(v.broker.state.Orders); n != 1 {
		t.Fatalf("a rejected order was recorded: %d orders", n)
	}
}

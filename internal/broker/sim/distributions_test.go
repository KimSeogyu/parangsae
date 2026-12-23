package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

const bondETF = "148070"

func (v *venue) corporateActions(symbol string, market instrument.Market, rows []kis.DualDailyBar) ([]ledger.CorpAction, error) {
	if market != instrument.MarketKRXETF {
		v.t.Fatalf("the derivation of ETF distributions was asked about %s in market %d", symbol, market)
	}
	var out []ledger.CorpAction
	for i := 1; i < len(rows); i++ {
		day := rows[i].Bar.Date
		switch kis.ClassifyAdjFactorStep(rows[i-1], rows[i]) {
		case kis.AdjFactorDown:
			return nil, fmt.Errorf("%w: factor fell on %s", ErrCorporateAction, day.ISO())
		case kis.AdjFactorUp:
			act := ledger.CorpAction{Date: day, Symbol: symbol, Kind: ledger.CorpSplit}
			if payout := v.payouts[symbol][day]; payout > 0 {
				act.Kind, act.CashPerShare = ledger.CorpCashDividend, won(v.t, payout)
			}
			out = append(out, act)
		}
	}
	return out, nil
}

func (v *venue) publish(symbol string, price int64, through int, payouts map[int]int64) {
	v.t.Helper()
	v.payouts[symbol] = nil
	var rows []rowSpec
	for day := 21; day <= through; day++ {
		if !instrument.IsKRXTradingDay(dec(day)) {
			continue
		}
		price -= payouts[day]
		for i := range rows {
			rows[i].adjClose = (rows[i].adjClose*price*2/(price+payouts[day]) + 1) / 2
		}
		rows = append(rows, flatRow(day, price, price))
		v.setPayout(symbol, day, payouts[day])
	}
	v.replaceRows(symbol, rows...)
}

func paid(symbol string, day int, perShare, qty int64) Distribution {
	return Distribution{
		Symbol: symbol, ExDate: dec(day), CashPerShareTicks: perShare * fixed.Scale, QtyTicks: qty * fixed.Scale,
		CashTicks: perShare * qty * fixed.Scale, Provenance: "derived",
	}
}

func (v *venue) wantBooked(want ...Distribution) {
	v.t.Helper()
	got, err := v.broker.VerifyHoldings(context.Background())
	if err != nil {
		v.t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		v.t.Fatalf("booked %+v, want %+v", got, want)
	}
}

func (v *venue) wantVerifyError(want error) {
	v.t.Helper()
	if _, err := v.broker.VerifyHoldings(context.Background()); !errors.Is(err, want) {
		v.t.Fatalf("want %v, got %v", want, err)
	}
}

func (v *venue) trade(id string, day, hour, minute int, side ledger.Side, qty int64) {
	v.t.Helper()
	v.now = kst(day, hour, minute, 0)
	v.mustSubmit(id, etf, side, qty)
}

func (v *venue) cashTicks() int64 {
	v.t.Helper()
	return v.account().Cash.Ticks()
}

func TestADistributionPaysTheSharesHeldAtTheCloseBeforeItsExDate(t *testing.T) {
	const buy, sell = ledger.SideBuy, ledger.SideSell
	type leg struct {
		day, hour, minute int
		side              ledger.Side
		qty               int64
	}
	for name, tc := range map[string]struct {
		legs []leg
		want []Distribution
	}{
		"held through":                          {nil, []Distribution{paid(etf, 23, 300, 100)}},
		"added to at the close before":          {[]leg{{22, 15, 25, buy, 50}}, []Distribution{paid(etf, 23, 300, 150)}},
		"added to at the ex-date open":          {[]leg{{23, 8, 40, buy, 50}}, []Distribution{paid(etf, 23, 300, 100)}},
		"added to at the ex-date close":         {[]leg{{23, 15, 25, buy, 50}}, []Distribution{paid(etf, 23, 300, 100)}},
		"sold in full at the ex-date open":      {[]leg{{23, 8, 40, sell, 100}}, []Distribution{paid(etf, 23, 300, 100)}},
		"sold in full during the ex-date":       {[]leg{{23, 10, 0, sell, 100}}, []Distribution{paid(etf, 23, 300, 100)}},
		"sold in full at the ex-date close":     {[]leg{{23, 15, 25, sell, 100}}, []Distribution{paid(etf, 23, 300, 100)}},
		"sold in full at the close before":      {[]leg{{22, 15, 25, sell, 100}}, nil},
		"sold in full during the day before":    {[]leg{{22, 10, 0, sell, 100}}, nil},
		"sold in part at the close before":      {[]leg{{22, 15, 25, sell, 40}}, []Distribution{paid(etf, 23, 300, 60)}},
		"sold in part at the ex-date close":     {[]leg{{23, 15, 25, sell, 40}}, []Distribution{paid(etf, 23, 300, 100)}},
		"sold before and bought on the ex-date": {[]leg{{22, 15, 25, sell, 100}, {23, 15, 25, buy, 70}}, nil},
		"sold and bought back the day before":   {[]leg{{22, 10, 0, sell, 100}, {22, 15, 25, buy, 70}}, []Distribution{paid(etf, 23, 300, 70)}},
		"sold and bought back on the ex-date":   {[]leg{{23, 10, 0, sell, 100}, {23, 15, 25, buy, 70}}, []Distribution{paid(etf, 23, 300, 100)}},
	} {
		t.Run(name, func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.holdBoughtOn21(100)
			v.publish(etf, 10_000, 24, map[int]int64{23: 300})
			for i, l := range tc.legs {
				if l.day == 23 {
					v.now = kst(22, 18, 0, 0)
					v.settleAll()
					v.wantBooked()
				}
				v.trade(fmt.Sprintf("leg-%d", i), l.day, l.hour, l.minute, l.side, l.qty)
			}
			v.now = kst(22, 18, 0, 0)
			if len(tc.legs) > 0 && tc.legs[len(tc.legs)-1].day == 23 {
				v.now = kst(23, 17, 59, 59)
			}
			v.settleAll()
			v.wantBooked()
			v.now = kst(23, 18, 0, 0)
			v.settleAll()
			cash := v.broker.state.CashTicks
			v.wantBooked(tc.want...)
			for _, d := range tc.want {
				cash += d.CashTicks
			}
			if got := v.cashTicks(); got != cash {
				t.Fatalf("cash is %d ticks, want %d", got, cash)
			}
			v.now = kst(24, 18, 0, 0)
			v.reopen()
			v.wantBooked(tc.want...)
			if got := v.cashTicks(); got != cash {
				t.Fatalf("cash changed again to %d ticks, want %d", got, cash)
			}
		})
	}
}

func (v *venue) settleAll() {
	v.t.Helper()
	for _, o := range v.broker.state.Orders {
		v.query(o.ClientOrderID)
	}
}

func TestAnOrderStillOpenOverTheExDateIsSettledBeforeTheDistributionIsBooked(t *testing.T) {
	for name, side := range map[string]ledger.Side{"buy": ledger.SideBuy, "sell": ledger.SideSell} {
		t.Run(name, func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.holdBoughtOn21(100)
			v.trade("moc", 22, 15, 25, side, 50)
			v.publish(etf, 10_000, 23, map[int]int64{23: 300})
			v.now = kst(23, 18, 5, 0)
			v.reopen()
			v.wantBooked()
			if open := v.account().OpenOrders; len(open) != 1 {
				t.Fatalf("the order of the day before must still be open, got %+v", open)
			}
			v.wantOrder("moc", execution.StateFilled, 50, "10000")
			want := int64(150)
			if side == ledger.SideSell {
				want = 50
			}
			v.wantBooked(paid(etf, 23, 300, want))
		})
	}
}

func TestSharesBoughtOnTheExDateEarnNothingEvenWhenTheEarlierSaleSettlesAfterThem(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.trade("exit", 22, 15, 25, ledger.SideSell, 100)
	v.publish(etf, 10_000, 23, map[int]int64{23: 300})
	v.now = kst(22, 18, 0, 0)
	v.wantBooked()
	v.trade("back", 23, 10, 0, ledger.SideBuy, 70)
	v.now = kst(23, 18, 0, 0)
	v.settleAll()
	v.wantBooked()
	if held := v.account().Positions[etf].WholeInt(); held != 70 {
		t.Fatalf("holds %d shares, want 70", held)
	}
}

func TestDistributionsMissedDuringAnOutageAreBookedInDateOrder(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.quote(bondETF, 20_000, 1_000_000)
	v.publish(bondETF, 20_000, 21, nil)
	v.now = kst(21, 15, 25, 0)
	v.mustSubmit("bond", bondETF, ledger.SideBuy, 10)
	v.now = kst(21, 18, 0, 0)
	v.wantOrder("bond", execution.StateFilled, 10, "20000")
	var logs bytes.Buffer
	v.broker.cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	v.publish(etf, 10_000, 30, map[int]int64{23: 300, 29: 100})
	v.publish(bondETF, 20_000, 30, map[int]int64{23: 400, 24: 50})
	v.now = kst(30, 18, 0, 0)
	want := []Distribution{paid(etf, 23, 300, 100), paid(bondETF, 23, 400, 10), paid(bondETF, 24, 50, 10), paid(etf, 29, 100, 100)}
	if want[0].Symbol > want[1].Symbol {
		want[0], want[1] = want[1], want[0]
	}
	v.wantBooked(want...)
	at := 0
	for _, d := range want {
		line := fmt.Sprintf("\"symbol\":%q,\"ex_date\":%q,\"cash_per_share\":\"%d\",\"qty_whole\":%d,\"cash\":\"%d\",\"provenance\":\"derived\"", d.Symbol, d.ExDate.ISO(), d.CashPerShareTicks/fixed.Scale, d.QtyTicks/fixed.Scale, d.CashTicks/fixed.Scale)
		next := strings.Index(logs.String()[at:], line)
		if next < 0 {
			t.Fatalf("missing or out of order: %s\n%s", line, logs.String())
		}
		at += next
	}
	v.reopen()
	v.wantBooked(want...)
}

func TestALateFactorIsBookedLateForAHoldingAndForAPositionSoldSince(t *testing.T) {
	for name, sell := range map[string]bool{"still held": false, "sold at the ex-date close": true} {
		t.Run(name, func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.holdBoughtOn21(100)
			v.publish(etf, 10_000, 22, nil)
			if sell {
				v.trade("exit", 23, 15, 25, ledger.SideSell, 100)
			}
			v.replaceRows(etf, flatRow(21, 10_000, 10_000), flatRow(22, 10_000, 10_000), flatRow(23, 9_700, 9_700))
			v.now = kst(23, 18, 0, 0)
			v.settleAll()
			v.wantBooked()
			var logs bytes.Buffer
			v.reopen()
			v.broker.cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
			v.publish(etf, 10_000, 28, map[int]int64{23: 300})
			v.now = kst(28, 18, 0, 0)
			v.wantBooked(paid(etf, 23, 300, 100))
			if !strings.Contains(logs.String(), "\"level\":\"WARN\",\"msg\":\"simulated distribution booked after its ex-date session\"") {
				t.Fatalf("a late booking must stand out in the log\n%s", logs.String())
			}
		})
	}
}

func TestASoldETFIsWatchedForLateFactorsForTwentySessions(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 22, nil)
	v.trade("exit", 22, 15, 25, ledger.SideSell, 100)
	v.now = kst(22, 18, 0, 0)
	v.settleAll()
	v.wantBooked()
	last := instrument.AddKRXTradingDays(dec(22), 20)
	v.now = v.now.AddDate(0, 0, int(instrument.AddKRXTradingDays(last, -1).KSTMarketOpenMicros()-dec(22).KSTMarketOpenMicros())/86_400_000_000)
	v.reopen()
	v.wantBooked()
	if len(v.broker.state.ReleasedSales) != 0 {
		t.Fatal("the sale must be watched until the twentieth session")
	}
	var logs bytes.Buffer
	v.broker.cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	v.now = v.now.AddDate(0, 0, int(last.KSTMarketOpenMicros()-instrument.AddKRXTradingDays(last, -1).KSTMarketOpenMicros())/86_400_000_000)
	v.wantBooked()
	if len(v.broker.state.ReleasedSales) != 1 || !strings.Contains(logs.String(), "no longer watched") {
		t.Fatalf("the watch must end with a log line: %+v\n%s", v.broker.state.ReleasedSales, logs.String())
	}
	reads := v.quotes.rowReads
	v.reopen()
	v.wantBooked()
	if v.quotes.rowReads != reads {
		t.Fatal("a released sale was read again")
	}
}

func TestADistributionThatCannotBePersistedIsBookedOnceLater(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 23, map[int]int64{23: 300})
	v.now = kst(23, 18, 0, 0)
	dir := filepath.Dir(v.path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if got, err := v.broker.VerifyHoldings(context.Background()); err == nil {
		t.Fatalf("an unsaved distribution was reported: %+v", got)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	v.wantBooked(paid(etf, 23, 300, 100))
	v.reopen()
	v.wantBooked(paid(etf, 23, 300, 100))
}

func TestOnlyVerifyHoldingsBooksADistribution(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 23, map[int]int64{23: 300})
	v.now = kst(23, 17, 59, 59)
	v.wantBooked()
	before, err := os.ReadFile(v.path)
	if err != nil {
		t.Fatal(err)
	}
	v.now = kst(23, 18, 0, 0)
	v.wantAccountError(ErrDistributionDue)
	v.now = kst(24, 15, 25, 0)
	if _, err := v.submit("next", etf, ledger.SideBuy, 10); !errors.Is(err, ErrDistributionDue) || !errors.Is(err, execution.ErrOrderNotSent) {
		t.Fatalf("an order must wait for the distribution, got %v", err)
	}
	if after, err := os.ReadFile(v.path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("a refused call changed the account file: %v", err)
	}
	v.wantBooked(paid(etf, 23, 300, 100))
	v.mustSubmit("next", etf, ledger.SideBuy, 10)
}

func TestABookedDistributionKeepsItsAmountWhenLaterRowsRoundItDifferently(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 23, map[int]int64{23: 474})
	v.now = kst(23, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 474, 100))
	v.publish(etf, 10_000, 24, map[int]int64{23: 476, 24: 100})
	v.now = kst(24, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 474, 100), paid(etf, 24, 100, 100))
}

func TestAStepThatMovedToAnotherDateIsNotPaidTwice(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 23, map[int]int64{23: 300})
	v.now = kst(23, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 300, 100))
	v.publish(etf, 10_000, 24, map[int]int64{24: 300})
	v.now = kst(24, 18, 0, 0)
	v.wantVerifyError(ErrMarketData)
	v.wantAccountError(ErrMarketData)
	v.publish(etf, 10_000, 24, map[int]int64{23: 300})
	v.wantBooked(paid(etf, 23, 300, 100))
}

func TestAStepAcrossAMissingSessionRowIsNotDated(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 24, map[int]int64{23: 300})
	v.setPayout(etf, 24, 300)
	complete := v.quotes.rows[etf]
	v.quotes.rows[etf] = slices.Delete(slices.Clone(complete), 2, 3)
	v.now = kst(24, 18, 0, 0)
	v.wantVerifyError(ErrMarketData)
	v.quotes.rows[etf] = complete
	v.setPayout(etf, 24, 0)
	v.wantBooked(paid(etf, 23, 300, 100))
}

func TestAPayoutThatFitsASmallSplitStopsTheAccount(t *testing.T) {
	for payout, stops := range map[int64]bool{
		420: false, 455: false, 474: false, 476: true, 480: false, 500: true, 526: true, 600: false, 625: true, 909: true, 950: false, 1_000: true,
	} {
		t.Run(fmt.Sprint(payout), func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.holdBoughtOn21(100)
			v.publish(etf, 10_000, 23, map[int]int64{23: payout})
			v.now = kst(23, 18, 0, 0)
			if stops {
				v.wantVerifyError(ErrCorporateAction)
				v.wantAccountError(ErrCorporateAction)
				return
			}
			v.wantBooked(paid(etf, 23, payout, 100))
		})
	}
}

func TestAnyFactorStepOfAStockStopsTheAccount(t *testing.T) {
	const stock = "063160"
	for name, adjClose := range map[string]int64{"rise of one percent": 22_671, "split": 4_580, "fall": 23_200} {
		t.Run(name, func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.quote(stock, 22_900, 1_000_000)
			v.now = kst(21, 15, 25, 0)
			if _, err := v.broker.SubmitOrder(context.Background(), execution.OrderRequest{
				ClientOrderID: "stock", Symbol: stock, Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: shares(t, 100), Date: dec(21),
			}); err != nil {
				t.Fatal(err)
			}
			rows := []rowSpec{flatRow(21, 22_900, 22_900), flatRow(22, 22_900, 22_900)}
			rows[0].market, rows[1].market = instrument.MarketKRXKOSPI, instrument.MarketKRXKOSPI
			v.replaceRows(stock, rows...)
			v.now = kst(21, 18, 0, 0)
			v.wantOrder("stock", execution.StateFilled, 100, "22900")
			rows[0].adjClose = adjClose
			v.replaceRows(stock, rows...)
			v.now = kst(22, 18, 0, 0)
			v.wantVerifyError(ErrCorporateAction)
			v.wantAccountError(ErrCorporateAction)
		})
	}
}

func TestADamagedDistributionIsRefusedOnLoad(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.publish(etf, 10_000, 24, map[int]int64{23: 300, 24: 100})
	v.now = kst(24, 18, 0, 0)
	v.wantBooked(paid(etf, 23, 300, 100), paid(etf, 24, 100, 100))
	good, err := os.ReadFile(v.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.broker.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.broker, _ = Open(v.config()) })
	type document = map[string]any
	first := func(m document) document { return m["distributions"].([]any)[0].(document) }
	addCash := func(m document, won int64) { m["cash_ticks"] = int64(m["cash_ticks"].(float64)) + won*fixed.Scale }
	for name, change := range map[string]func(m document){
		"no field":   func(m document) { delete(m, "distributions") },
		"null field": func(m document) { m["distributions"] = nil },
		"dropped":    func(m document) { m["distributions"] = m["distributions"].([]any)[:1] },
		"repeated with cash": func(m document) {
			m["distributions"] = append(m["distributions"].([]any), first(m))
			addCash(m, 30_000)
		},
		"more per share": func(m document) { first(m)["cash_per_share_ticks"] = 301 * fixed.Scale },
		"more per share with cash": func(m document) {
			first(m)["cash_per_share_ticks"], first(m)["cash_ticks"] = 301*fixed.Scale, 30_100*fixed.Scale
		},
		"more shares with cash": func(m document) {
			first(m)["qty_ticks"], first(m)["cash_ticks"] = 200*fixed.Scale, 60_000*fixed.Scale
			addCash(m, 30_000)
		},
		"other symbol":          func(m document) { first(m)["symbol"] = bondETF },
		"no symbol":             func(m document) { first(m)["symbol"] = "" },
		"before the purchase":   func(m document) { first(m)["ex_date"] = "2026-12-21" },
		"on a holiday":          func(m document) { first(m)["ex_date"] = "2026-12-25" },
		"booked before the row": func(m document) { first(m)["booked_at_us"] = 1 },
		"unmarked":              func(m document) { delete(first(m), "provenance") },
		"unknown field":         func(m document) { first(m)["note"] = "x" },
		"first schema":          func(m document) { m["schema"] = "parangsae-sim-account/1" },
		"second schema":         func(m document) { m["schema"] = "parangsae-sim-account/2" },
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
		if err := os.WriteFile(v.path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		want := ErrAccountCorrupt
		if strings.HasSuffix(name, "schema") {
			want = ErrNotSimAccount
		}
		if b, err := Open(v.config()); !errors.Is(err, want) {
			t.Fatalf("%s: want %v, got %v", name, want, err)
		} else if b != nil {
			t.Fatalf("%s: a damaged account was opened", name)
		}
	}
	if err := os.WriteFile(v.path, good, 0o600); err != nil {
		t.Fatal(err)
	}
}

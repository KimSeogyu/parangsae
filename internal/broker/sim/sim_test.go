package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	_ execution.ExecutionPort         = (*Broker)(nil)
	_ execution.UnattributedOrderPort = (*Broker)(nil)
	_ execution.OrderValidator        = (*Broker)(nil)
)

var errQuoteOutage = errors.New("quote outage")

type fakeQuotes struct {
	spot      map[string]kis.SessionQuote
	rows      map[string][]kis.DualDailyBar
	rowReads  int
	rowOutage bool
}

func (f *fakeQuotes) FetchSessionQuote(_ context.Context, symbol string) (kis.SessionQuote, error) {
	q, ok := f.spot[symbol]
	if !ok {
		return kis.SessionQuote{}, errQuoteOutage
	}
	return q, nil
}

func (f *fakeQuotes) FetchDailyDualOHLCV(_ context.Context, req kis.DualOHLCVRequest) ([]kis.DualDailyBar, error) {
	f.rowReads++
	if f.rowOutage {
		return nil, errQuoteOutage
	}
	var out []kis.DualDailyBar
	for _, row := range f.rows[req.Symbol] {
		if !row.Bar.Date.Before(req.FromDate) && !row.Bar.Date.After(req.ToDate) {
			out = append(out, row)
		}
	}
	return out, nil
}

type venue struct {
	t       *testing.T
	quotes  *fakeQuotes
	payouts map[string]map[timeline.Date]int64
	now     time.Time
	path    string
	broker  *Broker
}

func (v *venue) setPayout(symbol string, day int, payout int64) {
	if v.payouts[symbol] == nil {
		v.payouts[symbol] = make(map[timeline.Date]int64)
	}
	v.payouts[symbol][dec(day)] = payout
}

func kst(day, hour, minute, second int) time.Time {
	return time.Date(2026, time.December, day, hour, minute, second, 0, time.FixedZone("KST", 9*3600))
}

func dec(day int) timeline.Date { return timeline.MakeDate(2026, time.December, day) }

func won(t *testing.T, v int64) fixed.Price {
	t.Helper()
	p, err := fixed.PriceFromInt(v)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func shares(t *testing.T, v int64) fixed.Qty {
	t.Helper()
	q, err := fixed.QtyFromInt(v)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func (v *venue) config() Config {
	return Config{Path: v.path, Quotes: v.quotes, CorporateActions: v.corporateActions, Now: func() time.Time { return v.now }, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))}
}

func newVenue(t *testing.T, cashWon int64) *venue {
	t.Helper()
	v := &venue{t: t, quotes: &fakeQuotes{spot: map[string]kis.SessionQuote{}, rows: map[string][]kis.DualDailyBar{}}, payouts: map[string]map[timeline.Date]int64{}, now: kst(22, 2, 0, 0), path: filepath.Join(t.TempDir(), "account.json")}
	b, err := Create(v.config(), fixed.NewCash(cashWon*fixed.Scale))
	if err != nil {
		t.Fatal(err)
	}
	v.broker = b
	t.Cleanup(func() { _ = v.broker.Close() })
	return v
}

func (v *venue) reopen() {
	v.t.Helper()
	if err := v.broker.Close(); err != nil {
		v.t.Fatal(err)
	}
	b, err := Open(v.config())
	if err != nil {
		v.t.Fatal(err)
	}
	v.broker = b
}

func (v *venue) quote(symbol string, price, volume int64) {
	v.t.Helper()
	v.quotes.spot[symbol] = kis.SessionQuote{Symbol: symbol, Price: won(v.t, price), UpperLimit: won(v.t, price*13/10), LowerLimit: won(v.t, price*7/10), Volume: shares(v.t, volume), StatusCode: "55"}
}

type rowSpec struct {
	day                                int
	open, high, low, closing, adjClose int64
	prevClose, volume                  int64
	market                             instrument.Market
}

func (v *venue) row(symbol string, r rowSpec) {
	v.t.Helper()
	if r.market == 0 {
		r.market = instrument.MarketKRXETF
	}
	v.quotes.rows[symbol] = append(v.quotes.rows[symbol], kis.DualDailyBar{
		Bar: pit.MarketBar{
			Date: dec(r.day), Symbol: symbol, Market: r.market, RawOpen: won(v.t, r.open), RawHigh: won(v.t, r.high), RawLow: won(v.t, r.low),
			RawClose: won(v.t, r.closing), PrevClose: won(v.t, r.prevClose), Volume: shares(v.t, r.volume), IsHalted: r.volume == 0, VerifiedRaw: r.adjClose > 0,
		},
		AdjClose: won(v.t, r.adjClose),
	})
}

func (v *venue) submit(id, symbol string, side ledger.Side, qty int64) (execution.OrderReport, error) {
	v.t.Helper()
	return v.broker.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: id, Symbol: symbol, Market: instrument.MarketKRXETF, Side: side, Type: execution.OrderMarket, TIF: execution.TIFDay,
		Qty: shares(v.t, qty), Date: timeline.DateFromKSTMicros(timeline.UtcMicros(v.now.UnixMicro())),
	})
}

func (v *venue) mustSubmit(id, symbol string, side ledger.Side, qty int64) {
	v.t.Helper()
	rep, err := v.submit(id, symbol, side, qty)
	if err != nil {
		v.t.Fatal(err)
	}
	if rep.State != execution.StateAcked || rep.BrokerOrderID == "" || !rep.FilledQty.IsZero() {
		v.t.Fatalf("submission must be acknowledged before any fill is reported, got %+v", rep)
	}
}

func (v *venue) query(id string) execution.OrderReport {
	v.t.Helper()
	rep, err := v.broker.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: id})
	if err != nil {
		v.t.Fatal(err)
	}
	return rep
}

func (v *venue) wantOrder(id string, state execution.OrderState, filled int64, price string) {
	v.t.Helper()
	rep := v.query(id)
	if rep.State != state || rep.FilledQty.WholeInt() != filled || fixed.FormatDecimal(rep.AvgFillPrice.Ticks()) != price {
		v.t.Fatalf("order %s = %s filled %d at %s (%s), want %s filled %d at %s", id, rep.State, rep.FilledQty.WholeInt(), fixed.FormatDecimal(rep.AvgFillPrice.Ticks()), rep.RejectReason, state, filled, price)
	}
}

func (v *venue) account() execution.AccountState {
	v.t.Helper()
	acct, err := v.broker.FetchAccountState(context.Background())
	if err != nil {
		v.t.Fatal(err)
	}
	return acct
}

func (v *venue) wantAccount(cashWon int64, symbol string, held int64) {
	v.t.Helper()
	acct := v.account()
	if acct.SettledT2Cash.Ticks() != cashWon*fixed.Scale || !acct.HasSettledT2Cash || acct.Positions[symbol].WholeInt() != held {
		v.t.Fatalf("account cash=%s %s=%d, want %d KRW and %d shares", fixed.FormatDecimal(acct.SettledT2Cash.Ticks()), symbol, acct.Positions[symbol].WholeInt(), cashWon, held)
	}
}

const etf = "069500"

func (v *venue) holdBoughtOn21(qty int64) {
	v.t.Helper()
	v.quote(etf, 10_000, 1_000_000)
	v.row(etf, rowSpec{day: 21, open: 10_000, high: 10_100, low: 9_900, closing: 10_000, adjClose: 10_000, prevClose: 10_000, volume: 1_000_000})
	v.now = kst(21, 15, 25, 0)
	v.mustSubmit("seed", etf, ledger.SideBuy, qty)
	v.now = kst(21, 18, 0, 0)
	v.wantOrder("seed", execution.StateFilled, qty, "10000")
}

func TestClosingCallOrderFillsAtThatSessionsRawCloseOnceItIsFinal(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.row(etf, rowSpec{day: 21, open: 9_000, high: 9_100, low: 8_900, closing: 9_000, adjClose: 9_000, prevClose: 9_000, volume: 800_000})
	v.now = kst(22, 15, 20, 0)
	v.mustSubmit("moc", etf, ledger.SideBuy, 100)
	v.row(etf, rowSpec{day: 22, open: 9_900, high: 10_200, low: 9_800, closing: 10_150, adjClose: 10_150, prevClose: 9_000, volume: 1_000_000})
	for _, at := range []time.Time{kst(22, 15, 29, 59), kst(22, 15, 45, 0), kst(22, 17, 59, 59)} {
		v.now = at
		v.wantOrder("moc", execution.StateAcked, 0, "0")
	}
	if v.quotes.rowReads != 0 {
		t.Fatalf("the close was read %d times before it was final", v.quotes.rowReads)
	}
	if open := v.account().OpenOrders; len(open) != 1 || open[0].OrderQty.WholeInt() != 100 {
		t.Fatalf("the unsettled order must stay open at the simulated venue, got %+v", open)
	}
	v.now = kst(22, 18, 0, 0)
	v.wantOrder("moc", execution.StateFilled, 100, "10150")
	v.wantAccount(10_000_000-1_015_000-203, etf, 100)
}

func TestClosingCallOrderSettlesFromItsOwnSessionAfterARestartDaysLater(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.now = kst(21, 15, 25, 0)
	v.mustSubmit("moc", etf, ledger.SideBuy, 100)
	v.row(etf, rowSpec{day: 21, open: 9_900, high: 10_200, low: 9_800, closing: 10_150, adjClose: 10_150, prevClose: 10_000, volume: 1_000_000})
	v.row(etf, rowSpec{day: 22, open: 11_000, high: 11_200, low: 10_800, closing: 11_100, adjClose: 11_100, prevClose: 10_150, volume: 1_000_000})
	v.now = kst(23, 7, 0, 0)
	v.reopen()
	v.wantOrder("moc", execution.StateFilled, 100, "10150")
}

func TestOpeningCallOrderFillsAtRawOpen(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 0)
	v.now = kst(22, 8, 30, 0)
	v.mustSubmit("moo", etf, ledger.SideBuy, 100)
	v.row(etf, rowSpec{day: 22, open: 9_900, high: 10_200, low: 9_800, closing: 10_150, adjClose: 10_150, prevClose: 10_000, volume: 1_000_000})
	v.now = kst(22, 9, 1, 0)
	v.wantOrder("moo", execution.StateAcked, 0, "0")
	v.now = kst(22, 18, 0, 0)
	v.wantOrder("moo", execution.StateFilled, 100, "9900")
}

func TestRegularSessionOrderFillsAtTheCurrentPriceWithEngineSlippage(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 5_000)
	v.now = kst(22, 10, 0, 0)
	v.mustSubmit("buy", etf, ledger.SideBuy, 100)
	v.wantOrder("buy", execution.StateFilled, 100, "10010")
	v.mustSubmit("sell", etf, ledger.SideSell, 40)
	v.wantOrder("sell", execution.StateFilled, 40, "9990")
	v.wantAccount(10_000_000-1_001_000-200+399_600-79, etf, 60)
}

func TestRegularSessionOrderIsCappedByTheVolumeSoFarAndTheRestExpires(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 1_009)
	v.now = kst(22, 10, 0, 0)
	v.mustSubmit("first", etf, ledger.SideBuy, 60)
	v.mustSubmit("second", etf, ledger.SideBuy, 60)
	v.mustSubmit("third", etf, ledger.SideBuy, 60)
	v.wantOrder("first", execution.StateFilled, 60, "10010")
	v.wantOrder("second", execution.StatePartiallyFilled, 40, "10010")
	v.wantOrder("third", execution.StateAcked, 0, "0")
	v.now = kst(22, 15, 30, 0)
	v.wantOrder("second", execution.StateExpired, 40, "10010")
	v.wantOrder("third", execution.StateExpired, 0, "0")
}

func TestRegularSessionOrderDoesNotFillAtALockedLimit(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(10)
	v.row(etf, rowSpec{day: 22, open: 10_000, high: 13_000, low: 7_000, closing: 10_000, adjClose: 10_000, prevClose: 10_000, volume: 1_000_000})
	v.now = kst(22, 10, 0, 0)
	up := v.quotes.spot[etf]
	up.Price = up.UpperLimit
	v.quotes.spot[etf] = up
	v.mustSubmit("buy", etf, ledger.SideBuy, 10)
	v.wantOrder("buy", execution.StateAcked, 0, "0")
	down := up
	down.Price = down.LowerLimit
	v.quotes.spot[etf] = down
	v.mustSubmit("sell", etf, ledger.SideSell, 10)
	v.wantOrder("sell", execution.StateAcked, 0, "0")
}

func TestAuctionFillsShareTheParticipationCapOfTheSessionVolume(t *testing.T) {
	v := newVenue(t, 100_000_000)
	v.quote(etf, 10_000, 500)
	v.now = kst(22, 15, 21, 0)
	v.mustSubmit("a", etf, ledger.SideBuy, 70)
	v.mustSubmit("b", etf, ledger.SideBuy, 70)
	v.row(etf, rowSpec{day: 22, open: 9_900, high: 10_200, low: 9_800, closing: 10_000, adjClose: 10_000, prevClose: 10_000, volume: 1_009})
	v.now = kst(22, 18, 0, 0)
	v.wantOrder("a", execution.StateFilled, 70, "10000")
	v.wantOrder("b", execution.StateExpired, 30, "10000")
	v.wantAccount(100_000_000-1_000_000-140-60, etf, 100)
}

func TestClosingAuctionThatCannotFillExpires(t *testing.T) {
	buy, sell := ledger.SideBuy, ledger.SideSell
	for _, tc := range []struct {
		name string
		side ledger.Side
		row  rowSpec
		want string
	}{
		{"buy at a limit-up close", buy, rowSpec{day: 22, open: 11_000, high: 13_000, low: 11_000, closing: 13_000, adjClose: 13_000, prevClose: 10_000, volume: 1_000_000}, "limit_up_lock"},
		{"sell at a limit-down close", sell, rowSpec{day: 22, open: 9_000, high: 9_000, low: 7_000, closing: 7_000, adjClose: 7_000, prevClose: 10_000, volume: 1_000_000}, "limit_down_lock"},
		{"zero volume", buy, rowSpec{day: 22, open: 10_000, high: 10_000, low: 10_000, closing: 10_000, adjClose: 10_000, prevClose: 10_000}, "halted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.holdBoughtOn21(100)
			before := v.account().SettledT2Cash.Ticks()
			v.now = kst(22, 15, 25, 0)
			v.mustSubmit("moc", etf, tc.side, 50)
			v.row(etf, tc.row)
			v.now = kst(22, 18, 0, 0)
			v.wantOrder("moc", execution.StateExpired, 0, "0")
			if got := v.query("moc").RejectReason; got != tc.want {
				t.Fatalf("end reason %q, want %q", got, tc.want)
			}
			v.wantAccount(before/fixed.Scale, etf, 100)
		})
	}
}

func TestAuctionLockUsesBothTheQuotedBandAndTheCourtRule(t *testing.T) {
	flat := func(open, closing int64) rowSpec {
		return rowSpec{day: 22, open: open, high: max(open, closing), low: min(open, closing), closing: closing, adjClose: closing, prevClose: 10_000, volume: 1_000_000}
	}
	for name, tc := range map[string]struct {
		upper, lower int64
		at           time.Time
		side         ledger.Side
		row          rowSpec
		want         string
	}{
		"close at a quoted upper limit narrower than the court's": {12_000, 8_000, kst(22, 15, 25, 0), ledger.SideBuy, flat(11_000, 12_000), "limit_up_lock"},
		"close at a quoted lower limit narrower than the court's": {12_000, 8_000, kst(22, 15, 25, 0), ledger.SideSell, flat(9_000, 8_000), "limit_down_lock"},
		"close at the court's upper limit inside a wider quote":   {16_000, 4_000, kst(22, 15, 25, 0), ledger.SideBuy, flat(11_000, 13_000), "limit_up_lock"},
		"close at the court's lower limit inside a wider quote":   {16_000, 4_000, kst(22, 15, 25, 0), ledger.SideSell, flat(9_000, 7_000), "limit_down_lock"},
		"open at the quoted upper limit":                          {13_000, 7_000, kst(22, 8, 45, 0), ledger.SideBuy, flat(13_000, 12_000), "limit_up_lock"},
		"open at the quoted lower limit":                          {13_000, 7_000, kst(22, 8, 45, 0), ledger.SideSell, flat(7_000, 8_000), "limit_down_lock"},
	} {
		t.Run(name, func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.holdBoughtOn21(100)
			v.quotes.spot[etf] = kis.SessionQuote{Symbol: etf, Price: won(t, 10_000), UpperLimit: won(t, tc.upper), LowerLimit: won(t, tc.lower), Volume: shares(t, 1_000_000)}
			v.now = tc.at
			v.mustSubmit("auction", etf, tc.side, 50)
			v.row(etf, tc.row)
			v.now = kst(22, 18, 0, 0)
			v.wantOrder("auction", execution.StateExpired, 0, "0")
			if got := v.query("auction").RejectReason; got != tc.want {
				t.Fatalf("end reason %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClosingAuctionWithoutItsSessionRowNeverUsesAnotherDate(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.row(etf, rowSpec{day: 21, open: 9_000, high: 9_100, low: 8_900, closing: 9_000, adjClose: 9_000, prevClose: 9_000, volume: 800_000})
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("moc", etf, ledger.SideBuy, 100)
	v.now = kst(22, 20, 0, 0)
	v.wantOrder("moc", execution.StateAcked, 0, "0")
	v.row(etf, rowSpec{day: 23, open: 9_500, high: 9_600, low: 9_400, closing: 9_500, adjClose: 9_500, prevClose: 9_000, volume: 800_000})
	v.now = kst(23, 8, 29, 59)
	v.wantOrder("moc", execution.StateAcked, 0, "0")
	v.now = kst(23, 8, 30, 0)
	v.wantOrder("moc", execution.StateExpired, 0, "0")
	v.wantAccount(10_000_000, etf, 0)
}

func TestSellOfAHeldSymbolNeverFillsAtAnEarlierSessionsRow(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("moc", etf, ledger.SideSell, 100)
	v.now = kst(22, 18, 0, 0)
	v.wantOrder("moc", execution.StateAcked, 0, "0")
	if _, err := v.broker.FetchAccountState(context.Background()); err == nil {
		t.Fatal("a holding whose latest row is missing cannot be verified that evening")
	}
	v.now = kst(23, 8, 30, 0)
	v.wantOrder("moc", execution.StateExpired, 0, "0")
	if held := v.account().Positions[etf].WholeInt(); held != 100 {
		t.Fatalf("holds %d shares, want 100", held)
	}
}

func TestSettlementWaitsThroughAQuoteOutage(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("moc", etf, ledger.SideBuy, 100)
	v.row(etf, rowSpec{day: 22, open: 9_900, high: 10_200, low: 9_800, closing: 10_150, adjClose: 10_150, prevClose: 10_000, volume: 1_000_000})
	v.quotes.rowOutage = true
	v.now = kst(23, 9, 0, 0)
	v.wantOrder("moc", execution.StateAcked, 0, "0")
	v.quotes.rowOutage = false
	v.wantOrder("moc", execution.StateFilled, 100, "10150")
}

func TestAuctionPriceOutsideTheQuotedBandIsAnError(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("moc", etf, ledger.SideBuy, 100)
	v.row(etf, rowSpec{day: 22, open: 6_500, high: 6_600, low: 6_400, closing: 6_500, adjClose: 6_500, prevClose: 6_500, volume: 1_000_000})
	v.now = kst(22, 18, 0, 0)
	if _, err := v.broker.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "moc"}); !errors.Is(err, ErrMarketData) {
		t.Fatalf("want ErrMarketData, got %v", err)
	}
}

func TestOrdersOutsideKRXSessionsAreRefused(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	for _, at := range []time.Time{kst(22, 8, 29, 59), kst(22, 15, 30, 0), kst(22, 21, 0, 0), kst(25, 10, 0, 0), kst(26, 10, 0, 0), kst(31, 10, 0, 0)} {
		v.now = at
		if _, err := v.submit("closed", etf, ledger.SideBuy, 1); !errors.Is(err, execution.ErrOrderRejected) {
			t.Fatalf("order at %s must be refused, got %v", at, err)
		}
	}
	v.now = kst(22, 10, 0, 0)
	if _, err := v.broker.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: "stale", Symbol: etf, Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: shares(t, 1), Date: dec(21),
	}); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("an order dated another session must be refused, got %v", err)
	}
	if n := len(v.account().OpenOrders); n != 0 {
		t.Fatalf("refused orders were recorded: %d", n)
	}
}

func TestUnusableOrdersAreRefusedBeforeTheyReachTheAccount(t *testing.T) {
	v := newVenue(t, 10_000_000)
	good := execution.OrderRequest{ClientOrderID: "x", Symbol: etf, Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: shares(t, 1)}
	if err := v.broker.ValidateOrder(good); err != nil {
		t.Fatal(err)
	}
	half, err := fixed.NewQty(fixed.Scale / 2)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*execution.OrderRequest){
		"no market": func(r *execution.OrderRequest) { r.Market = 0 },
		"us market": func(r *execution.OrderRequest) { r.Market = instrument.MarketUS },
		"no side":   func(r *execution.OrderRequest) { r.Side = 0 },
		"limit sell": func(r *execution.OrderRequest) {
			r.Side, r.Type, r.LimitPrice = ledger.SideSell, execution.OrderLimit, won(t, 10_000)
		},
		"limit buy without a limit": func(r *execution.OrderRequest) { r.Type = execution.OrderLimit },
		"market buy with a limit":   func(r *execution.OrderRequest) { r.LimitPrice = won(t, 10_000) },
		"half a share":              func(r *execution.OrderRequest) { r.Qty = half },
		"gtc":                       func(r *execution.OrderRequest) { r.TIF = execution.TIFGTC },
		"reduce-only buy":           func(r *execution.OrderRequest) { r.ReduceOnly = true },
		"bad symbol":                func(r *execution.OrderRequest) { r.Symbol = "ABC" },
	} {
		req := good
		mutate(&req)
		if err := v.broker.ValidateOrder(req); !errors.Is(err, execution.ErrInvalidOrder) {
			t.Fatalf("%s: want ErrInvalidOrder, got %v", name, err)
		}
	}
}

func TestSellingMoreThanHeldIsRefusedAfterOpenSells(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.quote("114800", 10_000, 500_000)
	v.now = kst(22, 15, 25, 0)
	if _, err := v.submit("all", etf, ledger.SideSell, 101); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("oversell must be refused, got %v", err)
	}
	v.mustSubmit("sixty", etf, ledger.SideSell, 60)
	if _, err := v.submit("fifty", etf, ledger.SideSell, 50); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("a sell of shares already offered must be refused, got %v", err)
	}
	if _, err := v.submit("other", "114800", ledger.SideSell, 1); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("a sell of a symbol that is not held must be refused, got %v", err)
	}
	v.mustSubmit("forty", etf, ledger.SideSell, 40)
}

func TestMarketBuyReservesTheUpperLimitPlusFeeUntilItSettles(t *testing.T) {
	v := newVenue(t, 1_300_260)
	v.quote(etf, 10_000, 500_000)
	v.quote("114800", 10_000, 500_000)
	v.now = kst(22, 15, 25, 0)
	if _, err := v.submit("too-big", etf, ledger.SideBuy, 101); !errors.Is(err, execution.ErrOrderRejected) || !strings.Contains(err.Error(), "insufficient simulated cash") {
		t.Fatalf("a buy whose upper-limit cost exceeds cash must be refused, got %v", err)
	}
	v.mustSubmit("exact", etf, ledger.SideBuy, 100)
	if _, err := v.submit("next", "114800", ledger.SideBuy, 1); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("cash reserved by an open buy must not be spent twice, got %v", err)
	}
	v.row(etf, rowSpec{day: 22, open: 9_900, high: 10_200, low: 9_800, closing: 10_000, adjClose: 10_000, prevClose: 10_000, volume: 1_000_000})
	v.now = kst(22, 18, 0, 0)
	v.wantOrder("exact", execution.StateFilled, 100, "10000")
	v.wantAccount(300_060, etf, 100)
	v.row(etf, rowSpec{day: 23, open: 10_000, high: 10_000, low: 10_000, closing: 10_000, adjClose: 10_000, prevClose: 10_000, volume: 1_000_000})
	v.now = kst(23, 15, 25, 0)
	v.mustSubmit("released", "114800", ledger.SideBuy, 23)
}

func TestStockSellPaysTheTaxOfItsSettlementDayInWholeWon(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote("005930", 71_300, 5_000_000)
	v.now = kst(22, 10, 0, 0)
	for _, side := range []ledger.Side{ledger.SideBuy, ledger.SideSell} {
		if _, err := v.broker.SubmitOrder(context.Background(), execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("stock-%d", side), Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: side, Type: execution.OrderMarket, Qty: shares(t, 7),
		}); err != nil {
			t.Fatal(err)
		}
	}
	sold := v.broker.state.Orders[1].Fill
	taxBps := instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI).SellTaxBpsForMarket(instrument.MarketKRXKOSPI, dec(24)).Int64()
	if taxBps == 0 {
		t.Fatal("the fixture needs a taxed market")
	}
	if want := sold.NotionalTicks * taxBps / fixed.BpsDenom / fixed.Scale * fixed.Scale; sold.TaxTicks != want || want == 0 {
		t.Fatalf("tax %d, want %d", sold.TaxTicks, want)
	}
	if sold.FeeTicks%fixed.Scale != 0 || sold.FeeTicks == 0 {
		t.Fatalf("fee %d must be whole won", sold.FeeTicks)
	}
}

func TestAcceptedOrderSurvivesACrashBeforeItsAcknowledgement(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("moc", etf, ledger.SideBuy, 100)
	v.reopen()
	rep, err := v.broker.QueryUnattributedOrder(context.Background(), execution.UnattributedOrderQuery{ClientOrderID: "moc", Symbol: etf})
	if err != nil || rep.State != execution.StateAcked {
		t.Fatalf("the persisted order must be found after a crash, got %+v, %v", rep, err)
	}
	v.mustSubmit("moc", etf, ledger.SideBuy, 100)
	if n := len(v.account().OpenOrders); n != 1 {
		t.Fatalf("resending the same client order id must not create a second order, got %d", n)
	}
	if _, err := v.submit("moc", etf, ledger.SideBuy, 90); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("the same client order id with other terms must be refused, got %v", err)
	}
	if _, err := v.broker.QueryUnattributedOrder(context.Background(), execution.UnattributedOrderQuery{ClientOrderID: "never-sent"}); !errors.Is(err, execution.ErrOrderNotFound) {
		t.Fatalf("an order that was never persisted must be reported as not found, got %v", err)
	}
}

func TestOrderAndFillAreNotReportedWhenTheyCannotBePersisted(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.now = kst(22, 15, 25, 0)
	dir := filepath.Dir(v.path)
	deny := func() {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	allow := func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(allow)
	deny()
	_, err := v.submit("moc", etf, ledger.SideBuy, 100)
	if err == nil || errors.Is(err, execution.ErrOrderRejected) || errors.Is(err, execution.ErrOrderNotSent) {
		t.Fatalf("a failed write leaves the outcome unknown, got %v", err)
	}
	allow()
	if _, err := v.broker.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "moc"}); !errors.Is(err, execution.ErrOrderNotFound) {
		t.Fatalf("an order that was not persisted must not exist, got %v", err)
	}
	v.mustSubmit("moc", etf, ledger.SideBuy, 100)
	v.row(etf, rowSpec{day: 22, open: 9_900, high: 10_200, low: 9_800, closing: 10_150, adjClose: 10_150, prevClose: 10_000, volume: 1_000_000})
	v.now = kst(22, 18, 0, 0)
	deny()
	if rep, err := v.broker.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "moc"}); err == nil {
		t.Fatalf("a fill that was not persisted was reported: %+v", rep)
	}
	allow()
	v.reopen()
	v.wantOrder("moc", execution.StateFilled, 100, "10150")
	v.wantAccount(10_000_000-1_015_000-203, etf, 100)
}

func TestOneProcessAtATimeOwnsAnAccountFile(t *testing.T) {
	v := newVenue(t, 10_000_000)
	if _, err := Open(v.config()); !errors.Is(err, forward.ErrFileLocked) {
		t.Fatalf("a second opener must be refused, got %v", err)
	}
	if _, err := Create(v.config(), fixed.NewCash(fixed.Scale)); !errors.Is(err, forward.ErrFileLocked) {
		t.Fatalf("a second creator must be refused, got %v", err)
	}
}

func TestCreateNeverReplacesAnAccountAndOpenNeverInventsOne(t *testing.T) {
	v := newVenue(t, 10_000_000)
	if err := v.broker.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(v.config(), fixed.NewCash(fixed.Scale)); !errors.Is(err, ErrAccountExists) {
		t.Fatalf("want ErrAccountExists, got %v", err)
	}
	if err := os.Remove(v.path); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(v.config()); !errors.Is(err, ErrAccountMissing) {
		t.Fatalf("want ErrAccountMissing, got %v", err)
	}
	if _, err := Create(v.config(), fixed.NewCash(0)); err == nil {
		t.Fatal("an account without cash must be refused")
	}
	b, err := Create(v.config(), fixed.NewCash(fixed.Scale))
	if err != nil {
		t.Fatal(err)
	}
	v.broker = b
}

func TestDamagedAccountFileIsAnErrorNotAnEmptyAccount(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	good, err := os.ReadFile(v.path)
	if err != nil {
		t.Fatal(err)
	}
	edit := func(change func(m map[string]any)) string {
		var m map[string]any
		if err := json.Unmarshal(good, &m); err != nil {
			t.Fatal(err)
		}
		change(m)
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for name, tc := range map[string]struct {
		body string
		want error
	}{
		"empty file":        {"", ErrAccountCorrupt},
		"truncated":         {string(good[:len(good)/2]), ErrAccountCorrupt},
		"trailing data":     {string(good) + "{}", ErrAccountCorrupt},
		"no schema":         {"{}", ErrNotSimAccount},
		"a paper ledger":    {`{"strategy_state":{"strategy":"kr_etf_trend_10m_v1"},"cash":"1"}`, ErrNotSimAccount},
		"unknown field":     {edit(func(m map[string]any) { m["extra"] = 1 }), ErrAccountCorrupt},
		"changed cash":      {edit(func(m map[string]any) { m["cash_ticks"] = 5 * fixed.Scale }), ErrAccountCorrupt},
		"changed holding":   {edit(func(m map[string]any) { m["holdings"] = map[string]any{} }), ErrAccountCorrupt},
		"dropped order":     {edit(func(m map[string]any) { m["orders"] = []any{} }), ErrAccountCorrupt},
		"no orders field":   {edit(func(m map[string]any) { delete(m, "orders") }), ErrAccountCorrupt},
		"no holdings field": {edit(func(m map[string]any) { delete(m, "holdings") }), ErrAccountCorrupt},
		"no sales field":    {edit(func(m map[string]any) { delete(m, "released_sales") }), ErrAccountCorrupt},
		"unusable sale":     {edit(func(m map[string]any) { m["released_sales"] = []any{map[string]any{"symbol": etf}} }), ErrAccountCorrupt},
	} {
		if err := v.broker.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(v.path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, err := Open(v.config()); !errors.Is(err, tc.want) {
			t.Fatalf("%s: want %v, got %v (%v)", name, tc.want, err, b)
		}
		if err := os.WriteFile(v.path, good, 0o600); err != nil {
			t.Fatal(err)
		}
		b, err := Open(v.config())
		if err != nil {
			t.Fatal(err)
		}
		v.broker = b
	}
}

func TestFactorChangeOnAHeldSymbolStopsTheAccount(t *testing.T) {
	const older, newer = 10_000, 10_100
	for name, rows := range map[string][2]rowSpec{
		"small split":   {{closing: older, adjClose: older * 10 / 11}, {closing: newer, adjClose: newer}},
		"split":         {{closing: older, adjClose: older / 5}, {closing: older / 5, adjClose: older / 5}},
		"reverse split": {{closing: older, adjClose: older * 2}, {closing: older * 2, adjClose: older * 2}},
	} {
		t.Run(name, func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.holdBoughtOn21(100)
			v.quotes.rows[etf] = nil
			for i, r := range rows {
				r.day, r.open, r.high, r.low, r.prevClose, r.volume = 21+i, r.closing, r.closing, r.closing, r.closing, 1_000_000
				v.row(etf, r)
			}
			v.now = kst(22, 17, 59, 0)
			if name == "small split" {
				v.setPayout(etf, 22, older/11)
			}
			v.wantBooked()
			for _, at := range []time.Time{kst(22, 18, 0, 0), kst(24, 7, 0, 0)} {
				v.now = at
				v.wantVerifyError(ErrCorporateAction)
				v.wantAccountError(ErrCorporateAction)
			}
			v.now = kst(23, 15, 25, 0)
			if _, err := v.submit("sell", etf, ledger.SideSell, 100); !errors.Is(err, ErrCorporateAction) || !errors.Is(err, execution.ErrOrderNotSent) {
				t.Fatalf("no order may be accepted after a corporate action, got %v", err)
			}
		})
	}
}

func TestSplitFoundAtSettlementStopsTheFill(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("sell", etf, ledger.SideSell, 100)
	v.quotes.rows[etf] = nil
	v.row(etf, rowSpec{day: 21, open: 10_000, high: 10_000, low: 10_000, closing: 10_000, adjClose: 5_000, prevClose: 10_000, volume: 1_000_000})
	v.row(etf, rowSpec{day: 22, open: 5_000, high: 5_000, low: 4_900, closing: 4_950, adjClose: 4_950, prevClose: 5_000, volume: 1_000_000})
	v.now = kst(22, 18, 0, 0)
	if _, err := v.broker.QueryOrder(context.Background(), execution.QueryOrderRequest{ClientOrderID: "sell"}); !errors.Is(err, ErrCorporateAction) {
		t.Fatalf("want ErrCorporateAction, got %v", err)
	}
	if o := v.broker.state.Orders[1]; o.State != execution.StateAcked || o.Fill.QtyTicks != 0 {
		t.Fatalf("the sell must not be booked, got %+v", o)
	}
}

func TestAWholePositionSoldOnTheExDateIsStillCaughtThatEvening(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.now = kst(22, 10, 0, 0)
	v.quote(etf, 2_000, 1_000_000)
	v.mustSubmit("sell", etf, ledger.SideSell, 100)
	v.wantOrder("sell", execution.StateFilled, 100, "1998")
	if _, held := v.account().Positions[etf]; held {
		t.Fatal("a sold position must not be reported as held")
	}
	v.quotes.rows[etf] = nil
	v.row(etf, rowSpec{day: 21, open: 10_000, high: 10_000, low: 10_000, closing: 10_000, adjClose: 2_000, prevClose: 10_000, volume: 1_000_000})
	v.row(etf, rowSpec{day: 22, open: 2_000, high: 2_000, low: 2_000, closing: 2_000, adjClose: 2_000, prevClose: 2_000, volume: 1_000_000})
	v.now = kst(22, 18, 0, 0)
	v.reopen()
	v.wantVerifyError(ErrCorporateAction)
}

func TestAStockSoldInFullIsForgottenOnceItsSaleSessionIsVerified(t *testing.T) {
	const stock = "063160"
	v := newVenue(t, 10_000_000)
	v.quote(stock, 10_000, 1_000_000)
	for i, side := range []ledger.Side{ledger.SideBuy, ledger.SideSell} {
		v.now = kst(21+i, 10, 0, 0)
		if _, err := v.broker.SubmitOrder(context.Background(), execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("stock-%d", i), Symbol: stock, Market: instrument.MarketKRXKOSPI, Side: side, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: shares(t, 100), Date: dec(21 + i),
		}); err != nil {
			t.Fatal(err)
		}
		row := flatRow(21+i, 10_000, 10_000)
		row.market = instrument.MarketKRXKOSPI
		v.row(stock, row)
	}
	v.now = kst(22, 18, 0, 0)
	v.account()
	v.reopen()
	reads := v.quotes.rowReads
	v.now = kst(23, 18, 0, 0)
	v.account()
	if v.quotes.rowReads != reads || len(v.broker.state.Holdings) != 0 || len(v.broker.state.ReleasedSales) != 1 {
		t.Fatalf("the sold position is still followed: %+v %+v", v.broker.state.Holdings, v.broker.state.ReleasedSales)
	}
}

func TestRowsOfARunningSessionAreNeverUsedToJudgeAHolding(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.row(etf, rowSpec{day: 22, open: 10_000, high: 10_400, low: 10_000, closing: 10_000, adjClose: 10_400, prevClose: 10_000, volume: 1_000_000})
	v.now = kst(22, 10, 0, 0)
	v.reopen()
	v.account()
	v.mustSubmit("sell", etf, ledger.SideSell, 10)
	v.now = kst(22, 17, 59, 59)
	v.account()
}

func TestHoldingWithoutAnAdjustedCloseCannotBeVerified(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.row(etf, rowSpec{day: 22, open: 10_000, high: 10_000, low: 10_000, closing: 10_000, prevClose: 10_000, volume: 1_000_000})
	v.now = kst(22, 18, 0, 0)
	v.wantVerifyError(errNoSessionRow)
	v.row(etf, rowSpec{day: 23, open: 10_000, high: 10_000, low: 10_000, closing: 10_000, adjClose: 10_000, prevClose: 10_000, volume: 1_000_000})
	v.now = kst(23, 18, 0, 0)
	v.wantVerifyError(ErrMarketData)
}

func TestVerifiedHoldingsAreNotFetchedAgainUntilTheNextFinalRow(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	for _, day := range []int{22, 23} {
		v.row(etf, rowSpec{day: day, open: 10_000, high: 10_000, low: 10_000, closing: 10_000, adjClose: 10_000, prevClose: 10_000, volume: 1_000_000})
	}
	v.now = kst(22, 18, 0, 0)
	v.account()
	reads := v.quotes.rowReads
	for _, at := range []time.Time{kst(22, 18, 1, 0), kst(23, 9, 30, 0), kst(23, 17, 59, 59)} {
		v.now = at
		v.account()
	}
	if v.quotes.rowReads != reads {
		t.Fatalf("verified holdings were fetched %d more times", v.quotes.rowReads-reads)
	}
	v.now = kst(23, 18, 0, 0)
	v.account()
	if v.quotes.rowReads == reads {
		t.Fatal("a new final row must be checked")
	}
}

func TestCancelFollowsTheCallTheOrderIsIn(t *testing.T) {
	v := newVenue(t, 100_000_000)
	v.quote(etf, 10_000, 100)
	cancel := func(id string) (execution.OrderReport, error) {
		return v.broker.CancelOrder(context.Background(), execution.CancelRequest{ClientOrderID: id, Symbol: etf, Date: dec(22)})
	}
	v.now = kst(22, 8, 40, 0)
	v.mustSubmit("open-1", etf, ledger.SideBuy, 50)
	v.mustSubmit("open-2", etf, ledger.SideBuy, 50)
	if rep, err := cancel("open-1"); err != nil || rep.State != execution.StateCanceled || !rep.FilledQty.IsZero() {
		t.Fatalf("cancel in the opening call = %+v, %v", rep, err)
	}
	v.now = kst(22, 10, 0, 0)
	if _, err := cancel("open-2"); !errors.Is(err, execution.ErrCancelDenied) {
		t.Fatalf("an opening order that already met its auction cannot be canceled, got %v", err)
	}
	v.mustSubmit("day", etf, ledger.SideBuy, 50)
	if rep, err := cancel("day"); err != nil || rep.State != execution.StateCanceled || rep.FilledQty.WholeInt() != 10 {
		t.Fatalf("cancel of a partly filled order = %+v, %v", rep, err)
	}
	if _, err := cancel("day"); !errors.Is(err, execution.ErrCancelDenied) {
		t.Fatalf("a closed order cannot be canceled, got %v", err)
	}
	if _, err := cancel("missing"); !errors.Is(err, execution.ErrOrderNotFound) {
		t.Fatalf("want ErrOrderNotFound, got %v", err)
	}
	v.now = kst(22, 15, 25, 0)
	v.mustSubmit("moc", etf, ledger.SideBuy, 50)
	v.now = kst(22, 15, 31, 0)
	if _, err := cancel("moc"); !errors.Is(err, execution.ErrCancelDenied) {
		t.Fatalf("the closing auction is over, got %v", err)
	}
}

func TestQuoteOutageAtSubmissionLeavesNoOrder(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.now = kst(22, 15, 25, 0)
	if _, err := v.submit("moc", etf, ledger.SideBuy, 1); !errors.Is(err, execution.ErrOrderNotSent) || !errors.Is(err, errQuoteOutage) {
		t.Fatalf("want ErrOrderNotSent, got %v", err)
	}
	if n := len(v.account().OpenOrders); n != 0 {
		t.Fatalf("order recorded without a quote: %d", n)
	}
}

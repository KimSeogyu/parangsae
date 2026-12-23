package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (v *venue) submitLimit(id string, side ledger.Side, qty, limitWon int64) (execution.OrderReport, error) {
	v.t.Helper()
	return v.broker.SubmitOrder(context.Background(), execution.OrderRequest{
		ClientOrderID: id, Symbol: etf, Market: instrument.MarketKRXETF, Side: side, Type: execution.OrderLimit, TIF: execution.TIFDay,
		Qty: shares(v.t, qty), LimitPrice: won(v.t, limitWon), Date: timeline.DateFromKSTMicros(timeline.UtcMicros(v.now.UnixMicro())),
	})
}

func (v *venue) mustSubmitLimit(id string, qty, limitWon int64) {
	v.t.Helper()
	if rep, err := v.submitLimit(id, ledger.SideBuy, qty, limitWon); err != nil || rep.State != execution.StateAcked || !rep.FilledQty.IsZero() {
		v.t.Fatalf("limit buy %s = %+v, %v", id, rep, err)
	}
}

func closeOf22(closing, volume int64) rowSpec {
	return rowSpec{day: 22, open: 10_000, high: max(10_000, closing), low: min(10_000, closing), closing: closing, adjClose: closing, prevClose: 10_000, volume: volume}
}

func TestOnlyALimitBuyInTheClosingCallIsTaken(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.holdBoughtOn21(100)
	v.row(etf, closeOf22(10_000, 1_000_000))
	recorded := len(v.broker.state.Orders)
	v.now = kst(22, 8, 45, 0)
	if _, err := v.submitLimit("opening", ledger.SideBuy, 1, 10_100); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("a limit buy in the opening call must be refused, got %v", err)
	}
	v.now = kst(22, 15, 19, 59)
	if _, err := v.submitLimit("regular", ledger.SideBuy, 1, 10_100); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("a limit buy in the regular session must be refused, got %v", err)
	}
	v.now = kst(22, 15, 20, 0)
	if _, err := v.submitLimit("sell", ledger.SideSell, 1, 9_900); !errors.Is(err, execution.ErrInvalidOrder) || !errors.Is(err, execution.ErrOrderNotSent) {
		t.Fatalf("a limit sell must be refused, got %v", err)
	}
	if n := len(v.broker.state.Orders); n != recorded {
		t.Fatalf("%d refused orders were recorded", n-recorded)
	}
	v.mustSubmitLimit("closing", 1, 10_100)
	v.mustSubmit("market", etf, ledger.SideBuy, 1)
	orders := v.broker.state.Orders[recorded:]
	if orders[0].LimitPriceTicks != 10_100*fixed.Scale || orders[1].LimitPriceTicks != 0 {
		t.Fatalf("stored limits %d and %d", orders[0].LimitPriceTicks, orders[1].LimitPriceTicks)
	}
}

func TestALimitOffTheTickGridOrOutsideTheQuotedBandIsRefused(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.now = kst(22, 15, 25, 0)
	for _, limit := range []int64{10_101, 13_005, 6_995} {
		if _, err := v.submitLimit(fmt.Sprint(limit), ledger.SideBuy, 1, limit); !errors.Is(err, execution.ErrOrderRejected) {
			t.Fatalf("a limit of %d must be refused, got %v", limit, err)
		}
	}
	if n := len(v.broker.state.Orders); n != 0 {
		t.Fatalf("%d refused orders were recorded", n)
	}
	for _, limit := range []int64{13_000, 7_000} {
		v.mustSubmitLimit(fmt.Sprint(limit), 1, limit)
	}
}

func TestLimitBuyReservesItsLimitPlusTheFeeAndAMarketBuyTheUpperLimit(t *testing.T) {
	for _, tc := range []struct {
		cash int64
		want error
	}{{1_010_202, nil}, {1_010_201, execution.ErrOrderRejected}} {
		v := newVenue(t, tc.cash)
		v.quote(etf, 10_000, 500_000)
		v.now = kst(22, 15, 25, 0)
		if _, err := v.submit("market", etf, ledger.SideBuy, 100); !errors.Is(err, execution.ErrOrderRejected) || !strings.Contains(err.Error(), "a market buy of 069500 reserves its upper limit price") {
			t.Fatalf("a market buy must still reserve the upper limit, got %v", err)
		}
		_, err := v.submitLimit("limit", ledger.SideBuy, 100, 10_100)
		if !errors.Is(err, tc.want) {
			t.Fatalf("limit buy with %d KRW: %v", tc.cash, err)
		}
		if err != nil && !strings.Contains(err.Error(), "a limit buy of 069500 reserves its limit price plus the fee and is 1 KRW short") {
			t.Fatalf("the refusal must name the reserve and the shortage, got %v", err)
		}
		if err == nil {
			if _, err := v.submitLimit("next", ledger.SideBuy, 1, 7_000); !errors.Is(err, execution.ErrOrderRejected) {
				t.Fatalf("cash reserved by an open limit buy must not be spent twice, got %v", err)
			}
		}
	}
}

func TestLimitBuyFillsAtTheRawCloseOnlyWhenItIsBelowTheLimit(t *testing.T) {
	const missed = "close not below the limit price"
	for name, tc := range map[string]struct {
		limit  int64
		row    rowSpec
		state  execution.OrderState
		filled int64
		price  string
		reason string
	}{
		"one tick below the limit":         {10_100, closeOf22(10_095, 1_000_000), execution.StateFilled, 100, "10095", ""},
		"far below the limit":              {10_100, closeOf22(9_000, 1_000_000), execution.StateFilled, 100, "9000", ""},
		"at the limit":                     {10_100, closeOf22(10_100, 1_000_000), execution.StateExpired, 0, "0", missed},
		"above the limit":                  {10_100, closeOf22(10_105, 1_000_000), execution.StateExpired, 0, "0", missed},
		"below the limit with thin volume": {10_100, closeOf22(10_050, 409), execution.StateExpired, 40, "10050", "participation cap of the session volume"},
		"limit-up close at the limit":      {13_000, closeOf22(13_000, 1_000_000), execution.StateExpired, 0, "0", "limit_up_lock"},
		"no trade":                         {10_100, closeOf22(10_000, 0), execution.StateExpired, 0, "0", "halted"},
	} {
		t.Run(name, func(t *testing.T) {
			v := newVenue(t, 10_000_000)
			v.quote(etf, 10_000, 500_000)
			v.now = kst(22, 15, 25, 0)
			v.mustSubmitLimit("limit", 100, tc.limit)
			v.row(etf, tc.row)
			v.now = kst(22, 17, 59, 59)
			v.wantOrder("limit", execution.StateAcked, 0, "0")
			v.now = kst(22, 18, 0, 0)
			v.reopen()
			v.wantOrder("limit", tc.state, tc.filled, tc.price)
			if got := v.query("limit").RejectReason; got != tc.reason {
				t.Fatalf("end reason %q, want %q", got, tc.reason)
			}
			cost := v.broker.state.Orders[0].Fill
			v.wantAccount(10_000_000-(cost.NotionalTicks+cost.FeeTicks)/fixed.Scale, etf, tc.filled)
		})
	}
}

func TestAFillBelowTheLimitNeverCostsMoreThanTheReserve(t *testing.T) {
	for _, market := range []instrument.Market{instrument.MarketKRXETF, instrument.MarketKRXKOSPI} {
		for limit := int64(1_000); limit < 60_000; limit += 1_130 {
			for _, qty := range []int64{1, 7, 333, 99_991} {
				o := order{Side: ledger.SideBuy, Market: market, Session: dec(22), QtyTicks: qty * fixed.Scale, LimitPriceTicks: limit * fixed.Scale, UpperLimitTicks: 2 * limit * fixed.Scale}
				reserve, err := buyReserveTicks(o, o.QtyTicks)
				if err != nil {
					t.Fatal(err)
				}
				f, err := newFill(o, won(t, limit-1), o.QtyTicks, 0)
				if err != nil {
					t.Fatal(err)
				}
				if cost := f.NotionalTicks + f.FeeTicks + f.TaxTicks; cost > reserve {
					t.Fatalf("%d shares at %d cost %d, reserved %d", qty, limit-1, cost, reserve)
				}
			}
		}
	}
}

func TestTheSameClientOrderIDWithAnotherLimitIsRefused(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmitLimit("limit", 100, 10_100)
	v.mustSubmitLimit("limit", 100, 10_100)
	if n := len(v.broker.state.Orders); n != 1 {
		t.Fatalf("the repeated order was recorded %d times", n)
	}
	if _, err := v.submitLimit("limit", ledger.SideBuy, 100, 10_105); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("another limit must be refused, got %v", err)
	}
	if _, err := v.submit("limit", etf, ledger.SideBuy, 100); !errors.Is(err, execution.ErrOrderRejected) {
		t.Fatalf("a market order under the same id must be refused, got %v", err)
	}
}

func TestAnAccountFileWithAnImpossibleLimitIsRefused(t *testing.T) {
	v := newVenue(t, 10_000_000)
	v.quote(etf, 10_000, 500_000)
	v.now = kst(22, 10, 0, 0)
	v.mustSubmit("market", etf, ledger.SideBuy, 10)
	v.now = kst(22, 15, 25, 0)
	v.mustSubmitLimit("limit", 10, 10_100)
	v.mustSubmit("sell", etf, ledger.SideSell, 10)
	v.row(etf, closeOf22(10_050, 1_000_000))
	v.now = kst(22, 18, 0, 0)
	v.wantOrder("limit", execution.StateFilled, 10, "10050")
	v.wantOrder("sell", execution.StateFilled, 10, "10050")
	good, err := os.ReadFile(v.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.broker.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { v.broker, _ = Open(v.config()) })
	type absent struct{}
	for name, tc := range map[string]struct {
		order int
		limit any
		want  string
	}{
		"absent in a limit order":             {1, absent{}, "order 2 has no limit_price_ticks"},
		"null in a limit order":               {1, nil, "order 2 has no limit_price_ticks"},
		"absent in a market order":            {0, absent{}, "order 1 has no limit_price_ticks"},
		"null in a market order":              {2, nil, "order 3 has no limit_price_ticks"},
		"market order in the regular session": {0, 10_100 * fixed.Scale, "only a buy in the closing call"},
		"sell in the closing call":            {2, 10_100 * fixed.Scale, "only a buy in the closing call"},
		"negative":                            {1, -10_100 * fixed.Scale, "negative"},
		"off the grid":                        {1, 10_101 * fixed.Scale, "off the KRX tick grid"},
		"above the band":                      {1, 13_005 * fixed.Scale, "outside its band"},
		"below the band":                      {1, 6_995 * fixed.Scale, "outside its band"},
		"equal to the fill price":             {1, 10_050 * fixed.Scale, "not below its limit price"},
		"below the fill price":                {1, 10_000 * fixed.Scale, "not below its limit price"},
	} {
		var m map[string]any
		if err := json.Unmarshal(good, &m); err != nil {
			t.Fatal(err)
		}
		edited := m["orders"].([]any)[tc.order].(map[string]any)
		edited["limit_price_ticks"] = tc.limit
		if tc.limit == (absent{}) {
			delete(edited, "limit_price_ticks")
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(v.path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(v.config()); !errors.Is(err, ErrAccountCorrupt) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want ErrAccountCorrupt naming %q, got %v", name, tc.want, err)
		}
	}
	if err := os.WriteFile(v.path, good, 0o600); err != nil {
		t.Fatal(err)
	}
}

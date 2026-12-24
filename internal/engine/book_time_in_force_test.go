package engine_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func rejectLog(res *engine.RunResult) string {
	var out []string
	for _, r := range res.RejectedOrders {
		out = append(out, fmt.Sprintf("%s %s", r.Date.ISO(), r.Reason))
	}
	return strings.Join(out, ", ")
}

func TestDayOrderOnTheBookExpiresAfterItsFirstSession(t *testing.T) {
	const minute, day = time.Minute, sessionLength
	quote := func(at time.Duration, bid, ask string) marketData {
		return marketData{at: at, kind: "quote", bid: bid, ask: ask}
	}
	for name, tc := range map[string]struct {
		data               []marketData
		wantFills, wantOut string
	}{
		"never reached": {
			[]marketData{quote(0, "99x9", "100x9"), quote(minute, "98x9", "100x9"), quote(day, "89x9", "90x9")},
			"", "2024-01-03 expired_day",
		},
		"partly filled": {
			[]marketData{quote(0, "99x9", "100x9"), quote(minute, "89x9", "90x3"), quote(day, "88x9", "89x9")},
			"90x3", "2024-01-03 expired_day",
		},
		"placed on the last quote of a session": {
			[]marketData{quote(0, "99x9", "100x9"), quote(day, "88x9", "89x3"), quote(day+minute, "88x9", "90x9")},
			"89x3 90x2", "",
		},
		"next session has only trades": {
			[]marketData{quote(0, "99x9", "100x9"), quote(minute, "98x9", "100x9"), {at: day, kind: "trade", bid: "80x9"}},
			"", "2024-01-03 expired_day",
		},
		"only trades for many sessions": {
			[]marketData{quote(0, "99x9", "100x9"), {at: day, kind: "trade", bid: "95x9"}, {at: 2 * day, kind: "trade", bid: "95x9"}, quote(13*day, "89x5", "90x500")},
			"", "2024-01-04 expired_day",
		},
		"trades before the first quote of a session": {
			[]marketData{quote(0, "99x9", "100x9"), {at: day, kind: "trade", bid: "95x9"}, quote(day+minute, "89x5", "90x9")},
			"90x5", "",
		},
		"next session has only a bar": {
			[]marketData{quote(0, "99x9", "100x9"), quote(minute, "98x9", "100x9"), {at: day + 7*time.Hour, kind: "bar", bid: "80x9"}},
			"", "2024-01-03 expired_day",
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, tif := range []execution.TimeInForce{0, execution.TIFDay} {
				res := runOrders(t, tc.data, usBookCfg(t, 1), map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 5, 90, tif)}})
				if fillLog(res) != tc.wantFills || rejectLog(res) != tc.wantOut {
					t.Fatalf("tif %d: fills %q rejects %q, want %q and %q", tif, fillLog(res), rejectLog(res), tc.wantFills, tc.wantOut)
				}
			}
		})
	}
}

func TestGTCOrderOnTheBookOutlivesTheSession(t *testing.T) {
	data := []marketData{
		{kind: "quote", bid: "99x9", ask: "100x9"},
		{at: time.Minute, kind: "quote", bid: "98x9", ask: "100x9"},
		{at: sessionLength, kind: "quote", bid: "89x9", ask: "90x9"},
	}
	res := runOrders(t, data, usBookCfg(t, 1), map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 5, 90, execution.TIFGTC)}})
	if fillLog(res) != "90x5" || rejectLog(res) != "" {
		t.Fatalf("fills %q rejects %q, want the GTC order to fill in the next session", fillLog(res), rejectLog(res))
	}
}

func TestGTCOrderAgesInSessionsWithOnlyTrades(t *testing.T) {
	data := []marketData{{kind: "quote", bid: "99x9", ask: "100x9"}}
	for i := range engine.MaxGTCSessions {
		data = append(data, marketData{at: time.Duration(i+1) * sessionLength, kind: "trade", bid: "95x9"})
	}
	data = append(data, marketData{at: 30 * sessionLength, kind: "quote", bid: "89x9", ask: "90x9"})
	res := runOrders(t, data, usBookCfg(t, 1), map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 5, 90, execution.TIFGTC)}})
	if fillLog(res) != "" || rejectLog(res) != "2024-01-22 expired_gtc_ttl" {
		t.Fatalf("fills %q rejects %q, want the order to expire after %d sessions of trades", fillLog(res), rejectLog(res), engine.MaxGTCSessions)
	}
}

func TestAuctionOrdersAreRefusedOnTheBook(t *testing.T) {
	quote := marketData{kind: "quote", bid: "99x9", ask: "100x9"}
	for name, tc := range map[string]struct {
		next marketData
		want string
	}{
		"quote in the same session":   {marketData{at: time.Millisecond, kind: "quote", bid: "98x9", ask: "100x9"}, "2024-01-02 unsupported_book_tif"},
		"only a trade in the session": {marketData{at: sessionLength, kind: "trade", bid: "95x9"}, "2024-01-03 unsupported_book_tif"},
	} {
		for _, tif := range []execution.TimeInForce{execution.TIFMOO, execution.TIFMOC} {
			res := runOrders(t, []marketData{quote, tc.next}, usBookCfg(t, 1), map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 5, 0, tif)}})
			if fillLog(res) != "" || rejectLog(res) != tc.want {
				t.Fatalf("%s, tif %d: fills %q rejects %q, want %q because the book has no auction", name, tif, fillLog(res), rejectLog(res), tc.want)
			}
		}
	}
}

func TestTradesAloneKeepABarTradedSymbolOnItsBars(t *testing.T) {
	data := []marketData{
		{at: 6 * time.Hour, kind: "bar", bid: "100x1"},
		{at: sessionLength, kind: "trade", bid: "95x9"},
		{at: sessionLength + 6*time.Hour, kind: "bar", bid: "90x1"},
	}
	for _, tif := range []execution.TimeInForce{execution.TIFDay, execution.TIFMOC} {
		res := runOrders(t, data, usBookCfg(t, 1), map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 5, 0, tif)}})
		if len(res.Fills) != 1 || rejectLog(res) != "" {
			t.Fatalf("tif %d: fills %q rejects %q, want one fill on the next bar", tif, fillLog(res), rejectLog(res))
		}
	}
}

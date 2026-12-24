package engine_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func shortingCfg(t *testing.T) engine.RunConfig {
	t.Helper()
	cfg := usBookCfg(t, 1)
	cfg.AllowShort = true
	return cfg
}

func openPosition(t *testing.T, side ledger.Side) map[int][]execution.OrderRequest {
	t.Helper()
	ord := order(t, side, 10, 0, execution.TIFIOC)
	ord.LocateID = "locate"
	return map[int][]execution.OrderRequest{0: {ord}}
}

func requireMark(t *testing.T, res *engine.RunResult, sym string, wantHalves int64) {
	t.Helper()
	if got := res.Marks[sym].Ticks(); got != wantHalves*fixed.Scale/2 {
		t.Fatalf("mark of %s is %s, want %s", sym, fixed.FormatDecimal(got), fixed.FormatDecimal(wantHalves*fixed.Scale/2))
	}
}

func TestHoldingIsMarkedAtThePriceThatClosesIt(t *testing.T) {
	start := []marketData{
		{kind: "snapshot", bid: "99x50", ask: "100x50"},
		{at: time.Second, kind: "delta", bid: "98x5", ask: "101x5"},
	}
	for name, tc := range map[string]struct {
		next              []marketData
		long, short, flat int64
	}{
		"no further quote":         {nil, 99, 100, 199},
		"ask-only stub quote":      {[]marketData{{kind: "quote", ask: "1000x100"}}, 99, 1000, 199},
		"ask-only quote below":     {[]marketData{{kind: "quote", ask: "90x100"}}, 90, 90, 180},
		"bid-only stub quote":      {[]marketData{{kind: "quote", bid: "1x100"}}, 1, 100, 199},
		"bid-only quote above":     {[]marketData{{kind: "quote", bid: "120x100"}}, 120, 120, 240},
		"absurdly wide quote":      {[]marketData{{kind: "quote", bid: "99x10", ask: "1901x10"}}, 99, 1901, 2000},
		"last bids deleted":        {[]marketData{{kind: "delta", bid: "99x0 98x0", ask: "100x0 101x0 1000x1"}}, 99, 1000, 199},
		"last asks deleted":        {[]marketData{{kind: "delta", bid: "99x0 98x0 1x1", ask: "100x0 101x0"}}, 1, 100, 199},
		"empty book":               {[]marketData{{kind: "delta", bid: "99x0 98x0", ask: "100x0 101x0"}}, 99, 100, 199},
		"trade":                    {[]marketData{{kind: "trade", bid: "105x1"}}, 105, 105, 210},
		"trade then ask-only stub": {[]marketData{{kind: "trade", bid: "97x1"}, {kind: "quote", ask: "1000x1"}}, 97, 1000, 194},
	} {
		t.Run(name, func(t *testing.T) {
			data := slices.Concat(start, tc.next)
			for i := range tc.next {
				data[len(start)+i].at = 2 * time.Second
			}
			long := runOrders(t, data, usBookCfg(t, 1), openPosition(t, ledger.SideBuy))
			requireMark(t, long, "AAPL", 2*tc.long)
			short := runOrders(t, data, shortingCfg(t), openPosition(t, ledger.SideSell))
			requireMark(t, short, "AAPL", 2*tc.short)
			if fillLog(long) != "100x10" || fillLog(short) != "99x10" || !long.VerifiedMarks["AAPL"] || !short.VerifiedMarks["AAPL"] {
				t.Fatalf("setup: long %q short %q, want one opening fill each and verified marks", fillLog(long), fillLog(short))
			}
			flat := runOrders(t, data, usBookCfg(t, 1), nil)
			requireMark(t, flat, "AAPL", tc.flat)
		})
	}
}

func TestEquityUsesTheClosingPriceInTheStepOfTheFill(t *testing.T) {
	data := []marketData{
		{kind: "quote", bid: "99x50", ask: "100x50"},
		{at: time.Second, kind: "quote", bid: "90x50", ask: "100x50"},
	}
	cfg := usBookCfg(t, 1)
	cfg.Costs.BuyFeeBps = fixed.NewBps(0)
	res := runOrders(t, data, cfg, openPosition(t, ledger.SideBuy))
	if got := res.EquityCurve[1].Equity; got != mustCashInt(t, 100_000-10*100+10*90) {
		t.Fatalf("equity after the fill is %s, want the 10 shares at the bid of 90", fixed.FormatDecimal(got.Ticks()))
	}
}

func TestOneSidedQuoteAloneGivesNoVerifiedMark(t *testing.T) {
	data := []marketData{{kind: "quote", ask: "100x50"}, {at: time.Second, kind: "quote", ask: "100x60"}, {at: 2 * time.Second, kind: "quote", ask: "3000x50"}}
	if flat := runOrders(t, data, usBookCfg(t, 1), nil); len(flat.Marks) != 0 {
		t.Fatalf("marks %+v, want none from ask-only quotes", flat.Marks)
	}
	held := runOrders(t, data, usBookCfg(t, 1), openPosition(t, ledger.SideBuy))
	requireMark(t, held, "AAPL", 200)
	if held.VerifiedMarks["AAPL"] {
		t.Fatal("a holding that never had a bid must not carry a verified mark")
	}
}

func TestVerifiedBarCloseYieldsToTheClosingPriceOfALaterQuote(t *testing.T) {
	buy := map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 10, 0, execution.TIFDay)}}
	bars := []marketData{{at: 6 * time.Hour, kind: "bar", bid: "100x1"}, {at: 6*time.Hour + sessionLength, kind: "bar", bid: "100x1"}}
	for _, tc := range []struct {
		quote marketData
		want  int64
	}{
		{marketData{kind: "quote", ask: "3000x1"}, 200},
		{marketData{kind: "quote", bid: "99x1", ask: "3000x1"}, 198},
	} {
		tc.quote.at = 7*time.Hour + sessionLength
		res := runOrders(t, slices.Concat(bars, []marketData{tc.quote}), usBookCfg(t, 1), buy)
		requireMark(t, res, "AAPL", tc.want)
	}
}

func keepRightOnly(t *testing.T) map[int][]execution.OrderRequest {
	t.Helper()
	return map[int][]execution.OrderRequest{
		0: {order(t, ledger.SideBuy, 10, 0, execution.TIFIOC)},
		2: {order(t, ledger.SideSell, 10, 0, execution.TIFIOC)},
	}
}

func rightThenQuotes(next ...marketData) []marketData {
	data := []marketData{
		{kind: "quote", bid: "99x50", ask: "100x50"},
		{at: time.Second, kind: "quote", bid: "99x50", ask: "100x50"},
		{at: 2 * time.Second, kind: "grant", bid: "80x1"},
		{at: 3 * time.Second, kind: "quote", bid: "99x50", ask: "100x50"},
	}
	for i, d := range next {
		d.at = time.Duration(4+i) * time.Second
		data = append(data, d)
	}
	return data
}

func TestRightIsValuedAtTheBidOfItsUnderlying(t *testing.T) {
	wide, askOnly := marketData{kind: "quote", bid: "99x50", ask: "1901x50"}, marketData{kind: "quote", ask: "1901x50"}
	for name, tc := range map[string]struct {
		next     []marketData
		halves   int64
		verified bool
	}{
		"wide quote":                       {[]marketData{wide}, 2 * (99 - 80), true},
		"ask-only quote after a wide one":  {[]marketData{wide, askOnly}, 2 * (99 - 80), true},
		"lower ask-only quote":             {[]marketData{wide, {kind: "quote", ask: "90x50"}}, 2 * (90 - 80), true},
		"bid-only quote above":             {[]marketData{wide, {kind: "quote", bid: "110x50"}}, 2 * (110 - 80), true},
		"split after a wide quote":         {[]marketData{wide, {kind: "split"}, {kind: "trade", bid: "7x1", symbol: "MSFT"}}, 99 - 80, false},
		"bar close, then ask-only quote":   {[]marketData{{kind: "bar", bid: "95x1"}, askOnly}, 2 * (95 - 80), true},
		"ask-only quote, wide, and a bid":  {[]marketData{askOnly, wide, {kind: "quote", bid: "98x50"}}, 2 * (98 - 80), true},
		"trade, then ask-only quote":       {[]marketData{{kind: "trade", bid: "97x1"}, askOnly}, 2 * (97 - 80), true},
		"ask-only quotes going down to up": {[]marketData{{kind: "quote", ask: "85x50"}, askOnly}, 2 * (85 - 80), true},
	} {
		t.Run(name, func(t *testing.T) {
			res := runOrders(t, rightThenQuotes(tc.next...), usBookCfg(t, 1), keepRightOnly(t))
			if fillLog(res) != "100x10 99x10" || res.FinalLedger.Positions["AAPL.RT"] == nil {
				t.Fatalf("setup: fills %q positions %+v, want only the right left", fillLog(res), res.FinalLedger.Positions)
			}
			requireMark(t, res, "AAPL.RT", tc.halves)
			if res.VerifiedMarks["AAPL.RT"] != tc.verified {
				t.Fatalf("verified=%t, want %t", res.VerifiedMarks["AAPL.RT"], tc.verified)
			}
		})
	}
}

func TestRightIsNotLiftedByAWideQuoteOfItsUnderlying(t *testing.T) {
	res := runOrders(t, []marketData{
		{kind: "quote", bid: "99x50", ask: "100x50"},
		{at: time.Second, kind: "quote", bid: "99x50", ask: "100x50"},
		{at: 2 * time.Second, kind: "grant", bid: "80x1"},
		{at: 3 * time.Second, kind: "quote", bid: "99x50", ask: "1901x50"},
	}, usBookCfg(t, 1), keepRightOnly(t))
	if fillLog(res) != "100x10 99x10" || res.FinalLedger.Positions["AAPL.RT"] == nil {
		t.Fatalf("setup: fills %q positions %+v, want only the right left", fillLog(res), res.FinalLedger.Positions)
	}
	requireMark(t, res, "AAPL.RT", 2*(99-80))
}

func TestExercisedRightIsHeldAtTheLastBid(t *testing.T) {
	data := rightThenQuotes(
		marketData{kind: "quote", bid: "99x50", ask: "1901x50"},
		marketData{kind: "quote", ask: "1901x50"},
		marketData{kind: "exercise", bid: "80x1"},
	)
	res := runOrders(t, data, usBookCfg(t, 1), keepRightOnly(t))
	if pos := res.FinalLedger.Positions["AAPL"]; pos == nil || pos.Qty != mustQtyInt(t, 10) {
		t.Fatalf("setup: positions %+v, want the 10 exercised shares", res.FinalLedger.Positions)
	}
	requireMark(t, res, "AAPL", 2*99)
}

func TestExercisedSharesGiveNoMarginFromAWideQuote(t *testing.T) {
	short := order(t, ledger.SideSell, 1_000, 0, execution.TIFIOC)
	short.Symbol, short.LocateID = "MSFT", "locate"
	orders := keepRightOnly(t)
	orders[4] = []execution.OrderRequest{short}
	for name, ask := range map[string]string{"narrow quote": "100x50", "wide quote": "200001x50"} {
		t.Run(name, func(t *testing.T) {
			data := rightThenQuotes(marketData{kind: "quote", bid: "99x50", ask: ask}, marketData{kind: "exercise", bid: "80x1"})
			data = append(data, marketData{at: data[len(data)-1].at, kind: "quote", symbol: "MSFT", bid: "104x1000", ask: "105x1000"})
			res := runOrders(t, data, shortingCfg(t), orders)
			if fillLog(res) != "100x10 99x10" || !strings.HasSuffix(rejectLog(res), ledger.ErrInsufficientMargin.Error()) {
				t.Fatalf("fills %q rejects %q, want the short of 104,000 refused for margin", fillLog(res), rejectLog(res))
			}
		})
	}
}

func TestRightBesideAShortOfItsUnderlyingIsNotLiftedByAsks(t *testing.T) {
	cfg := shortingCfg(t)
	short := order(t, ledger.SideSell, 20, 0, execution.TIFIOC)
	short.LocateID = "locate"
	data := rightThenQuotes(marketData{kind: "quote", ask: "1901x50"})
	res := runOrders(t, data, cfg, map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 10, 0, execution.TIFIOC)}, 2: {short}})
	requireMark(t, res, "AAPL", 2*1901)
	requireMark(t, res, "AAPL.RT", 2*(99-80))
}

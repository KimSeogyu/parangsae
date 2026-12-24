package engine_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type marketData struct {
	at      time.Duration
	kind    string
	bid     string
	ask     string
	symbol  string
	declare instrument.Market
}

func parseLevels(t *testing.T, spec string) []pit.BookLevel {
	t.Helper()
	var out []pit.BookLevel
	for _, field := range strings.Fields(spec) {
		var px, qty int64
		if _, err := fmt.Sscanf(field, "%dx%d", &px, &qty); err != nil {
			t.Fatalf("level %q: %v", field, err)
		}
		out = append(out, pit.BookLevel{Price: mustPx(t, px), Qty: mustQtyInt(t, qty)})
	}
	return out
}

func (d marketData) payload(t *testing.T, seq int, at timeline.UtcMicros) (timeline.FactKind, any) {
	t.Helper()
	bids, asks := parseLevels(t, d.bid), parseLevels(t, d.ask)
	switch d.kind {
	case "snapshot", "delta":
		return timeline.FactOrderBookL2, pit.OrderBookL2{
			Symbol: d.symbol, Market: d.declare, TimestampUs: at, IsSnapshot: d.kind == "snapshot", Sequence: uint64(seq), Bids: bids, Asks: asks,
		}
	case "quote":
		q := pit.QuoteL1{Symbol: d.symbol, Market: d.declare, TimestampUs: at}
		if len(bids) > 0 {
			q.BidPrice, q.BidQty = bids[0].Price, bids[0].Qty
		}
		if len(asks) > 0 {
			q.AskPrice, q.AskQty = asks[0].Price, asks[0].Qty
		}
		return timeline.FactQuoteL1, q
	case "trade":
		return timeline.FactTradeTick, pit.TradeTick{Symbol: d.symbol, Market: d.declare, TimestampUs: at, Price: bids[0].Price, Qty: bids[0].Qty}
	case "grant", "exercise", "split":
		act := ledger.CorpAction{Date: instrument.DateAt(at, d.declare), Symbol: d.symbol, Market: d.declare, Num: 1, Den: 1}
		switch d.kind {
		case "grant":
			act.Kind, act.CashPerShare, act.EntitlementSymbol = ledger.CorpRightsEntitlement, bids[0].Price, d.symbol+".RT"
		case "exercise":
			act.Kind, act.CashPerShare, act.EntitlementSymbol = ledger.CorpRightsExercise, bids[0].Price, d.symbol+".RT"
		default:
			act.Kind, act.Num = ledger.CorpSplit, 2
		}
		return timeline.FactCorpAction, act
	case "bar":
		date := instrument.DateAt(at, d.declare)
		return timeline.FactBar, pit.MarketBar{
			Date: date, Symbol: d.symbol, Market: d.declare, Volume: mustQtyInt(t, 1_000_000), VerifiedRaw: true,
			RawOpen: bids[0].Price, RawHigh: bids[0].Price, RawLow: bids[0].Price, RawClose: bids[0].Price, PrevClose: bids[0].Price,
		}
	}
	t.Fatalf("unknown market data kind %q", d.kind)
	return 0, nil
}

const sessionLength = 24 * time.Hour

func marketDataStream(t *testing.T, data []marketData) *timeline.Stream {
	t.Helper()
	open := timeline.MakeDate(2024, time.January, 2).USMarketOpenMicros()
	var facts []timeline.Fact
	for i, d := range data {
		if d.symbol == "" {
			d.symbol = "AAPL"
		}
		if d.declare == 0 {
			d.declare = instrument.MarketUS
		}
		at := open + timeline.UtcMicros(d.at.Microseconds())
		kind, payload := d.payload(t, i+1, at)
		facts = append(facts, timeline.Fact{TS: bookTS(at), Seq: uint64(i + 1), Symbol: d.symbol, Kind: kind, Payload: payload})
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func order(t *testing.T, side ledger.Side, qty, limit int64, tif execution.TimeInForce) execution.OrderRequest {
	t.Helper()
	ord := execution.OrderRequest{Symbol: "AAPL", Side: side, Type: execution.OrderMarket, TIF: tif, Qty: mustQtyInt(t, qty)}
	if limit > 0 {
		ord.Type, ord.LimitPrice = execution.OrderLimit, mustPx(t, limit)
	}
	return ord
}

func runOrders(t *testing.T, data []marketData, cfg engine.RunConfig, orders map[int][]execution.OrderRequest) *engine.RunResult {
	t.Helper()
	res, err := engine.Run(marketDataStream(t, data), &bookStepStrat{name: "scripted_orders", fn: func(_ *engine.CausalContext, step int) ([]execution.OrderRequest, error) {
		out := orders[step]
		for i := range out {
			out[i].ClientOrderID = fmt.Sprintf("order-%d-%d", step, i)
		}
		return out, nil
	}}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func fillLog(res *engine.RunResult) string {
	var out []string
	for _, f := range res.Fills {
		out = append(out, fmt.Sprintf("%dx%d", f.Price.Ticks()/fixed.Scale, f.Qty.Ticks()/fixed.Scale))
	}
	return strings.Join(out, " ")
}

func TestTakenDepthStaysTakenUntilItsLevelIsUpdated(t *testing.T) {
	book := marketData{kind: "snapshot", bid: "99x5", ask: "100x5 110x100"}
	quote := marketData{kind: "quote", bid: "99x5", ask: "100x5"}
	repeat := func(first marketData, next ...marketData) []marketData {
		out := []marketData{first, {kind: "trade", bid: "105x1"}}
		out = append(out, next...)
		for i := range out {
			out[i].at = time.Duration(i) * time.Minute
		}
		return out
	}
	for name, tc := range map[string]struct {
		data []marketData
		want string
	}{
		"trades":                             {repeat(book, marketData{kind: "trade", bid: "105x1"}, marketData{kind: "trade", bid: "105x1"}), "100x5"},
		"deltas of the bid":                  {repeat(book, marketData{kind: "delta", bid: "98x7"}, marketData{kind: "delta", bid: "97x7"}), "100x5"},
		"deltas of a deeper ask":             {repeat(book, marketData{kind: "delta", ask: "111x7"}, marketData{kind: "delta", ask: "112x7"}), "100x5"},
		"quotes repeating the book":          {repeat(book, marketData{kind: "quote", bid: "98x5", ask: "100x5"}, marketData{kind: "quote", bid: "97x5", ask: "100x5"}), "100x5"},
		"quotes with only the bid changed":   {repeat(quote, marketData{kind: "quote", bid: "98x5", ask: "100x5"}, marketData{kind: "quote", bid: "97x5", ask: "100x5"}), "100x5"},
		"delta repeating the newer quote":    {repeat(book, marketData{kind: "quote", bid: "99x5", ask: "100x3"}, marketData{kind: "delta", ask: "100x3"}, marketData{kind: "trade", bid: "105x1"}), "100x5 100x3"},
		"deltas repeating the level":         {repeat(book, marketData{kind: "delta", bid: "99x5", ask: "100x5"}, marketData{kind: "delta", bid: "99x5", ask: "100x5"}), "100x5"},
		"same quote between deltas of a bid": {repeat(book, marketData{kind: "quote", bid: "99x5", ask: "100x3"}, marketData{kind: "delta", bid: "90x7"}, marketData{kind: "quote", bid: "99x5", ask: "100x3"}, marketData{kind: "delta", bid: "90x8"}, marketData{kind: "quote", bid: "99x5", ask: "100x3"}), "100x5 100x3"},
		"better quote coming and going":      {repeat(quote, marketData{kind: "quote", bid: "98x5", ask: "99x1"}, marketData{kind: "quote", bid: "98x5", ask: "100x5"}), "100x5 99x1"},
		"delta updating the level":           {repeat(book, marketData{kind: "delta", ask: "100x7"}, marketData{kind: "trade", bid: "105x1"}), "100x5 100x7"},
		"quote updating the size":            {repeat(quote, marketData{kind: "quote", bid: "99x5", ask: "100x7"}, marketData{kind: "trade", bid: "105x1"}), "100x5 100x7"},
		"quote leaving and coming back":      {repeat(quote, marketData{kind: "quote", bid: "99x5", ask: "101x5"}, marketData{kind: "quote", bid: "99x5", ask: "100x5"}), "100x5 100x5"},
		"snapshots repeating the level":      {repeat(book, marketData{kind: "snapshot", bid: "98x7", ask: "100x5"}, marketData{kind: "snapshot", bid: "97x7", ask: "100x5"}), "100x5"},
		"snapshot updating the size":         {repeat(book, marketData{kind: "snapshot", bid: "99x5", ask: "100x7"}, marketData{kind: "trade", bid: "105x1"}), "100x5 100x7"},
		"snapshot without the level":         {repeat(book, marketData{kind: "snapshot", bid: "99x5", ask: "101x5"}, marketData{kind: "snapshot", bid: "99x5", ask: "100x5"}), "100x5 100x5"},
		"snapshot with an empty side":        {repeat(book, marketData{kind: "snapshot", bid: "99x5"}, marketData{kind: "snapshot", bid: "99x5", ask: "100x5"}), "100x5 100x5"},
		"level deleted, then added by delta": {repeat(book, marketData{kind: "delta", ask: "100x0"}, marketData{kind: "delta", ask: "100x4"}), "100x5 100x4"},
	} {
		t.Run(name, func(t *testing.T) {
			res := runOrders(t, tc.data, usBookCfg(t, 1), map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 20, 100, execution.TIFDay)}})
			if got := fillLog(res); got != tc.want {
				t.Fatalf("fills %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSnapshotsDeltasAndQuotesOfTheSameMarketFillAlike(t *testing.T) {
	for name, next := range map[string]func(i int) marketData{
		"snapshots": func(i int) marketData {
			return marketData{kind: "snapshot", bid: fmt.Sprintf("99x%d", 10+i), ask: "100x5"}
		},
		"deltas": func(i int) marketData { return marketData{kind: "delta", bid: fmt.Sprintf("99x%d", 10+i)} },
		"quotes": func(i int) marketData {
			return marketData{kind: "quote", bid: fmt.Sprintf("99x%d", 10+i), ask: "100x5"}
		},
	} {
		data := []marketData{{kind: "snapshot", bid: "99x5", ask: "100x5"}}
		for i := range 60 {
			d := next(i)
			d.at = time.Duration(i+1) * time.Second
			data = append(data, d)
		}
		res := runOrders(t, data, usBookCfg(t, 1), map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 500, 100, execution.TIFDay)}})
		if got := fillLog(res); got != "100x5" {
			t.Errorf("%s: fills %q, want the 5 shares that the ask shows for the whole minute", name, got)
		}
	}
}

func TestOneQuoteFillsOneMarketOrderAcrossSteps(t *testing.T) {
	data := []marketData{{kind: "quote", bid: "99x5", ask: "100x5"}}
	orders := map[int][]execution.OrderRequest{}
	for i := range 5 {
		data = append(data, marketData{at: time.Duration(i+1) * time.Second, kind: "trade", bid: "100x1"})
		orders[i] = []execution.OrderRequest{order(t, ledger.SideBuy, 5, 0, execution.TIFIOC)}
	}
	res := runOrders(t, data, usBookCfg(t, 1), orders)
	if fillLog(res) != "100x5" || len(res.RejectedOrders) != 4 {
		t.Fatalf("fills %q rejects %+v, want the 5 displayed shares once and 4 cancels", fillLog(res), res.RejectedOrders)
	}
}

func TestOrdersMatchTheNewestTopOfTheBook(t *testing.T) {
	const ms = time.Millisecond
	for name, tc := range map[string]struct {
		data []marketData
		qty  int64
		want string
	}{
		"quote 10ms after the book": {
			[]marketData{{kind: "snapshot", bid: "99x100", ask: "100x100"}, {at: 10 * ms, kind: "quote", bid: "109x100", ask: "110x100"}, {at: 20 * ms, kind: "quote", bid: "109x100", ask: "110x100"}},
			100, "110x100",
		},
		"quotes of later sessions": {
			[]marketData{{kind: "snapshot", bid: "99x100", ask: "100x100 120x100"}, {at: sessionLength, kind: "quote", bid: "109x100", ask: "110x40"}, {at: 2 * sessionLength, kind: "quote", bid: "109x100", ask: "110x60"}},
			100, "110x60",
		},
		"book depth behind the quote": {
			[]marketData{{kind: "snapshot", bid: "99x100", ask: "100x5 101x5 102x5"}, {at: 10 * ms, kind: "quote", bid: "99x100", ask: "100x2"}, {at: 20 * ms, kind: "quote", bid: "99x100", ask: "100x2"}},
			10, "100x2 101x5 102x3",
		},
		"quote above the first book levels": {
			[]marketData{{kind: "snapshot", bid: "99x100", ask: "100x5 101x5 102x5"}, {at: 10 * ms, kind: "quote", bid: "100x100", ask: "101x4"}, {at: 20 * ms, kind: "quote", bid: "100x100", ask: "101x4"}},
			20, "101x4 102x5",
		},
		"book update after the quote": {
			[]marketData{{kind: "snapshot", bid: "99x100", ask: "100x5"}, {at: 10 * ms, kind: "quote", bid: "109x100", ask: "110x4"}, {at: 20 * ms, kind: "delta", bid: "98x1"}},
			20, "110x4",
		},
		"update of a deeper bid after the quote": {
			[]marketData{{kind: "snapshot", bid: "99x50", ask: "100x50"}, {at: 10 * ms, kind: "quote", bid: "104x50", ask: "105x50"}, {at: 20 * ms, kind: "delta", bid: "90x7"}},
			10, "105x10",
		},
		"update of a deeper ask after the quote": {
			[]marketData{{kind: "snapshot", bid: "99x50", ask: "100x50 107x5"}, {at: 10 * ms, kind: "quote", bid: "104x50", ask: "105x4"}, {at: 20 * ms, kind: "delta", ask: "111x7"}},
			20, "105x4 107x5 111x7",
		},
		"update of a better ask after the quote": {
			[]marketData{{kind: "snapshot", bid: "99x50", ask: "100x50"}, {at: 10 * ms, kind: "quote", bid: "104x50", ask: "105x4"}, {at: 20 * ms, kind: "delta", ask: "100x6"}},
			20, "100x6 105x4",
		},
		"update in the session after the quote": {
			[]marketData{{kind: "snapshot", bid: "99x50", ask: "100x50 107x5"}, {at: 10 * ms, kind: "quote", bid: "104x50", ask: "105x4"}, {at: sessionLength, kind: "delta", bid: "90x7"}},
			20, "107x5",
		},
	} {
		t.Run(name, func(t *testing.T) {
			res := runOrders(t, tc.data, usBookCfg(t, 1), map[int][]execution.OrderRequest{1: {order(t, ledger.SideBuy, tc.qty, 0, execution.TIFIOC)}})
			if got := fillLog(res); got != tc.want {
				t.Fatalf("fills %q, want %q", got, tc.want)
			}
			last := marketDataStream(t, tc.data).DecisionTimes()
			if want := instrument.DateAt(last[len(last)-1].Micros(), instrument.MarketUS); res.Fills[0].Date != want {
				t.Fatalf("fill dated %s, want the session of the match %s", res.Fills[0].Date.ISO(), want.ISO())
			}
		})
	}
}

func TestSellDoesNotMeetAQuotedBidThatANewerAskHasCrossed(t *testing.T) {
	data := []marketData{
		{kind: "snapshot", bid: "99x50", ask: "100x50"},
		{at: time.Second, kind: "trade", bid: "100x1"},
		{at: 2 * time.Second, kind: "quote", bid: "104x50", ask: "105x50"},
		{at: 3 * time.Second, kind: "delta", ask: "100x6"},
	}
	res := runOrders(t, data, usBookCfg(t, 1), map[int][]execution.OrderRequest{
		0: {order(t, ledger.SideBuy, 5, 0, execution.TIFIOC)},
		2: {order(t, ledger.SideSell, 5, 0, execution.TIFIOC)},
	})
	if got := fillLog(res); got != "100x5 99x5" {
		t.Fatalf("fills %q, want the sale at the bid of 99 behind the crossed quote", got)
	}
}

func TestSellMatchesTheNewestBidThenTheDepthBehindIt(t *testing.T) {
	data := []marketData{
		{kind: "snapshot", bid: "99x9 98x5 97x5", ask: "100x50"},
		{at: time.Second, kind: "trade", bid: "100x1"},
		{at: 2 * time.Second, kind: "quote", bid: "98x2", ask: "100x50"},
	}
	res := runOrders(t, data, usBookCfg(t, 1), map[int][]execution.OrderRequest{
		0: {order(t, ledger.SideBuy, 20, 0, execution.TIFIOC)},
		1: {order(t, ledger.SideSell, 6, 0, execution.TIFIOC)},
	})
	if got := fillLog(res); got != "100x20 98x2 97x4" {
		t.Fatalf("fills %q, want the newest bid 98x2 and the depth behind it", got)
	}
}

func TestOrderWaitsForABookOfTheCurrentSession(t *testing.T) {
	data := []marketData{
		{kind: "snapshot", bid: "99x100", ask: "100x100"},
		{at: sessionLength, kind: "trade", bid: "200x1"},
		{at: sessionLength + time.Second, kind: "snapshot", bid: "199x100", ask: "201x100"},
	}
	for _, tif := range []execution.TimeInForce{execution.TIFIOC, execution.TIFFOK} {
		res := runOrders(t, data, usBookCfg(t, 1), map[int][]execution.OrderRequest{0: {order(t, ledger.SideBuy, 10, 0, tif)}})
		if got := fillLog(res); got != "201x10" {
			t.Fatalf("tif %d: fills %q, want the order to skip the book of the previous session and fill at 201", tif, got)
		}
	}
}

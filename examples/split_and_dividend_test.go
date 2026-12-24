package examples_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type holdThousand struct {
	ordered bool
	shares  float64
}

func (*holdThousand) Name() string { return "hold_thousand" }

func (s *holdThousand) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	s.shares = ctx.PositionQty("DEMO")
	if s.ordered {
		return nil, nil
	}
	s.ordered = true
	order, err := strategy.MarketBuy("DEMO", 1000)
	return []strategy.Order{order}, err
}

func isCorpAction(line string) bool { return strings.Contains(line, `"kind":"corp_action"`) }

func documentedCorpActions(t *testing.T) []string {
	t.Helper()
	block := regexp.MustCompile("(?s)```json\n(.*?)```").FindStringSubmatch(readDoc(t, "docs/quickstart.md"))
	if block == nil {
		t.Fatal("docs/quickstart.md has no JSON sample")
	}
	return slices.Collect(strings.Lines(block[1]))
}

func TestSplitAndDividendLinesHaveTheDocumentedEffect(t *testing.T) {
	doc := readDoc(t, "docs/quickstart.md")
	bars := slices.DeleteFunc(slices.Collect(strings.Lines(readDoc(t, "examples/split_and_dividend/sample.jsonl"))), isCorpAction)
	actions := documentedCorpActions(t)
	if len(actions) != 2 || !isCorpAction(actions[0]) || !isCorpAction(actions[1]) {
		t.Fatalf("the documented sample is %q, want one split and one dividend", actions)
	}
	split, dividend := actions[0], actions[1]
	dividendOnSplitDay := strings.NewReplacer("2024-01-12", "2024-01-09", "1705069800000000", "1704810600000000").Replace(dividend)
	splitWithoutPriceChange := strings.NewReplacer("2024-01-09", "2024-01-12", "1704810600000000", "1705069800000000").Replace(split)
	barsAfterSplit := bars[5:]
	const (
		sameDay  = "put the split first when the dividend is per new share, and the dividend first when it is per old share"
		adjusted = "multiplies the shares a second time and shows a false profit, and the court does not notice it"
	)
	for name, tc := range map[string]struct {
		lines      []string
		wantShares float64
		wantProfit string
		documented string
	}{
		"documented lines after the bars": {slices.Concat(bars, actions), 4000, "23699.975", "a profit of 23,699.975"},
		"split only":                      {slices.Concat(actions[:1], bars), 4000, "19699.975", ""},
		"same day, split first":           {slices.Concat(bars, []string{split, dividendOnSplitDay}), 4000, "23699.975", sameDay},
		"same day, dividend first":        {slices.Concat(bars, []string{dividendOnSplitDay, split}), 4000, "20699.975", sameDay},
		"dividend line twice":             {slices.Concat(bars, actions, actions[1:]), 4000, "27699.975", "The same line twice is applied twice."},
		"adjusted prices":                 {barsAfterSplit, 1000, "2423.493625", ""},
		"split line on adjusted prices":   {slices.Concat(barsAfterSplit, []string{splitWithoutPriceChange}), 4000, "392423.493625", adjusted},
		"neither":                         {bars, 1000, "-370300.025", "a loss of 370,300.025"},
	} {
		stream, err := data.LoadStreamJSONL(strings.NewReader(strings.Join(tc.lines, "")))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		holder := &holdThousand{}
		cfg := engine.DefaultConfig(instrument.MarketUS)
		res, err := engine.Run(stream, holder, cfg)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		trades := res.TradePnLs()
		if len(trades) != 1 || holder.shares != tc.wantShares {
			t.Fatalf("%s: %d trades and %v shares, want one trade and %v shares", name, len(trades), holder.shares, tc.wantShares)
		}
		if profit := fixed.FormatDecimal(trades[0].NetPnL.Ticks()); profit != tc.wantProfit || !strings.Contains(doc, tc.documented) {
			t.Errorf("%s: profit %s, want %s, which docs/quickstart.md states as %q", name, profit, tc.wantProfit, tc.documented)
		}
		verdict, err := court.Judge(court.Request{
			HypothesisID: "split_and_dividend", Stream: stream, Config: cfg, Track: court.TrackBetaAudit,
			StrategyFactory: func() strategy.Strategy { return &holdThousand{} },
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		equity, err := res.FinalEquity()
		if err != nil || verdict.Status != court.StatusAuditPass || verdict.FinalEquityTicks != equity.Ticks() {
			t.Errorf("%s: the court gave %s with %d ticks, want AUDIT_PASS with the %d ticks of the run (%v)", name, verdict.Status, verdict.FinalEquityTicks, equity.Ticks(), err)
		}
	}
}

type buyThenOrder struct {
	next strategy.Order
	bars int
}

func (*buyThenOrder) Name() string { return "buy_then_order" }

func (s *buyThenOrder) OnBar(*strategy.Context) ([]strategy.Order, error) {
	s.bars++
	switch s.bars {
	case 1:
		order, err := strategy.MarketBuy("005930", 10)
		return []strategy.Order{order}, err
	case 2:
		return []strategy.Order{s.next}, nil
	default:
		return nil, nil
	}
}

func TestUnadjustedPrevCloseOnAKRXSplitDayBlocksTheDocumentedOrders(t *testing.T) {
	const (
		bar   = `{"kind":"bar","date":"%s","event_ts":%d,"available_ts":%[2]d,"received_ts":%[2]d,"symbol":"005930","market":"KRX_KOSPI","bar":{"raw_open":"%[3]d","raw_high":"%[4]d","raw_low":"%[3]d","raw_close":"%[3]d","prev_close":"%[5]d","volume":"1000000","is_halted":false,"is_delisted":false,"verified_raw":true}}` + "\n"
		split = `{"kind":"corp_action","date":"2024-01-12","event_ts":1705017600000000,"available_ts":1705017600000000,"received_ts":1705017600000000,"symbol":"005930","market":"KRX_KOSPI","corp_action":{"action_kind":"SPLIT","num":%d,"den":%d}}` + "\n"
	)
	sell := must[strategy.Order](t)(strategy.MarketSell("005930", 5))
	buy := must[strategy.Order](t)(strategy.MarketBuy("005930", 5))
	for name, tc := range map[string]struct {
		num, den, before, after int
		blocked, open           strategy.Order
		blockedReason           string
	}{
		"split":         {5, 1, 50000, 10000, sell, buy, "limit_down_lock"},
		"reverse split": {1, 5, 10000, 50000, buy, sell, "limit_up_lock"},
	} {
		reasonFor := func(order strategy.Order, tif strategy.TimeInForce, high, prevClose int) string {
			t.Helper()
			order.TIF = tif
			lines := fmt.Sprintf(bar, "2024-01-10", 1704868200000000, tc.before, tc.before, tc.before) +
				fmt.Sprintf(bar, "2024-01-11", 1704954600000000, tc.before, tc.before, tc.before) +
				fmt.Sprintf(split, tc.num, tc.den) +
				fmt.Sprintf(bar, "2024-01-12", 1705041000000000, tc.after, high, prevClose)
			stream := must[*timeline.Stream](t)(data.LoadStreamJSONL(strings.NewReader(lines)))
			res := must[*engine.Result](t)(engine.Run(stream, &buyThenOrder{next: order}, engine.DefaultConfig(instrument.MarketKRXKOSPI)))
			if len(res.Fills())+len(res.RejectedOrders()) != 2 {
				t.Fatalf("%s: %d fills and %+v rejected, want two orders in all", name, len(res.Fills()), res.RejectedOrders())
			}
			for _, rejected := range res.RejectedOrders() {
				return rejected.Reason
			}
			return ""
		}
		for _, order := range []struct {
			title     string
			order     strategy.Order
			tif       strategy.TimeInForce
			high      int
			prevClose int
			want      string
		}{
			{"single price", tc.blocked, strategy.TIFDay, tc.after, tc.before, tc.blockedReason},
			{"single price, other side", tc.open, strategy.TIFDay, tc.after, tc.before, ""},
			{"moving price", tc.blocked, strategy.TIFDay, tc.after + 100, tc.before, ""},
			{"moving price at the close", tc.blocked, strategy.TIFMOC, tc.after + 100, tc.before, tc.blockedReason},
			{"single price with the documented prev_close", tc.blocked, strategy.TIFDay, tc.after, tc.before * tc.den / tc.num, ""},
			{"close with the documented prev_close", tc.blocked, strategy.TIFMOC, tc.after + 100, tc.before * tc.den / tc.num, ""},
		} {
			if got := reasonFor(order.order, order.tif, order.high, order.prevClose); got != order.want {
				t.Errorf("%s, %s: rejected for %q, want %q", name, order.title, got, order.want)
			}
		}
	}
}

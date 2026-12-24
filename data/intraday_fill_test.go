package data_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type buyOnEveryBar struct {
	seenOpens []float64
	decided   []timeline.UtcMicros
}

func (*buyOnEveryBar) Name() string { return "buy_on_every_bar" }

func (s *buyOnEveryBar) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	bars := ctx.StepBars()
	if len(bars) != 1 {
		return nil, fmt.Errorf("step has %d bars, want 1", len(bars))
	}
	s.seenOpens = append(s.seenOpens, bars[0].Open)
	s.decided = append(s.decided, ctx.DecisionTime().Micros())
	order, err := strategy.MarketBuy(bars[0].Symbol, 1)
	return []strategy.Order{order}, err
}

type hourlyBar struct {
	start time.Time
	open  int
}

func hourlySessions(firstBars []string, perSession int) []hourlyBar {
	var bars []hourlyBar
	for _, first := range firstBars {
		at, err := time.Parse(time.RFC3339, first)
		if err != nil {
			panic(err)
		}
		for h := range perSession {
			bars = append(bars, hourlyBar{start: at.Add(time.Duration(h) * time.Hour), open: 10_000 + 100*len(bars)})
		}
	}
	return bars
}

func assertEachOrderFillsOnTheFollowingBar(t *testing.T, stream *timeline.Stream, market instrument.Market, bars []hourlyBar) {
	t.Helper()
	cfg := engine.DefaultConfig(market)
	cfg.Costs = instrument.CostSchedule{Explicit: true, Market: market, BuyFeeBps: fixed.NewBps(1)}
	strat := &buyOnEveryBar{}
	res, err := engine.Run(stream, strat, cfg)
	if err != nil {
		t.Fatal(err)
	}
	fills := res.Fills()
	if len(strat.decided) != len(bars) || len(fills) != len(bars)-1 || len(res.RejectedOrders()) != 0 {
		t.Fatalf("%d decisions, %d fills, rejected %+v; want %d decisions and a fill for each but the last", len(strat.decided), len(fills), res.RejectedOrders(), len(bars))
	}
	for i, fill := range fills {
		next := bars[i+1]
		if got := fill.Price.Ticks(); got != int64(next.open)*fixed.Scale {
			t.Errorf("order of bar %d filled at %d ticks, want the open %d of the next bar", i, got, next.open)
		}
		if nextStart := timeline.UtcMicros(next.start.UnixMicro()); strat.decided[i] >= nextStart {
			t.Errorf("order of bar %d was decided at %d, not before the next bar starts at %d", i, strat.decided[i], nextStart)
		}
		if ownEnd := timeline.UtcMicros(bars[i].start.Add(time.Hour).UnixMicro()); ownEnd-strat.decided[i] > 1000 {
			t.Errorf("bar %d was visible at %d, before it ended at %d", i, strat.decided[i], ownEnd)
		}
	}
}

func TestHourlyOrdersEachFillOnTheFollowingBar(t *testing.T) {
	krx := []string{"2024-01-02T09:00:00+09:00", "2024-01-03T09:00:00+09:00"}
	crypto := []string{"2024-03-09T00:00:00Z", "2024-03-10T00:00:00Z"}
	for name, tc := range map[string]struct {
		market     instrument.Market
		firstBars  []string
		perSession int
	}{
		"kospi":              {instrument.MarketKRXKOSPI, krx, 6},
		"kosdaq":             {instrument.MarketKRXKOSDAQ, krx, 6},
		"etf":                {instrument.MarketKRXETF, krx, 6},
		"us into summertime": {instrument.MarketUS, []string{"2024-03-08T09:30:00-05:00", "2024-03-11T09:30:00-04:00"}, 7},
		"us into wintertime": {instrument.MarketUS, []string{"2024-11-01T09:30:00-04:00", "2024-11-04T09:30:00-05:00"}, 7},
		"spot":               {instrument.MarketCryptoSpot, crypto, 24},
		"perp":               {instrument.MarketCryptoPerp, crypto, 24},
	} {
		bars := hourlySessions(tc.firstBars, tc.perSession)
		var local, offset strings.Builder
		for _, sb := range []*strings.Builder{&local, &offset} {
			sb.WriteString("datetime,open,high,low,close,volume\n")
		}
		for _, b := range bars {
			row := fmt.Sprintf("%d,%d,%d,%d,1000000\n", b.open, b.open+50, b.open-50, b.open+50)
			local.WriteString(b.start.Format(time.DateTime) + "," + row)
			offset.WriteString(b.start.Format(time.RFC3339) + "," + row)
		}
		for form, csv := range map[string]string{"local": local.String(), "offset": offset.String()} {
			t.Run(name+"/"+form, func(t *testing.T) {
				stream, err := data.LoadOHLCVCSV(strings.NewReader(csv), "005930", tc.market)
				if err != nil {
					t.Fatal(err)
				}
				assertEachOrderFillsOnTheFollowingBar(t, stream, tc.market, bars)
			})
		}
	}
}

func TestHourlyKlineOrdersEachFillOnTheFollowingBar(t *testing.T) {
	bars := hourlySessions([]string{"2024-03-04T00:00:00Z", "2024-03-05T00:00:00Z"}, 24)
	var csv strings.Builder
	for _, b := range bars {
		fmt.Fprintf(&csv, "%d,%d,%d,%d,%d,1000000,%d,1,1,1,1,0\n", b.start.UnixMilli(), b.open, b.open+50, b.open-50, b.open+50, b.start.Add(time.Hour).UnixMilli()-1)
	}
	for _, market := range []instrument.Market{instrument.MarketCryptoSpot, instrument.MarketCryptoPerp} {
		stream, err := data.LoadBinanceVisionKlines(strings.NewReader(csv.String()), "BTCUSDT", market)
		if err != nil {
			t.Fatal(err)
		}
		assertEachOrderFillsOnTheFollowingBar(t, stream, market, bars)
	}
}

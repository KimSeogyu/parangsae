package data_test

import (
	"errors"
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
	watchOnly bool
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
	if s.watchOnly {
		return nil, nil
	}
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
	strat := &buyOnEveryBar{}
	res := runWithOneBpsFee(t, stream, strat, market)
	fills := res.Fills()
	if len(fills) != len(bars)-1 || len(res.RejectedOrders()) != 0 {
		t.Fatalf("%d fills, rejected %+v; want a fill for each of %d bars but the last", len(fills), res.RejectedOrders(), len(bars))
	}
	for i, fill := range fills {
		if got := fill.Price.Ticks(); got != int64(bars[i+1].open)*fixed.Scale {
			t.Errorf("order of bar %d filled at %d ticks, want the open %d of the next bar", i, got, bars[i+1].open)
		}
	}
	assertEachBarIsDecidedBeforeTheNextStarts(t, strat.decided, bars)
}

func assertEachBarIsDecidedBeforeTheNextStarts(t *testing.T, decided []timeline.UtcMicros, bars []hourlyBar) {
	t.Helper()
	if len(decided) != len(bars) {
		t.Fatalf("%d decisions, want one for each of %d bars", len(decided), len(bars))
	}
	for i, next := range bars[1:] {
		if nextStart := timeline.UtcMicros(next.start.UnixMicro()); decided[i] >= nextStart {
			t.Errorf("order of bar %d was decided at %d, not before the next bar starts at %d", i, decided[i], nextStart)
		}
		if ownEnd := timeline.UtcMicros(bars[i].start.Add(time.Hour).UnixMicro()); ownEnd-decided[i] > 1000 {
			t.Errorf("bar %d was visible at %d, before it ended at %d", i, decided[i], ownEnd)
		}
	}
}

func assertPerpBarsAreReadableButNotTradable(t *testing.T, stream *timeline.Stream, bars []hourlyBar) {
	t.Helper()
	if _, err := engine.Run(stream, &buyOnEveryBar{}, withOneBpsFee(instrument.MarketCryptoPerp)); !errors.Is(err, engine.ErrPerpUnsupported) {
		t.Errorf("order for a perpetual: err = %v, want ErrPerpUnsupported", err)
	}
	watcher := &buyOnEveryBar{watchOnly: true}
	runWithOneBpsFee(t, stream, watcher, instrument.MarketCryptoPerp)
	assertEachBarIsDecidedBeforeTheNextStarts(t, watcher.decided, bars)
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
				if tc.market == instrument.MarketCryptoPerp {
					assertPerpBarsAreReadableButNotTradable(t, stream, bars)
					return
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
	load := func(market instrument.Market) *timeline.Stream {
		stream, err := data.LoadBinanceVisionKlines(strings.NewReader(csv.String()), "BTCUSDT", market)
		if err != nil {
			t.Fatal(err)
		}
		return stream
	}
	assertEachOrderFillsOnTheFollowingBar(t, load(instrument.MarketCryptoSpot), instrument.MarketCryptoSpot, bars)
	assertPerpBarsAreReadableButNotTradable(t, load(instrument.MarketCryptoPerp), bars)
}

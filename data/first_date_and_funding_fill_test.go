package data_test

import (
	"errors"
	"fmt"
	"slices"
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

func withOneBpsFee(market instrument.Market) engine.Config {
	cfg := engine.DefaultConfig(market)
	cfg.Costs = instrument.CostSchedule{Explicit: true, Market: market, BuyFeeBps: fixed.NewBps(1)}
	return cfg
}

func runWithOneBpsFee(t *testing.T, stream *timeline.Stream, strat strategy.Strategy, market instrument.Market) *engine.Result {
	t.Helper()
	res, err := engine.Run(stream, strat, withOneBpsFee(market))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestKRXOnePriceBarsFillOnlyOnceThePreviousCloseIsKnown(t *testing.T) {
	const header = "date,open,high,low,close,volume"
	minutes := []string{"2024-01-02 09:00", "2024-01-02 09:01", "2024-01-02 09:02", "2024-01-03 09:00", "2024-01-03 09:01"}
	for name, tc := range map[string]struct {
		header, prevClose string
		rejected, filled  int
	}{
		"derived from the file":     {header, "", 2, 2},
		"given by prev_close cells": {header + ",prev_close", ",10000", 0, 4},
	} {
		csv := tc.header + "\n"
		for _, minute := range minutes {
			csv += minute + ",10000,10000,10000,10000,1000000" + tc.prevClose + "\n"
		}
		stream, err := data.LoadOHLCVCSV(strings.NewReader(csv), "005930", instrument.MarketKRXKOSPI)
		if err != nil {
			t.Fatal(err)
		}
		res := runWithOneBpsFee(t, stream, &buyOnEveryBar{}, instrument.MarketKRXKOSPI)
		if len(res.RejectedOrders()) != tc.rejected || len(res.Fills()) != tc.filled {
			t.Errorf("%s: %d fills, rejected %+v; want %d fills and %d rejections", name, len(res.Fills()), res.RejectedOrders(), tc.filled, tc.rejected)
		}
		for _, r := range res.RejectedOrders() {
			if !strings.Contains(fmt.Sprintf("%+v", r), "missing_prev_close") {
				t.Errorf("%s: rejection %+v, want missing_prev_close", name, r)
			}
		}
	}
}

type buyAt struct{ at timeline.UtcMicros }

func (buyAt) Name() string { return "buy_at" }

func (s buyAt) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	if ctx.DecisionTime().Micros() != s.at {
		return nil, nil
	}
	order, err := strategy.MarketBuy("BTCUSDT", 1)
	return []strategy.Order{order}, err
}

func mergeStreams(t *testing.T, streams ...*timeline.Stream) *timeline.Stream {
	t.Helper()
	var facts []timeline.Fact
	for _, stream := range streams {
		last, _ := stream.LastAvailable()
		for _, f := range stream.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
			facts = append(facts, f.Value())
		}
	}
	slices.SortStableFunc(facts, func(a, b timeline.Fact) int {
		return int(a.TS.Available.Micros() - b.TS.Available.Micros())
	})
	for i := range facts {
		facts[i].Seq = uint64(i + 1)
	}
	merged, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return merged
}

func TestOrderOnAFundingRecordFillsAtTheOpenOfTheBarThatFollows(t *testing.T) {
	first := time.Date(2024, time.March, 4, 0, 0, 0, 0, time.UTC)
	fundingAt := time.Date(2024, time.March, 5, 8, 0, 0, 0, time.UTC)
	funding := fmt.Sprintf("calc_time,funding_interval_hours,last_funding_rate\n%d,8,0.0001\n", fundingAt.UnixMilli())
	for span, wantStart := range map[time.Duration]time.Time{
		24 * time.Hour: fundingAt.Add(16 * time.Hour),
		time.Hour:      fundingAt.Add(time.Hour),
	} {
		var csv strings.Builder
		var wantOpen int
		for i := range int(4 * 24 * time.Hour / span) {
			start, px := first.Add(time.Duration(i)*span), 1000+i
			if start.Equal(wantStart) {
				wantOpen = px
			}
			fmt.Fprintf(&csv, "%d,%d,%d,%d,%d,1000000,%d,1,1,1,1,0\n", start.UnixMilli(), px, px, px, px, start.Add(span).UnixMilli()-1)
		}
		for _, market := range []instrument.Market{instrument.MarketCryptoSpot, instrument.MarketCryptoPerp} {
			klines, err := data.LoadBinanceVisionKlines(strings.NewReader(csv.String()), "BTCUSDT", market)
			if err != nil {
				t.Fatal(err)
			}
			rates, err := data.LoadBinanceVisionFunding(strings.NewReader(funding), "BTCUSDT")
			if err != nil {
				t.Fatal(err)
			}
			strat := buyAt{at: timeline.UtcMicros(fundingAt.UnixMicro())}
			merged := mergeStreams(t, klines, rates)
			if market == instrument.MarketCryptoPerp {
				if _, err := engine.Run(merged, strat, withOneBpsFee(market)); !errors.Is(err, engine.ErrPerpUnsupported) {
					t.Errorf("%s bars: order for a perpetual: err = %v, want ErrPerpUnsupported", span, err)
				}
				continue
			}
			fills := runWithOneBpsFee(t, merged, strat, market).Fills()
			if len(fills) != 1 || fills[0].Price.Ticks() != int64(wantOpen)*fixed.Scale {
				t.Errorf("%s bars of market %d: fills = %+v, want one at the open %d of %s", span, market, fills, wantOpen, wantStart)
			}
		}
	}
}

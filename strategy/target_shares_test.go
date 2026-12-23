package strategy_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type targetHolder struct {
	symbol    string
	targetAt  func(step int) float64
	step      int
	positions []float64
}

func (s *targetHolder) Name() string { return "target_holder" }

func (s *targetHolder) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	target := s.targetAt(s.step)
	s.step++
	s.positions = append(s.positions, ctx.PositionQty(s.symbol))
	ord, ok, err := strategy.TargetShares(ctx, s.symbol, target)
	if err != nil || !ok {
		return nil, err
	}
	return []strategy.Order{ord}, nil
}

func dailyBars(t *testing.T, market instrument.Market, sessions map[string][]int) *timeline.Stream {
	t.Helper()
	var facts []timeline.Fact
	first := timeline.MakeDate(2024, time.March, 4)
	for symbol, days := range sessions {
		for _, day := range days {
			fact, err := strategy.NewBarFact(uint64(len(facts)+1), strategy.Bar{
				Date: first.AddDays(day), Symbol: symbol, Market: market,
				Open: 10_000, High: 10_100, Low: 9_900, Close: 10_000, PrevClose: 10_000, Volume: 1_000_000, VerifiedRaw: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			facts = append(facts, fact)
		}
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func runTarget(t *testing.T, stream *timeline.Stream, strat *targetHolder, cfg engine.Config) *engine.Result {
	t.Helper()
	res, err := engine.Run(stream, strat, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

var twoWeeks = []int{0, 1, 2, 3, 4, 7, 8, 9, 10, 11}

func TestTargetSharesReachesTheSamePositionAtEveryFillDelay(t *testing.T) {
	for delay := 1; delay <= 3; delay++ {
		t.Run(fmt.Sprintf("delay %d", delay), func(t *testing.T) {
			cfg := engine.DefaultConfig(instrument.MarketUS)
			cfg.FillDelayBars = delay
			strat := &targetHolder{symbol: "MSFT", targetAt: func(step int) float64 {
				if step >= 5 {
					return 0
				}
				return 30
			}}
			res := runTarget(t, dailyBars(t, instrument.MarketUS, map[string][]int{"MSFT": twoWeeks}), strat, cfg)
			fills := res.Fills()
			if len(fills) != 2 || fills[0].Side != strategy.SideBuy || fills[1].Side != strategy.SideSell || len(res.RejectedOrders()) != 0 {
				t.Fatalf("want one entry and one exit, got fills=%+v rejects=%+v", fills, res.RejectedOrders())
			}
			for step, qty := range strat.positions {
				if qty != 0 && qty != 30 {
					t.Fatalf("step %d holds %v shares, want 0 or 30: %v", step, qty, strat.positions)
				}
			}
			if last := strat.positions[len(strat.positions)-1]; last != 0 {
				t.Fatalf("final position = %v, want 0", last)
			}
		})
	}
}

func TestTargetSharesDoesNotRepeatAnOrderQueuedOverMissingBars(t *testing.T) {
	stream := dailyBars(t, instrument.MarketUS, map[string][]int{"SPY": twoWeeks, "MSFT": {0, 3, 4, 7, 8, 9, 10, 11}})
	strat := &targetHolder{symbol: "MSFT", targetAt: func(int) float64 { return 30 }}
	res := runTarget(t, stream, strat, engine.DefaultConfig(instrument.MarketUS))
	want, err := fixed.QtyFromInt(30)
	if err != nil {
		t.Fatal(err)
	}
	if fills := res.Fills(); len(fills) != 1 || fills[0].Qty != want {
		t.Fatalf("want one 30-share fill, got %+v (positions %v)", fills, strat.positions)
	}
}

type restingExit struct {
	exitWith  func(ctx *strategy.Context) (strategy.Order, bool, error)
	step      int
	positions []float64
}

func (s *restingExit) Name() string { return "resting_exit" }

func (s *restingExit) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	s.step++
	s.positions = append(s.positions, ctx.PositionQty("MSFT"))
	switch s.step {
	case 1:
		ord, err := strategy.MarketBuy("MSFT", 10)
		return []strategy.Order{ord}, err
	case 3:
		ord, err := strategy.LimitSell("MSFT", 10, 20_000)
		ord.TIF = strategy.TIFGTC
		return []strategy.Order{ord}, err
	case 5:
		ord, ok, err := s.exitWith(ctx)
		if !ok {
			return nil, err
		}
		return []strategy.Order{ord}, err
	}
	return nil, nil
}

func TestRestingGTCOrderBlocksTargetSharesButNotMarketSell(t *testing.T) {
	cases := map[string]struct {
		exitWith func(ctx *strategy.Context) (strategy.Order, bool, error)
		want     float64
	}{
		"TargetShares": {want: 10, exitWith: func(ctx *strategy.Context) (strategy.Order, bool, error) {
			return strategy.TargetShares(ctx, "MSFT", 0)
		}},
		"MarketSell": {want: 0, exitWith: func(*strategy.Context) (strategy.Order, bool, error) {
			ord, err := strategy.MarketSell("MSFT", 10)
			return ord, err == nil, err
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			strat := &restingExit{exitWith: tc.exitWith}
			stream := dailyBars(t, instrument.MarketUS, map[string][]int{"MSFT": twoWeeks})
			res, err := engine.Run(stream, strat, engine.DefaultConfig(instrument.MarketUS))
			if err != nil {
				t.Fatal(err)
			}
			if got := strat.positions[len(strat.positions)-1]; got != tc.want || len(res.RejectedOrders()) != 0 {
				t.Fatalf("final position = %v, want %v (rejects %+v)", got, tc.want, res.RejectedOrders())
			}
		})
	}
}

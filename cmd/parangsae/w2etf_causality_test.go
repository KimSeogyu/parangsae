package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2etfDecisionLog(res *engine.RunResult, upTo timeline.DecisionTime) []string {
	var out []string
	for _, d := range res.Decisions {
		if d.DecisionTime.Micros() > upTo.Micros() {
			break
		}
		for _, o := range d.Orders {
			out = append(out, fmt.Sprintf("%d %s %d %d", d.DecisionTime.Micros(), o.Symbol, o.Side, o.Qty.Ticks()))
		}
	}
	return out
}

func TestW2ETFDecisionsNeverDependOnLaterFacts(t *testing.T) {
	t.Parallel()
	days := wp8bSessionsEndingAt(timeline.MakeDate(2024, time.December, 30), 330)
	monthEnd := w2etfFirstMonthEndFrom(days, 290)
	for _, c := range w2etfCases() {
		t.Run(c.key, func(t *testing.T) {
			t.Parallel()
			stream, actions := w2etfCourtStream(t, w2etfDualBars(c, days, []w2etfAdjustment{
				{symbol: c.assets[0], session: 150, payout: 400},
				{symbol: c.assets[2], session: monthEnd + 1, split: 5},
				{symbol: c.assets[3], session: monthEnd + 2, payout: 700},
			}), days)
			if len(actions) != 3 {
				t.Fatalf("derived %d corporate actions, want 3", len(actions))
			}
			full, err := engine.Run(stream, w2etfStrategy(t, c.key), w2etfConfig(1000))
			if err != nil {
				t.Fatal(err)
			}
			for _, cut := range []int{monthEnd - 1, monthEnd, monthEnd + 1, monthEnd + 3} {
				at := timeline.NewDecisionTime(days[cut].KSTMarketCloseMicros())
				var past []timeline.Fact
				for _, cf := range stream.CausalSlice(at) {
					past = append(past, cf.Value())
				}
				prefix, err := timeline.NewStream(past)
				if err != nil {
					t.Fatal(err)
				}
				res, err := engine.Run(prefix, w2etfStrategy(t, c.key), w2etfConfig(1000))
				if err != nil {
					t.Fatal(err)
				}
				got, want := w2etfDecisionLog(res, at), w2etfDecisionLog(full, at)
				if len(want) == 0 {
					t.Fatalf("no decision up to %s, the check is vacuous", days[cut].ISO())
				}
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Fatalf("decisions up to %s change when later facts are removed:\n got %v\nwant %v", days[cut].ISO(), got, want)
				}
			}
			factory, err := resolveStrategyFactory(c.key)
			if err != nil {
				t.Fatal(err)
			}
			v, err := court.Judge(court.TrialRequest{
				HypothesisID: "w2etf_" + c.key, PreregSHA256: "sha_w2etf", CumulativeTrialsM: 1,
				Stream: stream, StrategyFactory: factory, Config: wp9CourtConfig(instrument.MarketKRXETF),
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range v.Propositions[:2] {
				if !p.Passed {
					t.Fatalf("P%d %s failed: %s (%s)", p.Index, p.Name, p.Summary, p.Counterexample)
				}
			}
		})
	}
}

package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type w2etfAdjustment struct {
	symbol  string
	session int
	payout  int64
	split   int64
}

func w2etfSessionsEndingAt(last timeline.Date, n int) []timeline.Date {
	cal := wp9KRXCal()
	cur := cal.PrevOrSameTradingDay(last)
	out := make([]timeline.Date, n)
	for i := n - 1; i >= 0; i-- {
		out[i] = cur
		cur = cal.AddTradingDays(cur, -1)
	}
	return out
}

func w2etfFirstMonthEndFrom(days []timeline.Date, from int) int {
	for i := from; i+1 < len(days); i++ {
		if monthIndex(days[i]) != monthIndex(days[i+1]) {
			return i
		}
	}
	return len(days) - 1
}

func w2etfStepBps(asset, session int) int64 {
	phase := (session + 17*asset) / 45
	drift := int64(12)
	if (phase+asset)%2 == 1 {
		drift = -11
	}
	amplitude := int64(20 + 15*((asset+phase)%5))
	return drift + amplitude*int64((session+asset)%3-1)
}

func w2etfBuildAdjustmentFacts(c w2etfStrategyCase, days []timeline.Date, adjustments []w2etfAdjustment) (*w2etfStream, int) {
	w := &w2etfStream{volume: 400_000}
	caCount := 0
	for i, sym := range c.streamSymbols() {
		won := int64(20_000 + 1_500*i)
		var prev int64
		for k, d := range days {
			if k > 0 {
				step := w2etfStepBps(i, k)
				if sym == w2etfCash {
					step = int64(k % 2)
				}
				won = won * (10_000 + step) / 10_000
			}
			for _, adj := range adjustments {
				if adj.symbol != sym || adj.session != k {
					continue
				}
				if adj.payout > 0 {
					won -= adj.payout
					w.cashDividend(d, sym, spec.MarketETF, adj.payout)
					caCount++
				}
				if adj.split > 0 {
					won, prev = won/adj.split, prev/adj.split
					w.split(d, sym, spec.MarketETF, adj.split, 1)
					caCount++
				}
			}
			if prev == 0 {
				prev = won
			}
			w.addBar(sym, d, won, prev)
			prev = won
		}
	}
	return w, caCount
}

func w2etfDecisionLog(cap *w2etfCapture, upToUs int64) []string {
	var out []string
	for _, d := range cap.decisions {
		if d.AvailUs > upToUs {
			break
		}
		for _, intent := range d.Intents {
			qty, _ := intent.Qty.WholeInt64()
			out = append(out, fmt.Sprintf("%d %s %s %d", d.AvailUs, intent.InstrumentID.NativeSymbol, string(intent.Side), qty))
		}
	}
	return out
}

func TestW2ETFDecisionsNeverDependOnLaterFacts(t *testing.T) {
	t.Parallel()
	days := w2etfSessionsEndingAt(timeline.MakeDate(2024, time.December, 30), 330)
	monthEnd := w2etfFirstMonthEndFrom(days, 290)
	for _, c := range w2etfCases() {
		t.Run(c.key, func(t *testing.T) {
			t.Parallel()
			w, caCount := w2etfBuildAdjustmentFacts(c, days, []w2etfAdjustment{
				{symbol: c.assets[0], session: 150, payout: 400},
				{symbol: c.assets[2], session: monthEnd + 1, split: 5},
				{symbol: c.assets[3], session: monthEnd + 2, payout: 700},
			})
			if caCount != 3 {
				t.Fatalf("derived %d corporate actions, want 3", caCount)
			}
			facts, meta := w.build(spec.AssetKRXEquity, "dev")
			_, _, fullCap := w2etfRunCap(t, c.key, w, 1000)
			for _, cut := range []int{monthEnd - 1, monthEnd, monthEnd + 1, monthEnd + 3} {
				cutUs := int64(days[cut].KSTMarketCloseMicros())
				var past []timeline.Fact
				for _, f := range facts {
					if f.TS.SourceAvailable <= cutUs {
						past = append(past, f)
					}
				}
				prefixFac := forward.NewMemoryFactIteratorFactory(past, wp9SummarizeFacts(past, w.interner, spec.AssetKRXEquity, "dev"))
				src, _, err := prefixFac.Open("dev", forward.RangeFilter{})
				if err != nil {
					t.Fatal(err)
				}
				cap := &w2etfCapture{inner: w2etfStrategy(t, c.key)}
				if _, err := runtime.Run(context.Background(), w2etfConfig(t, meta.Interner, 1000, nil), src, cap); err != nil {
					t.Fatal(err)
				}
				got, want := w2etfDecisionLog(cap, cutUs), w2etfDecisionLog(fullCap, cutUs)
				if len(want) == 0 {
					t.Fatalf("no decision up to %s, the check is vacuous", days[cut].ISO())
				}
				if !slices.Equal(got, want) {
					t.Fatalf("decisions up to %s change when later facts are removed:\n got %v\nwant %v", days[cut].ISO(), got, want)
				}
			}
			desc, _ := lookupStrategyByCLIKey(c.key)
			fac := forward.NewMemoryFactIteratorFactory(facts, meta)
			v, err := court.Judge(context.Background(), wp9CourtRequest(t, fac, "dev", desc))
			if err != nil {
				t.Fatal(err)
			}
			for i, p := range v.Propositions[:2] {
				if !p.Passed {
					t.Fatalf("P%d %s failed: %s", i+1, p.ID, p.Summary)
				}
			}
		})
	}
}

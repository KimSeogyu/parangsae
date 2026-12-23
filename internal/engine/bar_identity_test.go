package engine

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestOfferedBarsAcceptEachBarIdentityOnceInAnyOrder(t *testing.T) {
	type identity struct {
		symbol   string
		date     timeline.Date
		interval instrument.BarInterval
		session  instrument.Session
		open     timeline.UtcMicros
	}
	rng := rand.New(rand.NewPCG(2, 3))
	for range 50 {
		run := &runState{offeredBars: make(offeredBars), res: &RunResult{}}
		seen := make(map[identity]bool)
		repeats := 0
		for range 400 {
			bar := pit.MarketBar{
				Symbol:   fmt.Sprintf("S%d", rng.IntN(3)),
				Date:     timeline.MakeDate(2024, time.December, 20+rng.IntN(20)),
				Interval: instrument.Interval1D + instrument.BarInterval(rng.IntN(2)),
				Session:  instrument.SessionRegular + instrument.Session(rng.IntN(2)),
				IsHalted: rng.IntN(2) == 0,
			}
			bar.BarStartUs = bar.Date.KSTMarketOpenMicros() + timeline.UtcMicros(rng.IntN(3))
			id := identity{symbol: bar.Symbol, date: bar.Date, interval: bar.Interval, session: bar.Session}
			if bar.Interval != instrument.Interval1D {
				id.open = BarOpenMicros(bar)
			}
			if got, want := run.offerBar(bar), !seen[id]; got != want {
				t.Fatalf("offerBar(%+v) = %v, want %v", bar, got, want)
			}
			if seen[id] {
				repeats++
			}
			seen[id] = true
		}
		if repeats == 0 {
			t.Fatal("no bar was delivered twice, the check is vacuous")
		}
	}
}

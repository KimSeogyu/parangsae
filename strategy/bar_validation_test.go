package strategy_test

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

func TestNewBarFactRejectsImpossibleBars(t *testing.T) {
	cases := map[string]func(*strategy.Bar){
		"missing market":   func(b *strategy.Bar) { b.Market = 0 },
		"unknown market":   func(b *strategy.Bar) { b.Market = 200 },
		"high below low":   func(b *strategy.Bar) { b.High, b.Low = 10, 99 },
		"open above high":  func(b *strategy.Bar) { b.Open = 111 },
		"open below low":   func(b *strategy.Bar) { b.Open = 89 },
		"close above high": func(b *strategy.Bar) { b.Close = 111 },
		"close below low":  func(b *strategy.Bar) { b.Close = 89 },
		"negative volume":  func(b *strategy.Bar) { b.Volume = -1 },
		"nan volume":       func(b *strategy.Bar) { b.Volume = math.NaN() },
	}
	for name, breakBar := range cases {
		t.Run(name, func(t *testing.T) {
			bar := validBar(instrument.MarketUS)
			breakBar(&bar)
			if _, err := strategy.NewBarFact(1, bar); !errors.Is(err, strategy.ErrInvalidOrderInput) {
				t.Fatalf("NewBarFact error = %v, want ErrInvalidOrderInput", err)
			}
		})
	}
}

func TestNewBarFactMarksZeroVolumeSessionAsHalted(t *testing.T) {
	bar := validBar(instrument.MarketKRXKOSPI)
	bar.Volume = 0
	fact, err := strategy.NewBarFact(1, bar)
	if err != nil {
		t.Fatalf("zero-volume session: %v", err)
	}
	if got := fact.Payload.(intpit.MarketBar); !got.IsHalted || !got.Volume.IsZero() {
		t.Fatalf("zero-volume bar = %+v, want a halted bar", got)
	}
	bar.Volume = 1000
	fact, err = strategy.NewBarFact(1, bar)
	if err != nil {
		t.Fatal(err)
	}
	if got := fact.Payload.(intpit.MarketBar); got.IsHalted {
		t.Fatalf("traded bar = %+v, want not halted", got)
	}
}

func TestNewBarFactIgnoresPriceDifferencesBelowOneTick(t *testing.T) {
	tenth, fifth := 0.1, 0.2
	bar := validBar(instrument.MarketUS)
	bar.Open, bar.High, bar.Low, bar.Close = tenth+fifth, 0.3, 0.29, 0.3
	if bar.Open <= bar.High {
		t.Fatalf("open %v must exceed high %v by float noise", bar.Open, bar.High)
	}
	fact, err := strategy.NewBarFact(1, bar)
	if err != nil {
		t.Fatalf("bar with equal open and high ticks: %v", err)
	}
	if got := fact.Payload.(intpit.MarketBar); got.RawOpen != got.RawHigh {
		t.Fatalf("open = %v, high = %v, want the same ticks", got.RawOpen, got.RawHigh)
	}
	bar.Open = 0.30000001
	if _, err := strategy.NewBarFact(1, bar); !errors.Is(err, strategy.ErrInvalidOrderInput) {
		t.Fatalf("open one tick above high: error = %v, want ErrInvalidOrderInput", err)
	}
}

func loadedBar(t *testing.T, open, high, low, volume float64) (intpit.MarketBar, bool) {
	t.Helper()
	csv := fmt.Sprintf("date,open,high,low,close,volume\n2024-07-02,%v,%v,%v,70000,%v\n", open, high, low, volume)
	stream, err := data.LoadOHLCVCSV(strings.NewReader(csv), "005930", instrument.MarketKRXKOSPI)
	if errors.Is(err, data.ErrInvalidCSV) {
		return intpit.MarketBar{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	last, _ := stream.LastAvailable()
	facts := stream.CausalSlice(timeline.NewDecisionTime(last.Micros()))
	if len(facts) != 1 {
		t.Fatalf("loaded %d facts, want 1", len(facts))
	}
	return facts[0].Value().Payload.(intpit.MarketBar), true
}

func TestNewBarFactAcceptsTheSameSessionsAsTheCSVLoader(t *testing.T) {
	cases := map[string]struct {
		open, high, low, volume float64
		accepted                bool
	}{
		"traded session":                {open: 69_000, high: 71_000, low: 68_000, volume: 1000, accepted: true},
		"halted with last close prices": {open: 70_000, high: 70_000, low: 70_000, accepted: true},
		"halted with zero prices":       {accepted: true},
		"zero prices with volume":       {volume: 1000},
		"halted with zero open only":    {high: 70_000, low: 70_000},
		"halted with zero low only":     {open: 70_000, high: 70_000},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			want, loaded := loadedBar(t, tc.open, tc.high, tc.low, tc.volume)
			if loaded != tc.accepted {
				t.Fatalf("loader accepted = %v, want %v", loaded, tc.accepted)
			}
			bar := validBar(instrument.MarketKRXKOSPI)
			bar.Open, bar.High, bar.Low, bar.Close, bar.Volume = tc.open, tc.high, tc.low, 70_000, tc.volume
			fact, err := strategy.NewBarFact(1, bar)
			if !tc.accepted {
				if !errors.Is(err, strategy.ErrInvalidOrderInput) {
					t.Fatalf("NewBarFact error = %v, want ErrInvalidOrderInput", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := fact.Payload.(intpit.MarketBar)
			gotPrices := [4]int64{got.RawOpen.Ticks(), got.RawHigh.Ticks(), got.RawLow.Ticks(), got.RawClose.Ticks()}
			wantPrices := [4]int64{want.RawOpen.Ticks(), want.RawHigh.Ticks(), want.RawLow.Ticks(), want.RawClose.Ticks()}
			if gotPrices != wantPrices || got.Volume != want.Volume || got.IsHalted != want.IsHalted {
				t.Fatalf("NewBarFact bar = %+v, loader bar = %+v", got, want)
			}
		})
	}
}

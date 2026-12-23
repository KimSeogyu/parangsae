package strategy_test

import (
	"errors"
	"math"
	"testing"

	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/strategy"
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

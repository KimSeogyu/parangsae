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

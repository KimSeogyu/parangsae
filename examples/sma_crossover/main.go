// Package main demonstrates a dual-MA crossover strategy verified by parangsae.
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

//go:embed sample.csv
var sampleCSV []byte

type smaCross struct{ closes map[string][]float64 }

func (*smaCross) Name() string { return "sma_crossover" }
func (s *smaCross) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	w := map[string]float64{}
	for _, b := range ctx.StepBars() {
		h := append(s.closes[b.Symbol], b.Close)
		s.closes[b.Symbol] = h
		if len(h) < 10 {
			continue
		}
		s3, s10 := 0.0, 0.0
		for i, v := range h[len(h)-10:] {
			s10 += v
			if i >= 7 {
				s3 += v
			}
		}
		if s3/3 > s10/10 {
			w[b.Symbol] = 0.45
		}
	}
	return strategy.RebalanceWeights(ctx, w)
}
func main() {
	stream, err := data.LoadOHLCVCSV(bytes.NewReader(sampleCSV), "", instrument.MarketUS)
	if err != nil {
		os.Exit(1)
	}
	cfg := engine.DefaultConfig(instrument.MarketUS)
	cfg.HoldoutStart = timeline.MakeDate(2025, 1, 1)
	v, err := court.Judge(court.Request{
		HypothesisID: "sma_crossover_demo", PreregSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Stream: stream, StrategyFactory: func() strategy.Strategy { return &smaCross{closes: map[string][]float64{}} }, Config: cfg,
	})
	if err != nil {
		os.Exit(1)
	}
	fmt.Printf("FinalEquityTicks=%d\n%s", v.FinalEquityTicks, court.FormatVerdict(v))
}

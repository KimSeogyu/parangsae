// Package main demonstrates a dual moving-average crossover evaluated under TrackBetaAudit.
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"log"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
)

const (
	symbol     = "AAPL"
	fastWindow = 3
	slowWindow = 10
)

//go:embed sample.csv
var sampleCSV []byte

type smaCross struct {
	closes []float64
}

func (*smaCross) Name() string { return "sma_crossover" }

func (s *smaCross) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	bar, ok := ctx.Bar(symbol)
	if !ok {
		return nil, nil
	}
	s.closes = append(s.closes, bar.Close)
	if len(s.closes) >= slowWindow && average(s.closes, fastWindow) > average(s.closes, slowWindow) {
		return strategy.RebalanceWeights(ctx, map[string]float64{symbol: 0.9})
	}
	return strategy.RebalanceWeights(ctx, nil)
}

func average(closes []float64, window int) float64 {
	sum := 0.0
	for _, px := range closes[len(closes)-window:] {
		sum += px
	}
	return sum / float64(window)
}

func main() {
	stream, err := data.LoadOHLCVCSV(bytes.NewReader(sampleCSV), "", instrument.MarketUS)
	if err != nil {
		log.Fatal(err)
	}
	verdict, err := court.Judge(court.Request{
		HypothesisID:    "sma_crossover_demo",
		Stream:          stream,
		StrategyFactory: func() strategy.Strategy { return &smaCross{} },
		Config:          engine.DefaultConfig(instrument.MarketUS),
		Track:           court.TrackBetaAudit,
		BenchmarkSymbol: symbol,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("FinalEquityTicks=%d\n%s", verdict.FinalEquityTicks, court.FormatVerdict(verdict))
}

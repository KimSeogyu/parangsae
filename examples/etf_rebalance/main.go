// Package main demonstrates a KRX ETF equal-weight rebalance evaluated under TrackBetaAudit.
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

//go:embed sample.csv
var sampleCSV []byte

type equalWeight struct{}

func (*equalWeight) Name() string { return "etf_equal_weight" }

func (*equalWeight) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	return strategy.RebalanceWeights(ctx, map[string]float64{"069500": 0.5, "114800": 0.5})
}

func main() {
	stream, err := data.LoadOHLCVCSV(bytes.NewReader(sampleCSV), "", instrument.MarketKRXETF)
	if err != nil {
		log.Fatal(err)
	}
	verdict, err := court.Judge(court.Request{
		HypothesisID:    "etf_rebalance_demo",
		Stream:          stream,
		StrategyFactory: func() strategy.Strategy { return &equalWeight{} },
		Config:          engine.DefaultConfig(instrument.MarketKRXETF),
		Track:           court.TrackBetaAudit,
		BenchmarkSymbol: "069500",
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("FinalEquityTicks=%d\n%s", verdict.FinalEquityTicks, court.FormatVerdict(verdict))
}

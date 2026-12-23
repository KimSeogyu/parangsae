// Package main demonstrates a KRX ETF equal-weight rebalance evaluated under TrackBetaAudit.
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
)

//go:embed sample.csv
var sampleCSV []byte

type equalETF struct{ step int }

func (*equalETF) Name() string { return "etf_equal_weight" }
func (s *equalETF) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	s.step++
	if s.step != 1 && s.step%10 != 0 {
		return nil, nil
	}
	return strategy.RebalanceWeights(ctx, map[string]float64{"069500": 0.5, "114800": 0.5})
}
func main() {
	stream, err := data.LoadOHLCVCSV(bytes.NewReader(sampleCSV), "", instrument.MarketKRXETF)
	if err != nil {
		os.Exit(1)
	}
	v, err := court.Judge(court.Request{HypothesisID: "etf_rebalance_demo", Stream: stream, StrategyFactory: func() strategy.Strategy { return &equalETF{} }, Config: engine.DefaultConfig(instrument.MarketKRXETF), Track: court.TrackBetaAudit, BenchmarkSymbol: "069500"})
	if err != nil {
		os.Exit(1)
	}
	fmt.Printf("FinalEquityTicks=%d\n%s", v.FinalEquityTicks, court.FormatVerdict(v))
}

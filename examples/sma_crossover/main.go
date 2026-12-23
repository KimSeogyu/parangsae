// Package main demonstrates a dual-MA crossover strategy verified by parangsae.
package main

import (
	"bytes"
	_ "embed"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
)

//go:embed sample.csv
var sampleCSV []byte

type smaCross [13]float64

func (*smaCross) Name() string { return "sma_crossover" }
func (s *smaCross) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	b, _ := ctx.Bar("AAPL")
	s[10], s[11], s[int(s[12])%10], s[12] = s[10]+b.Close-s[(int(s[12])+7)%10], s[11]+b.Close-s[int(s[12])%10], b.Close, s[12]+1
	if s[12] >= 10 && s[10]/3 > s[11]/10 {
		return strategy.RebalanceWeights(ctx, map[string]float64{"AAPL": 0.9})
	}
	return strategy.RebalanceWeights(ctx, nil)
}
func main() {
	stream, err := data.LoadOHLCVCSV(bytes.NewReader(sampleCSV), "", instrument.MarketUS)
	if err != nil {
		panic(err)
	}
	v, err := court.Judge(court.Request{HypothesisID: "sma_crossover_demo", Stream: stream, StrategyFactory: func() strategy.Strategy { return &smaCross{} }, Config: engine.DefaultConfig(instrument.MarketUS), Track: court.TrackBetaAudit, BenchmarkSymbol: "AAPL"})
	if err != nil {
		panic(err)
	}
	print("FinalEquityTicks=", v.FinalEquityTicks, "\n", court.FormatVerdict(v))
}

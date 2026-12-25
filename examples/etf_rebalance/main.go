// Package main demonstrates a KRX ETF equal-weight rebalance evaluated under beta_audit.
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"log"

	"github.com/KimSeogyu/parangsae"
)

//go:embed sample.csv
var sampleCSV []byte

var (
	id069500 = parangsae.InstrumentID{VenueID: "KRX", MarketType: "etf", NativeSymbol: "069500"}
	id114800 = parangsae.InstrumentID{VenueID: "KRX", MarketType: "etf", NativeSymbol: "114800"}
)

type equalWeight struct{}

func (*equalWeight) CanonicalSpec() string { return "etf_equal_weight" }

func (*equalWeight) OnFact(parangsae.CausalFact, parangsae.PortfolioView) error { return nil }

func (*equalWeight) OnDecision(_ int64, view parangsae.PortfolioView) ([]parangsae.Intent, error) {
	return parangsae.RebalanceWeights(view, view.DefaultRealm(), "KRW", map[parangsae.InstrumentID]float64{
		id069500: 0.5,
		id114800: 0.5,
	})
}

func main() {
	facts, err := parangsae.LoadOHLCVCSV(bytes.NewReader(sampleCSV), parangsae.InstrumentID{VenueID: "KRX", MarketType: "etf"}, "")
	if err != nil {
		log.Fatal(err)
	}
	realm := parangsae.Realm{Env: "backtest", VenueID: "KRX", AccountID: "default"}
	cfg := parangsae.CourtConfig{
		BacktestConfig: parangsae.BacktestConfig{
			Facts:             facts,
			BarInterval:       "1d",
			DefaultRealm:      realm,
			Boards:            map[parangsae.InstrumentID]string{id069500: "ETF", id114800: "ETF"},
			InitialCapital:    map[parangsae.Realm]map[string]string{realm: {"KRW": "100000000"}},
			ReportingCurrency: "KRW",
		},
		StrategyID:   "etf_equal_weight",
		Track:        "beta_audit",
		HypothesisID: "etf_rebalance_demo",
		AssetClass:   "KRX_EQUITY",
		BenchmarkID:  id069500,
	}
	bt, err := parangsae.RunBacktest(cfg.BacktestConfig, &equalWeight{})
	if err != nil {
		log.Fatal(err)
	}
	verdict, err := parangsae.RunCourt(cfg, func() parangsae.Strategy { return &equalWeight{} })
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("FinalEquity=%s\n%s", bt.FinalEquity, parangsae.FormatVerdict(verdict))
}

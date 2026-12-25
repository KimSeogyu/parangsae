// Package main demonstrates a dual moving-average crossover evaluated under beta_audit.
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"log"
	"strconv"

	"github.com/KimSeogyu/parangsae"
)

const (
	fastWindow = 3
	slowWindow = 10
)

//go:embed sample.csv
var sampleCSV []byte

var aaplID = parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "AAPL"}

type smaCross struct {
	fast parangsae.SignalOperator
	slow parangsae.SignalOperator
}

func newSMACross() (parangsae.Strategy, error) {
	fast, err := parangsae.NewSMAOperator(fastWindow)
	if err != nil {
		return nil, err
	}
	slow, err := parangsae.NewSMAOperator(slowWindow)
	if err != nil {
		return nil, err
	}
	return &smaCross{fast: fast, slow: slow}, nil
}

func (*smaCross) CanonicalSpec() string { return "sma_crossover" }

func (s *smaCross) OnFact(ev parangsae.CausalFact, _ parangsae.PortfolioView) error {
	if err := s.fast.Step(ev); err != nil {
		return err
	}
	return s.slow.Step(ev)
}

func (s *smaCross) OnDecision(availUs int64, view parangsae.PortfolioView) ([]parangsae.Intent, error) {
	if s.fast.Ready() && s.slow.Ready() {
		fVal, err1 := s.fast.Value(availUs)
		sVal, err2 := s.slow.Value(availUs)
		if err1 == nil && err2 == nil {
			fNum, _ := strconv.ParseFloat(fVal.Value()[aaplID], 64)
			sNum, _ := strconv.ParseFloat(sVal.Value()[aaplID], 64)
			if fNum > sNum {
				return parangsae.RebalanceWeights(view, view.DefaultRealm(), "USD", map[parangsae.InstrumentID]float64{aaplID: 0.9})
			}
		}
	}
	return parangsae.RebalanceWeights(view, view.DefaultRealm(), "USD", nil)
}

func main() {
	facts, err := parangsae.LoadOHLCVCSV(bytes.NewReader(sampleCSV), parangsae.InstrumentID{VenueID: "US", MarketType: "equity"}, "")
	if err != nil {
		log.Fatal(err)
	}
	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "default"}
	cfg := parangsae.CourtConfig{
		BacktestConfig: parangsae.BacktestConfig{
			Facts:             facts,
			BarInterval:       "1d",
			DefaultRealm:      realm,
			InitialCapital:    map[parangsae.Realm]map[string]string{realm: {"USD": "100000000"}},
			ReportingCurrency: "USD",
		},
		StrategyID:   "sma_crossover",
		Track:        "beta_audit",
		HypothesisID: "sma_crossover_demo",
		AssetClass:   "US_EQUITY",
		BenchmarkID:  aaplID,
	}
	strat, err := newSMACross()
	if err != nil {
		log.Fatal(err)
	}
	bt, err := parangsae.RunBacktest(cfg.BacktestConfig, strat)
	if err != nil {
		log.Fatal(err)
	}
	verdict, err := parangsae.RunCourt(cfg, func() parangsae.Strategy {
		s, _ := newSMACross()
		return s
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("FinalEquity=%s\n%s", bt.FinalEquity, parangsae.FormatVerdict(verdict))
}

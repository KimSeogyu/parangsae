// Package main demonstrates a delta-neutral crypto spot-perp funding carry strategy.
package main

import (
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/KimSeogyu/parangsae"
)

var (
	spotBTC = parangsae.InstrumentID{VenueID: "BINANCE", MarketType: "spot", NativeSymbol: "BTCUSDT"}
	perpBTC = parangsae.InstrumentID{VenueID: "BINANCE", MarketType: "perp", NativeSymbol: "BTCUSDT"}
)

type fundingCarryStrat struct {
	carryOp parangsae.SignalOperator
	entered bool
}

func newFundingCarryStrat() (parangsae.Strategy, error) {
	op, err := parangsae.NewFundingCarryOperator(5, 1095, 48*time.Hour)
	if err != nil {
		return nil, err
	}
	return &fundingCarryStrat{carryOp: op}, nil
}

func (*fundingCarryStrat) CanonicalSpec() string { return "crypto_funding_carry_demo" }

func (s *fundingCarryStrat) OnFact(ev parangsae.CausalFact, _ parangsae.PortfolioView) error {
	return s.carryOp.Step(ev)
}

func (s *fundingCarryStrat) OnDecision(availUs int64, view parangsae.PortfolioView) ([]parangsae.Intent, error) {
	if s.entered || !s.carryOp.Ready() {
		return nil, nil
	}
	val, err := s.carryOp.Value(availUs)
	if err != nil {
		return nil, nil
	}
	apr, _ := strconv.ParseFloat(val.Value()[perpBTC], 64)
	if apr <= 0.05 {
		return nil, nil
	}
	realm := view.DefaultRealm()
	buySpot, err := parangsae.MarketBuy(realm, spotBTC, "0.5")
	if err != nil {
		return nil, err
	}
	shortPerp, err := parangsae.MarketSell(realm, perpBTC, "0.5")
	if err != nil {
		return nil, err
	}
	s.entered = true
	return []parangsae.Intent{buySpot, shortPerp}, nil
}

func buildCryptoCarryFacts() ([]parangsae.Fact, error) {
	start := time.Date(2024, time.January, 1, 0, 0, 0, 0, time.UTC)
	var facts []parangsae.Fact
	for day := range 25 {
		ts := start.Add(time.Duration(day)*24*time.Hour + 23*time.Hour).UnixMicro()
		px := fmt.Sprintf("%d", 40000+day*50)
		spotBar, err := parangsae.NewBarFact(parangsae.BarInput{
			AvailUs: ts, ID: spotBTC, Open: px, High: px, Low: px, Close: px, Volume: "1000", VerifiedRaw: true,
		})
		if err != nil {
			return nil, err
		}
		perpBar, err := parangsae.NewBarFact(parangsae.BarInput{
			AvailUs: ts, ID: perpBTC, Open: px, High: px, Low: px, Close: px, Volume: "1000", VerifiedRaw: true,
		})
		if err != nil {
			return nil, err
		}
		mark, err := parangsae.NewMarkIndexFact(ts, perpBTC, px, px)
		if err != nil {
			return nil, err
		}
		funding, err := parangsae.NewFundingRateFact(ts, perpBTC, "0.0005")
		if err != nil {
			return nil, err
		}
		facts = append(facts, spotBar, perpBar, mark, funding)
	}
	return facts, nil
}

func main() {
	facts, err := buildCryptoCarryFacts()
	if err != nil {
		log.Fatal(err)
	}
	realm := parangsae.Realm{Env: "backtest", VenueID: "BINANCE", AccountID: "default"}
	cfg := parangsae.CourtConfig{
		BacktestConfig: parangsae.BacktestConfig{
			Facts:             facts,
			BarInterval:       "1d",
			DefaultRealm:      realm,
			InitialCapital:    map[parangsae.Realm]map[string]string{realm: {"USDT": "1000000"}},
			ReportingCurrency: "USDT",
		},
		StrategyID:   "crypto_funding_carry_demo",
		Track:        "beta_audit",
		HypothesisID: "crypto_funding_carry_demo",
		AssetClass:   "CRYPTO_SPOT_PERP",
	}
	strat, err := newFundingCarryStrat()
	if err != nil {
		log.Fatal(err)
	}
	bt, err := parangsae.RunBacktest(cfg.BacktestConfig, strat)
	if err != nil {
		log.Fatal(err)
	}
	verdict, err := parangsae.RunCourt(cfg, func() parangsae.Strategy {
		s, _ := newFundingCarryStrat()
		return s
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("FinalEquity=%s\n%s", bt.FinalEquity, parangsae.FormatVerdict(verdict))
}

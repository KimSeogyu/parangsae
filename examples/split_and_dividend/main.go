// Package main buys a synthetic US stock and holds it through a 4:1 split and a cash dividend.
package main

import (
	"fmt"
	"log"
	"time"

	"github.com/KimSeogyu/parangsae"
)

var demoID = parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "DEMO"}

type buyAndHold struct {
	ordered bool
	shares  string
}

func (*buyAndHold) CanonicalSpec() string { return "buy_and_hold" }

func (*buyAndHold) OnFact(parangsae.CausalFact, parangsae.PortfolioView) error { return nil }

func (s *buyAndHold) OnDecision(_ int64, view parangsae.PortfolioView) ([]parangsae.Intent, error) {
	s.shares = view.PositionQty(view.DefaultRealm(), demoID)
	if s.ordered {
		return nil, nil
	}
	ord, err := parangsae.MarketBuy(view.DefaultRealm(), demoID, "1000")
	if err != nil {
		return nil, err
	}
	s.ordered = true
	return []parangsae.Intent{ord}, nil
}

func buildSplitAndDividendFacts() ([]parangsae.Fact, error) {
	sessions := []struct {
		day   string
		open  string
		close string
	}{
		{"2024-01-02", "400", "400"},
		{"2024-01-03", "400", "404"},
		{"2024-01-04", "404", "408"},
		{"2024-01-05", "408", "412"},
		{"2024-01-08", "412", "416"},
		{"2024-01-09", "104", "105"},
		{"2024-01-10", "105", "106"},
		{"2024-01-11", "106", "107"},
		{"2024-01-12", "106", "108"},
		{"2024-01-16", "108", "110"},
	}
	var facts []parangsae.Fact
	for i, s := range sessions {
		dt, _ := time.Parse("2006-01-02", s.day)
		openUs := dt.Add(14*time.Hour + 30*time.Minute).UnixMicro()
		closeUs := dt.Add(21 * time.Hour).UnixMicro()
		if i == 5 {
			f, err := parangsae.NewSplitFact(openUs, demoID, 4, 1)
			if err != nil {
				return nil, err
			}
			facts = append(facts, f)
		}
		if i == 8 {
			f, err := parangsae.NewDividendFact(openUs, demoID, "1")
			if err != nil {
				return nil, err
			}
			facts = append(facts, f)
		}
		bar, err := parangsae.NewBarFact(parangsae.BarInput{
			AvailUs: closeUs, ID: demoID, Open: s.open, High: s.close, Low: s.open, Close: s.close, Volume: "1000000", VerifiedRaw: true,
		})
		if err != nil {
			return nil, err
		}
		facts = append(facts, bar)
	}
	return facts, nil
}

func main() {
	facts, err := buildSplitAndDividendFacts()
	if err != nil {
		log.Fatal(err)
	}
	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "default"}
	cfg := parangsae.CourtConfig{
		BacktestConfig: parangsae.BacktestConfig{
			Facts:             facts,
			BarInterval:       "1d",
			DefaultRealm:      realm,
			InitialCapital:    map[parangsae.Realm]map[string]string{realm: {"USD": "1000000"}},
			ReportingCurrency: "USD",
		},
		StrategyID:   "buy_and_hold",
		Track:        "beta_audit",
		HypothesisID: "split_and_dividend_demo",
		AssetClass:   "US_EQUITY",
	}
	holder := &buyAndHold{}
	bt, err := parangsae.RunBacktest(cfg.BacktestConfig, holder)
	if err != nil {
		log.Fatal(err)
	}
	verdict, err := parangsae.RunCourt(cfg, func() parangsae.Strategy { return &buyAndHold{} })
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("bought 1000 shares, hold %s, final_equity %s\n%s", holder.shares, bt.FinalEquity, parangsae.FormatVerdict(verdict))
}

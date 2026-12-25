package examples_test

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae"
)

type intradayDelayStrategy struct {
	realm   parangsae.Realm
	id      parangsae.InstrumentID
	barIdx  int
	buyBar  int
	fillQty string
}

func (*intradayDelayStrategy) CanonicalSpec() string { return "intraday_delay" }

func (s *intradayDelayStrategy) OnFact(ev parangsae.CausalFact, view parangsae.PortfolioView) error {
	if ev.Value().Kind() == parangsae.FactBar {
		s.barIdx++
		s.fillQty = view.PositionQty(s.realm, s.id)
	}
	return nil
}

func (s *intradayDelayStrategy) OnDecision(_ int64, view parangsae.PortfolioView) ([]parangsae.Intent, error) {
	s.fillQty = view.PositionQty(s.realm, s.id)
	if s.barIdx == 1 && s.buyBar == 0 {
		s.buyBar = s.barIdx
		in, err := parangsae.MarketBuy(s.realm, s.id, "10")
		if err != nil {
			return nil, err
		}
		return []parangsae.Intent{in}, nil
	}
	return nil, nil
}

func TestDocumentedIntradayNextBarExecution(t *testing.T) {
	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "main"}
	id := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "AAPL"}
	base := time.Date(2025, 1, 6, 15, 0, 0, 0, time.UTC)

	var facts []parangsae.Fact
	prices := []struct{ open, close string }{
		{"100", "100"},
		{"102", "104"},
		{"104", "106"},
	}
	for i, px := range prices {
		f, err := parangsae.NewBarFact(parangsae.BarInput{
			AvailUs: base.Add(time.Duration(i) * time.Minute).UnixMicro(),
			ID:      id,
			Open:    px.open, High: "110", Low: "99", Close: px.close, Volume: "10000", VerifiedRaw: true,
		})
		if err != nil {
			t.Fatalf("NewBarFact: %v", err)
		}
		facts = append(facts, f)
	}

	strat := &intradayDelayStrategy{realm: realm, id: id}
	res, err := parangsae.RunBacktest(parangsae.BacktestConfig{
		Facts:          facts,
		BarInterval:    "1m",
		DefaultRealm:   realm,
		InitialCapital: map[parangsae.Realm]map[string]string{realm: {"USD": "10000"}},
	}, strat)
	if err != nil {
		t.Fatalf("RunBacktest: %v", err)
	}
	if !res.ConservationOK || res.FillCount != 1 {
		t.Fatalf("expected 1 next-bar fill with conservation, got %+v", res)
	}
	if strat.fillQty != "10" {
		t.Fatalf("expected position 10 shares, got %q", strat.fillQty)
	}
	if res.FinalEquity == "10000" {
		t.Fatalf("expected equity mark-to-market change at bar 3, got %s", res.FinalEquity)
	}
}

type cancelRestingStrategy struct {
	realm    parangsae.Realm
	id       parangsae.InstrumentID
	step     int
	canceled bool
}

func (*cancelRestingStrategy) CanonicalSpec() string { return "cancel_resting" }

func (*cancelRestingStrategy) OnFact(parangsae.CausalFact, parangsae.PortfolioView) error {
	return nil
}

func (s *cancelRestingStrategy) OnDecision(_ int64, view parangsae.PortfolioView) ([]parangsae.Intent, error) {
	s.step++
	if s.step == 1 {
		return []parangsae.Intent{{
			Action: "submit", Realm: s.realm, InstrumentID: s.id,
			Side: "buy", OrderType: "limit", TIF: "gtc", Qty: "5", LimitPrice: "80",
		}}, nil
	}
	if s.step == 2 {
		wo := view.WorkingOrders(s.realm, s.id)
		if len(wo) == 1 {
			s.canceled = true
			return []parangsae.Intent{parangsae.CancelOrder(s.realm, wo[0])}, nil
		}
	}
	return nil, nil
}

func TestDocumentedLimitTIFAndCancelOrder(t *testing.T) {
	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "main"}
	id := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "AAPL"}
	days := []int{2, 3, 6, 7}
	var facts []parangsae.Fact
	for i, d := range days {
		low := "95"
		if i == 2 {
			low = "79"
		}
		f, err := parangsae.NewBarFact(parangsae.BarInput{
			AvailUs: time.Date(2025, 1, d, 21, 0, 0, 0, time.UTC).UnixMicro(),
			ID:      id,
			Open:    "100", High: "105", Low: low, Close: "101", Volume: "10000", VerifiedRaw: true,
		})
		if err != nil {
			t.Fatalf("NewBarFact: %v", err)
		}
		facts = append(facts, f)
	}

	strat := &cancelRestingStrategy{realm: realm, id: id}
	res, err := parangsae.RunBacktest(parangsae.BacktestConfig{
		Facts:          facts,
		BarInterval:    "1d",
		DefaultRealm:   realm,
		InitialCapital: map[parangsae.Realm]map[string]string{realm: {"USD": "5000"}},
	}, strat)
	if err != nil {
		t.Fatalf("RunBacktest: %v", err)
	}
	if !strat.canceled || res.FillCount != 0 || !res.ConservationOK {
		t.Fatalf("expected resting GTC limit order canceled before bar 3 dip, got canceled=%v res=%+v", strat.canceled, res)
	}
}

type tPlus2RebalanceStrategy struct {
	realm    parangsae.Realm
	idA, idB parangsae.InstrumentID
	step     int
	sawCash  string
}

func (*tPlus2RebalanceStrategy) CanonicalSpec() string { return "tplus2_rebalance" }

func (*tPlus2RebalanceStrategy) OnFact(parangsae.CausalFact, parangsae.PortfolioView) error {
	return nil
}

func (s *tPlus2RebalanceStrategy) OnDecision(_ int64, view parangsae.PortfolioView) ([]parangsae.Intent, error) {
	s.step++
	if s.step == 1 {
		return parangsae.RebalanceWeights(view, s.realm, "KRW", map[parangsae.InstrumentID]float64{s.idA: 0.9})
	}
	if s.step == 2 {
		s.sawCash = view.Cash(s.realm, "KRW")
		return parangsae.RebalanceWeights(view, s.realm, "KRW", map[parangsae.InstrumentID]float64{s.idB: 0.9})
	}
	return nil, nil
}

func TestDocumentedRebalanceRespectsSettledCash(t *testing.T) {
	realm := parangsae.Realm{Env: "backtest", VenueID: "KRX", AccountID: "main"}
	idA := parangsae.InstrumentID{VenueID: "KRX", MarketType: "etf", NativeSymbol: "069500"}
	idB := parangsae.InstrumentID{VenueID: "KRX", MarketType: "etf", NativeSymbol: "114800"}
	dates := []int{2, 3, 6, 7, 8}
	var facts []parangsae.Fact
	for _, d := range dates {
		ts := time.Date(2025, 1, d, 6, 30, 0, 0, time.UTC).UnixMicro()
		fA, _ := parangsae.NewBarFact(parangsae.BarInput{
			AvailUs: ts, ID: idA, Open: "10000", High: "10100", Low: "9900", Close: "10000", Volume: "100000", PrevClose: "10000", VerifiedRaw: true,
		})
		fB, _ := parangsae.NewBarFact(parangsae.BarInput{
			AvailUs: ts, ID: idB, Open: "10000", High: "10100", Low: "9900", Close: "10000", Volume: "100000", PrevClose: "10000", VerifiedRaw: true,
		})
		facts = append(facts, fA, fB)
	}

	strat := &tPlus2RebalanceStrategy{realm: realm, idA: idA, idB: idB}
	res, err := parangsae.RunBacktest(parangsae.BacktestConfig{
		Facts:          facts,
		BarInterval:    "1d",
		DefaultRealm:   realm,
		Boards:         map[parangsae.InstrumentID]string{idA: "ETF", idB: "ETF"},
		InitialCapital: map[parangsae.Realm]map[string]string{realm: {"KRW": "1000000"}},
	}, strat)
	if err != nil {
		t.Fatalf("RunBacktest: %v", err)
	}
	if !res.ConservationOK || res.RejectedCount != 0 {
		t.Fatalf("expected settled-cash clamping without rejections, got %+v", res)
	}
	if res.FillCount < 2 {
		t.Fatalf("expected buy A + sell A + affordable buy B fills, got %+v", res)
	}
}

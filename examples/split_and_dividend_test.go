package examples_test

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae"
)

type holdDemoStrategy struct {
	realm   parangsae.Realm
	id      parangsae.InstrumentID
	qty     string
	ordered bool
	shares  string
	cash    string
}

func (*holdDemoStrategy) CanonicalSpec() string { return "hold_demo" }

func (s *holdDemoStrategy) OnFact(parangsae.CausalFact, parangsae.PortfolioView) error {
	return nil
}

func (s *holdDemoStrategy) OnDecision(_ int64, view parangsae.PortfolioView) ([]parangsae.Intent, error) {
	s.shares = view.PositionQty(s.realm, s.id)
	s.cash = view.Cash(s.realm, "USD")
	if s.ordered {
		return nil, nil
	}
	ord, err := parangsae.MarketBuy(s.realm, s.id, s.qty)
	if err != nil {
		return nil, err
	}
	s.ordered = true
	return []parangsae.Intent{ord}, nil
}

func usDayTS(year int, month time.Month, day int, hour, min int) int64 {
	return time.Date(year, month, day, hour, min, 0, 0, time.UTC).UnixMicro()
}

func mustBar(t *testing.T, id parangsae.InstrumentID, availUs int64, o, c string) parangsae.Fact {
	t.Helper()
	f, err := parangsae.NewBarFact(parangsae.BarInput{
		AvailUs: availUs, ID: id, Open: o, High: "1000", Low: "1", Close: c, Volume: "100000", VerifiedRaw: true,
	})
	if err != nil {
		t.Fatalf("NewBarFact: %v", err)
	}
	return f
}

func TestSplitAndDividendBuyAndHoldConservation(t *testing.T) {
	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "default"}
	id := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "DEMO"}
	days := []struct {
		day int
		px  string
	}{
		{2, "400"}, {3, "400"}, {4, "400"}, {5, "400"}, {8, "400"},
		{9, "100"}, {10, "100"}, {11, "100"}, {12, "100"}, {16, "100"},
	}
	var facts []parangsae.Fact
	for i, d := range days {
		openUs := usDayTS(2024, 1, d.day, 14, 30)
		closeUs := usDayTS(2024, 1, d.day, 21, 0)
		if i == 5 {
			sp, err := parangsae.NewSplitFact(openUs, id, 4, 1)
			if err != nil {
				t.Fatalf("NewSplitFact: %v", err)
			}
			facts = append(facts, sp)
		}
		if i == 8 {
			dv, err := parangsae.NewDividendFact(openUs, id, "1")
			if err != nil {
				t.Fatalf("NewDividendFact: %v", err)
			}
			facts = append(facts, dv)
		}
		facts = append(facts, mustBar(t, id, closeUs, d.px, d.px))
	}

	strat := &holdDemoStrategy{realm: realm, id: id, qty: "1000"}
	cfg := parangsae.BacktestConfig{
		Facts:          facts,
		BarInterval:    "1d",
		DefaultRealm:   realm,
		InitialCapital: map[parangsae.Realm]map[string]string{realm: {"USD": "1000000"}},
	}
	res, err := parangsae.RunBacktest(cfg, strat)
	if err != nil {
		t.Fatalf("RunBacktest: %v", err)
	}
	if !res.ConservationOK || res.FillCount != 1 {
		t.Fatalf("unexpected backtest result: %+v", res)
	}
	if strat.shares != "4000" {
		t.Fatalf("expected 4000 shares after 4:1 split, got %q", strat.shares)
	}

	verdict, err := parangsae.RunCourt(parangsae.CourtConfig{
		BacktestConfig: cfg,
		StrategyID:     "split_div_test",
		Track:          "beta_audit",
		HypothesisID:   "split_div_smoke",
		AssetClass:     "US_EQUITY",
	}, func() parangsae.Strategy { return &holdDemoStrategy{realm: realm, id: id, qty: "1000"} })
	if err != nil || verdict.Status != "AUDIT_PASS" || len(verdict.PropositionsPassed) != 4 {
		t.Fatalf("RunCourt failed: err=%v verdict=%+v\n%s", err, verdict, parangsae.FormatVerdict(verdict))
	}
}

func TestSplitOnlyForwardAndReverse(t *testing.T) {
	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "default"}
	id := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "DEMO"}

	for _, tc := range []struct {
		name     string
		num, den int64
		postPx   string
		wantQty  string
	}{
		{name: "forward_2_to_1", num: 2, den: 1, postPx: "200", wantQty: "2000"},
		{name: "reverse_1_to_4", num: 1, den: 4, postPx: "400", wantQty: "250"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := []parangsae.Fact{
				mustBar(t, id, usDayTS(2024, 1, 2, 21, 0), "400", "400"),
				mustBar(t, id, usDayTS(2024, 1, 3, 21, 0), "400", "400"),
			}
			sp, err := parangsae.NewSplitFact(usDayTS(2024, 1, 4, 14, 30), id, tc.num, tc.den)
			if err != nil {
				t.Fatalf("NewSplitFact: %v", err)
			}
			facts = append(facts, sp,
				mustBar(t, id, usDayTS(2024, 1, 4, 21, 0), tc.postPx, tc.postPx),
				mustBar(t, id, usDayTS(2024, 1, 5, 21, 0), tc.postPx, tc.postPx),
			)
			strat := &holdDemoStrategy{realm: realm, id: id, qty: "1000"}
			res, err := parangsae.RunBacktest(parangsae.BacktestConfig{
				Facts:          facts,
				BarInterval:    "1d",
				DefaultRealm:   realm,
				InitialCapital: map[parangsae.Realm]map[string]string{realm: {"USD": "1000000"}},
			}, strat)
			if err != nil || !res.ConservationOK || strat.shares != tc.wantQty {
				t.Fatalf("case %s failed: err=%v shares=%q res=%+v", tc.name, err, strat.shares, res)
			}
		})
	}
}

func TestSameDaySplitAndDividendOrdering(t *testing.T) {
	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "default"}
	id := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "DEMO"}

	runOrder := func(splitFirst bool) string {
		facts := []parangsae.Fact{
			mustBar(t, id, usDayTS(2024, 1, 2, 21, 0), "400", "400"),
			mustBar(t, id, usDayTS(2024, 1, 3, 21, 0), "400", "400"),
		}
		tSplit := usDayTS(2024, 1, 4, 14, 30)
		tDiv := usDayTS(2024, 1, 4, 14, 31)
		if !splitFirst {
			tDiv, tSplit = tSplit, tDiv
		}
		sp, _ := parangsae.NewSplitFact(tSplit, id, 4, 1)
		dv, _ := parangsae.NewDividendFact(tDiv, id, "1")
		facts = append(facts, sp, dv,
			mustBar(t, id, usDayTS(2024, 1, 4, 21, 0), "100", "100"),
			mustBar(t, id, usDayTS(2024, 1, 5, 21, 0), "100", "100"),
		)
		strat := &holdDemoStrategy{realm: realm, id: id, qty: "1000"}
		res, err := parangsae.RunBacktest(parangsae.BacktestConfig{
			Facts:          facts,
			BarInterval:    "1d",
			DefaultRealm:   realm,
			InitialCapital: map[parangsae.Realm]map[string]string{realm: {"USD": "1000000"}},
		}, strat)
		if err != nil || !res.ConservationOK {
			t.Fatalf("RunBacktest splitFirst=%v failed: err=%v res=%+v", splitFirst, err, res)
		}
		return res.FinalEquity
	}

	eqSplitFirst := runOrder(true)
	eqDivFirst := runOrder(false)
	if eqSplitFirst <= eqDivFirst {
		t.Fatalf("expected split-before-dividend equity (%s) > dividend-before-split equity (%s)", eqSplitFirst, eqDivFirst)
	}
}

func TestDuplicateDividendRejected(t *testing.T) {
	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "default"}
	id := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "DEMO"}
	ts := usDayTS(2024, 1, 3, 14, 30)
	dv1, _ := parangsae.NewDividendFact(ts, id, "1")
	dv2, _ := parangsae.NewDividendFact(ts, id, "1")
	facts := []parangsae.Fact{
		mustBar(t, id, usDayTS(2024, 1, 2, 21, 0), "400", "400"),
		dv1, dv2,
		mustBar(t, id, usDayTS(2024, 1, 3, 21, 0), "400", "400"),
	}
	if _, err := parangsae.RunBacktest(parangsae.BacktestConfig{
		Facts:          facts,
		BarInterval:    "1d",
		DefaultRealm:   realm,
		InitialCapital: map[parangsae.Realm]map[string]string{realm: {"USD": "100000"}},
	}, &holdDemoStrategy{realm: realm, id: id, qty: "100"}); err == nil {
		t.Fatal("expected duplicate dividend fact error")
	}
}

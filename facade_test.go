package parangsae_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae"
)

func tsDay(day int) int64 {
	dates := []int{2, 3, 6, 7, 8, 9, 10, 13, 14, 15}
	return time.Date(2025, 1, dates[day-1], 21, 0, 0, 0, time.UTC).UnixMicro()
}

func makeUSFacts(days int) []parangsae.Fact {
	idA := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "AAPL"}
	idM := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "MSFT"}
	var out []parangsae.Fact
	for d := 1; d <= days; d++ {
		pxA := "100"
		if d > 1 {
			pxA = "102"
		}
		if d == 3 {
			pxA = "96"
		}
		if d >= 4 {
			pxA = "108"
		}
		pxM := "200"
		if d >= 3 {
			pxM = "205"
		}
		fA, _ := parangsae.NewBarFact(parangsae.BarInput{
			AvailUs: tsDay(d), ID: idA, Open: pxA, High: "120", Low: "90", Close: pxA, Volume: "100000", VerifiedRaw: true,
		})
		fM, _ := parangsae.NewBarFact(parangsae.BarInput{
			AvailUs: tsDay(d), ID: idM, Open: pxM, High: "220", Low: "190", Close: pxM, Volume: "100000", VerifiedRaw: true,
		})
		out = append(out, fA, fM)
	}
	return out
}

func TestFactConstructorsAndAccessors(t *testing.T) {
	id := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "AAPL"}
	ts := tsDay(2)

	bar, err := parangsae.NewBarFact(parangsae.BarInput{
		AvailUs: ts, ID: id, Open: "100", High: "105", Low: "99", Close: "104", Volume: "5000", PrevClose: "99.5", VerifiedRaw: true,
	})
	if err != nil {
		t.Fatalf("NewBarFact: %v", err)
	}
	if bar.Kind() != parangsae.FactBar || bar.InstrumentID() != id {
		t.Fatalf("unexpected bar metadata: %q %+v", bar.Kind(), bar.InstrumentID())
	}
	bd, ok := bar.Bar()
	if !ok || bd.Close != "104" || bd.PrevClose != "99.5" {
		t.Fatalf("unexpected Bar(): %+v %v", bd, ok)
	}

	if _, err := parangsae.NewBarFact(parangsae.BarInput{
		AvailUs: ts, ID: id, Open: "100", High: "99", Low: "98", Close: "99", Volume: "10",
	}); err == nil {
		t.Fatal("expected invalid OHLC error")
	}

	fr, err := parangsae.NewFundingRateFact(ts, parangsae.InstrumentID{VenueID: "BINANCE", MarketType: "perp", NativeSymbol: "BTCUSDT"}, "0.0001")
	if err != nil {
		t.Fatalf("NewFundingRateFact: %v", err)
	}
	if frd, ok := fr.FundingRate(); !ok || fr.Kind() != parangsae.FactFundingRate || frd.Rate != "0.0001" {
		t.Fatalf("unexpected FundingRate: %+v %v", frd, ok)
	}

	mi, err := parangsae.NewMarkIndexFact(ts, parangsae.InstrumentID{VenueID: "BINANCE", MarketType: "perp", NativeSymbol: "BTCUSDT"}, "50000", "49990")
	if err != nil {
		t.Fatalf("NewMarkIndexFact: %v", err)
	}
	if mid, ok := mi.MarkIndex(); !ok || mi.Kind() != parangsae.FactMarkIndex || mid.Mark != "50000" || mid.Index != "49990" {
		t.Fatalf("unexpected MarkIndex: %+v %v", mid, ok)
	}

	fx, err := parangsae.NewFXRateFact(ts, "usd", "krw", "1350.5")
	if err != nil {
		t.Fatalf("NewFXRateFact: %v", err)
	}
	if fxd, ok := fx.FXRate(); !ok || fx.Kind() != parangsae.FactFXRate || fxd.FromAsset != "USD" || fxd.ToAsset != "KRW" || fxd.Rate != "1350.5" {
		t.Fatalf("unexpected FXRate: %+v %v", fxd, ok)
	}
	if _, err := parangsae.NewFXRateFact(ts, "USD", "USD", "1"); err == nil {
		t.Fatal("expected same-asset FX error")
	}

	st, err := parangsae.NewUniverseStatusFact(ts, id, "halted")
	if err != nil {
		t.Fatalf("NewUniverseStatusFact: %v", err)
	}
	if std, ok := st.UniverseStatus(); !ok || st.Kind() != parangsae.FactUniverseStatus || std.Status != "halted" {
		t.Fatalf("unexpected UniverseStatus: %+v %v", std, ok)
	}
	if _, err := parangsae.NewUniverseStatusFact(ts, id, "unknown"); err == nil {
		t.Fatal("expected invalid universe status error")
	}

	ser, err := parangsae.NewSeriesFact(parangsae.SeriesInput{
		AvailUs: ts, Name: "VIX", Value: "18.5", Unit: "ratio", RevisionID: "r1",
	})
	if err != nil {
		t.Fatalf("NewSeriesFact: %v", err)
	}
	if sd, ok := ser.Series(); !ok || ser.Kind() != parangsae.FactSeries || sd.Name != "VIX" || sd.Value != "18.5" {
		t.Fatalf("unexpected Series: %+v %v", sd, ok)
	}

	div, err := parangsae.NewDividendFact(ts, id, "1.25")
	if err != nil {
		t.Fatalf("NewDividendFact: %v", err)
	}
	if dd, ok := div.Dividend(); !ok || div.Kind() != parangsae.FactDividend || dd.CashPerShare != "1.25" {
		t.Fatalf("unexpected Dividend: %+v %v", dd, ok)
	}

	sp, err := parangsae.NewSplitFact(ts, id, 4, 1)
	if err != nil {
		t.Fatalf("NewSplitFact: %v", err)
	}
	if spd, ok := sp.Split(); !ok || sp.Kind() != parangsae.FactSplit || spd.Num != 4 || spd.Den != 1 {
		t.Fatalf("unexpected Split: %+v %v", spd, ok)
	}
	if _, err := parangsae.NewSplitFact(ts, id, 0, 1); err == nil {
		t.Fatal("expected non-positive split error")
	}
}

func TestLoadOHLCVCSVAndErrors(t *testing.T) {
	multiCSV := strings.Join([]string{
		"date,symbol,open,high,low,close,volume",
		"2025-01-03T15:00:00Z,AAPL,102,104,101,103,1200",
		"2025-01-02,AAPL,100,103,99,102,1000",
		"2025-01-02,MSFT,200,202,199,201,900",
	}, "\n")
	baseUS := parangsae.InstrumentID{VenueID: "US", MarketType: "equity"}
	facts, err := parangsae.LoadOHLCVCSV(strings.NewReader(multiCSV), baseUS, "")
	if err != nil {
		t.Fatalf("LoadOHLCVCSV multi: %v", err)
	}
	if len(facts) != 3 {
		t.Fatalf("expected 3 facts, got %d", len(facts))
	}
	b0, _ := facts[0].Bar()
	if facts[0].InstrumentID().NativeSymbol != "AAPL" || b0.Close != "102" {
		t.Fatalf("expected AAPL day 1 first, got %+v %+v", facts[0].InstrumentID(), b0)
	}
	b2, _ := facts[2].Bar()
	if b2.PrevClose != "102" {
		t.Fatalf("expected auto PrevClose=102 on AAPL day 2, got %q", b2.PrevClose)
	}

	singleCSV := strings.Join([]string{
		"date,open,high,low,close,volume",
		"2025-01-02,100,102,99,101,500",
	}, "\n")
	id := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "AAPL"}
	single, err := parangsae.LoadOHLCVCSV(strings.NewReader(singleCSV), id, "")
	if err != nil || len(single) != 1 || single[0].InstrumentID() != id {
		t.Fatalf("LoadOHLCVCSV single failed: len=%d err=%v", len(single), err)
	}

	dupCSV := "date,symbol,open,high,low,close,volume\n2025-01-02,AAPL,100,101,99,100,10\n2025-01-02,AAPL,100,101,99,100,10\n"
	if _, err := parangsae.LoadOHLCVCSV(strings.NewReader(dupCSV), baseUS, ""); err == nil {
		t.Fatal("expected duplicate row error")
	}

	badHeader := "ts,symbol,open,high,low,close,volume\n2025-01-02,AAPL,10,10,10,10,1\n"
	if _, err := parangsae.LoadOHLCVCSV(strings.NewReader(badHeader), baseUS, ""); err == nil {
		t.Fatal("expected invalid header error")
	}
}

type mockPortfolioView struct {
	realm   parangsae.Realm
	cash    string
	equity  string
	held    map[parangsae.InstrumentID]string
	marks   map[parangsae.InstrumentID]string
	working map[parangsae.InstrumentID][]string
}

func (m *mockPortfolioView) DefaultRealm() parangsae.Realm { return m.realm }
func (m *mockPortfolioView) Realms() []parangsae.Realm     { return []parangsae.Realm{m.realm} }
func (m *mockPortfolioView) RealmForInstrument(parangsae.InstrumentID) (parangsae.Realm, bool) {
	return m.realm, true
}
func (m *mockPortfolioView) Cash(parangsae.Realm, string) string                { return m.cash }
func (m *mockPortfolioView) FreeMargin(parangsae.Realm, string) (string, error) { return m.cash, nil }
func (m *mockPortfolioView) PositionQty(_ parangsae.Realm, id parangsae.InstrumentID) string {
	if q, ok := m.held[id]; ok {
		return q
	}
	return "0"
}
func (m *mockPortfolioView) HeldInstruments(parangsae.Realm) []parangsae.InstrumentID {
	var out []parangsae.InstrumentID
	for id := range m.held {
		out = append(out, id)
	}
	return out
}
func (m *mockPortfolioView) MarkPrice(id parangsae.InstrumentID) (string, bool) {
	p, ok := m.marks[id]
	return p, ok
}
func (m *mockPortfolioView) WorkingOrders(_ parangsae.Realm, id parangsae.InstrumentID) []string {
	return m.working[id]
}
func (m *mockPortfolioView) Equity(parangsae.Realm, string) (string, error) { return m.equity, nil }

func TestOrderHelpersAndRebalanceWeights(t *testing.T) {
	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "main"}
	idA := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "AAPL"}
	idM := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "MSFT"}
	idNoMark := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "DEMO"}

	buy, err := parangsae.MarketBuy(realm, idA, "10")
	if err != nil || buy.Side != "buy" || buy.OrderType != "market" || buy.TIF != "" {
		t.Fatalf("unexpected MarketBuy: %+v %v", buy, err)
	}
	sell, err := parangsae.MarketSell(realm, idA, "5")
	if err != nil || sell.Side != "sell" || sell.Qty != "5" {
		t.Fatalf("unexpected MarketSell: %+v %v", sell, err)
	}
	if _, err := parangsae.MarketBuy(realm, idA, "0"); err == nil {
		t.Fatal("expected non-positive qty error")
	}
	cancel := parangsae.CancelOrder(realm, "ord-1")
	if cancel.Action != "cancel" || cancel.TargetClientOrderID != "ord-1" {
		t.Fatalf("unexpected CancelOrder: %+v", cancel)
	}

	view := &mockPortfolioView{
		realm:  realm,
		cash:   "1000",
		equity: "2000",
		held:   map[parangsae.InstrumentID]string{idM: "5"},
		marks:  map[parangsae.InstrumentID]string{idA: "100", idM: "200"},
	}
	intents, err := parangsae.RebalanceWeights(view, realm, "USD", map[parangsae.InstrumentID]float64{
		idA:      0.4,
		idNoMark: 0.1,
	})
	if err != nil {
		t.Fatalf("RebalanceWeights: %v", err)
	}
	if len(intents) != 2 || intents[0].Side != "sell" || intents[0].InstrumentID != idM || intents[0].Qty != "5" {
		t.Fatalf("expected sell-first liquidation of MSFT then buy AAPL, got %+v", intents)
	}
	if intents[1].Side != "buy" || intents[1].InstrumentID != idA || intents[1].Qty != "8" {
		t.Fatalf("expected buy 8 AAPL, got %+v", intents[1])
	}

	for _, bad := range []map[parangsae.InstrumentID]float64{
		{idA: math.NaN()},
		{idA: math.Inf(1)},
		{idA: -0.1},
		{idA: 0.6, idM: 0.6},
	} {
		if _, err := parangsae.RebalanceWeights(view, realm, "USD", bad); err == nil {
			t.Fatalf("expected weight validation error for %+v", bad)
		}
	}
	if _, err := parangsae.RebalanceWeights(nil, realm, "USD", nil); err == nil {
		t.Fatal("expected nil view error")
	}
}

type operatorsTestStrategy struct {
	ops   []parangsae.SignalOperator
	realm parangsae.Realm
	idA   parangsae.InstrumentID
	step  int
}

func (s *operatorsTestStrategy) OnFact(ev parangsae.CausalFact, _ parangsae.PortfolioView) error {
	for _, op := range s.ops {
		if err := op.Step(ev); err != nil {
			return err
		}
	}
	return nil
}

func (s *operatorsTestStrategy) OnDecision(availUs int64, _ parangsae.PortfolioView) ([]parangsae.Intent, error) {
	s.step++
	for _, op := range s.ops {
		if op.Ready() {
			if _, err := op.Value(availUs); err != nil {
				return nil, err
			}
		}
	}
	if s.step == 1 {
		intent, err := parangsae.MarketBuy(s.realm, s.idA, "5")
		if err != nil {
			return nil, err
		}
		return []parangsae.Intent{intent}, nil
	}
	if s.step == 4 {
		intent, err := parangsae.MarketSell(s.realm, s.idA, "5")
		if err != nil {
			return nil, err
		}
		return []parangsae.Intent{intent}, nil
	}
	return nil, nil
}

func (s *operatorsTestStrategy) CanonicalSpec() string { return "operators-test" }

func TestAllSignalOperatorsAndBacktest(t *testing.T) {
	idA := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "AAPL"}
	idM := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "MSFT"}
	idBTC := parangsae.InstrumentID{VenueID: "BINANCE", MarketType: "perp", NativeSymbol: "BTCUSDT"}

	sma, err := parangsae.NewSMAOperator(2)
	if err != nil {
		t.Fatalf("NewSMAOperator: %v", err)
	}
	ema, err := parangsae.NewEMAOperator(2)
	if err != nil {
		t.Fatalf("NewEMAOperator: %v", err)
	}
	vol, err := parangsae.NewVolOperator(3, 252)
	if err != nil {
		t.Fatalf("NewVolOperator: %v", err)
	}
	fc, err := parangsae.NewFundingCarryOperator(2, 1095, 48*time.Hour)
	if err != nil {
		t.Fatalf("NewFundingCarryOperator: %v", err)
	}
	rank, err := parangsae.NewCSRankOperator(sma, 48*time.Hour)
	if err != nil {
		t.Fatalf("NewCSRankOperator: %v", err)
	}
	zscore, err := parangsae.NewCSZScoreOperator(sma, 48*time.Hour)
	if err != nil {
		t.Fatalf("NewCSZScoreOperator: %v", err)
	}
	win, err := parangsae.NewWinsorizeOperator(zscore, 1000, 48*time.Hour)
	if err != nil {
		t.Fatalf("NewWinsorizeOperator: %v", err)
	}
	vt, err := parangsae.NewVolTargetWeightsOperator(rank, vol, parangsae.VolTargetConfig{
		TargetVolBps: 1000, MaxWeightBps: 5000, MaxGrossBps: 10000, MaxAge: 48 * time.Hour,
	})
	if err != nil {
		t.Fatalf("NewVolTargetWeightsOperator: %v", err)
	}
	reg, err := parangsae.NewRegime4AxisOperator(parangsae.Regime4AxisConfig{
		MinDwellDays: 1, HamiltonP00Bps: 9000, HamiltonP11Bps: 9000,
		HamiltonLowSigmaMultBps: 8000, HamiltonHighSigmaMultBps: 15000,
		HamiltonInitialSigmaBps: 1500, HamiltonSigmaFloorBps: 500, HamiltonSigmaCeilingBps: 5000,
		HamiltonBaselineWindow: 3, RVShortWindow: 2, RVLongWindow: 4,
		ERShortWindow: 2, ERLongWindow: 4, DrawdownWindow: 3, CorrWindow: 3,
		InflationCorrBps: 2000, RiskOffBTCStockBps: 5000,
		CarryRichAPRBps: 500, CarryNeutralFloorAPRBps: 100,
		EquityID: idA, BondID: idM, BTCID: idBTC,
		FundingIDs: []parangsae.InstrumentID{idBTC}, FundingPeriodsPerYear: 1095,
		VIXSeries: "VIX", VIX3MSeries: "VIX3M",
	})
	if err != nil {
		t.Fatalf("NewRegime4AxisOperator: %v", err)
	}

	if _, err := parangsae.NewCSRankOperator(nil, time.Hour); err == nil {
		t.Fatal("expected nil src error")
	}
	if _, err := parangsae.NewVolTargetWeightsOperator(rank, nil, parangsae.VolTargetConfig{}); err == nil {
		t.Fatal("expected nil volOp error")
	}

	realm := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "main"}
	strat := &operatorsTestStrategy{
		ops:   []parangsae.SignalOperator{sma, ema, vol, fc, rank, zscore, win, vt, reg},
		realm: realm,
		idA:   idA,
	}
	res, err := parangsae.RunBacktest(parangsae.BacktestConfig{
		Facts:          makeUSFacts(6),
		BarInterval:    "1d",
		DefaultRealm:   realm,
		InitialCapital: map[parangsae.Realm]map[string]string{realm: {"USD": "10000"}},
	}, strat)
	if err != nil {
		t.Fatalf("RunBacktest: %v", err)
	}
	if !res.ConservationOK || res.FillCount < 2 || res.TradeCount < 1 {
		t.Fatalf("unexpected backtest result: %+v", res)
	}
	if res.MaxDrawdown == "0" {
		t.Fatalf("expected non-zero MaxDrawdown across dip, got %+v", res)
	}
	for _, op := range strat.ops {
		if op.CanonicalSpec() == "" {
			t.Fatal("empty CanonicalSpec on operator")
		}
	}
}

func TestRunBacktestValidationAndCourt(t *testing.T) {
	realmKRX := parangsae.Realm{Env: "backtest", VenueID: "KRX", AccountID: "main"}
	idKRX := parangsae.InstrumentID{VenueID: "KRX", MarketType: "etf", NativeSymbol: "069500"}
	krxBar, _ := parangsae.NewBarFact(parangsae.BarInput{
		AvailUs: tsDay(2), ID: idKRX, Open: "10000", High: "10100", Low: "9900", Close: "10050", Volume: "10000",
	})
	noop := &operatorsTestStrategy{realm: realmKRX, idA: idKRX}

	if _, err := parangsae.RunBacktest(parangsae.BacktestConfig{
		Facts: []parangsae.Fact{krxBar}, BarInterval: "1d", DefaultRealm: realmKRX,
		InitialCapital: map[parangsae.Realm]map[string]string{realmKRX: {"KRW": "1000000"}},
	}, noop); err == nil {
		t.Fatal("expected board required error for dynamic KRX instrument")
	}

	if _, err := parangsae.RunBacktest(parangsae.BacktestConfig{
		Facts: []parangsae.Fact{krxBar}, DevManifestPath: "/tmp/m.json", BarInterval: "1d", DefaultRealm: realmKRX,
		Boards:         map[parangsae.InstrumentID]string{idKRX: "ETF"},
		InitialCapital: map[parangsae.Realm]map[string]string{realmKRX: {"KRW": "1000000"}},
	}, noop); err == nil {
		t.Fatal("expected mutual exclusion error between Facts and DevManifestPath")
	}

	if _, err := parangsae.RunBacktest(parangsae.BacktestConfig{
		Facts: []parangsae.Fact{krxBar, krxBar}, BarInterval: "1d", DefaultRealm: realmKRX,
		Boards:         map[parangsae.InstrumentID]string{idKRX: "ETF"},
		InitialCapital: map[parangsae.Realm]map[string]string{realmKRX: {"KRW": "1000000"}},
	}, noop); err == nil {
		t.Fatal("expected duplicate fact error")
	}

	realmUS := parangsae.Realm{Env: "backtest", VenueID: "US", AccountID: "main"}
	idA := parangsae.InstrumentID{VenueID: "US", MarketType: "equity", NativeSymbol: "AAPL"}
	facts := makeUSFacts(6)
	courtCfg := parangsae.CourtConfig{
		BacktestConfig: parangsae.BacktestConfig{
			Facts: facts, BarInterval: "1d", DefaultRealm: realmUS,
			InitialCapital: map[parangsae.Realm]map[string]string{realmUS: {"USD": "10000"}},
		},
		StrategyID:   "facade_us_test",
		Track:        "beta_audit",
		HypothesisID: "facade_smoke",
		AssetClass:   "US_EQUITY",
	}

	badCourt := courtCfg
	badCourt.FillDelayBars = 2
	if _, err := parangsae.RunCourt(badCourt, func() parangsae.Strategy { return &operatorsTestStrategy{realm: realmUS, idA: idA} }); err == nil {
		t.Fatal("expected FillDelayBars > 1 rejection")
	}
	badCourt = courtCfg
	badCourt.CostStressMultiplier = 2
	if _, err := parangsae.RunCourt(badCourt, func() parangsae.Strategy { return &operatorsTestStrategy{realm: realmUS, idA: idA} }); err == nil {
		t.Fatal("expected CostStressMultiplier > 1 rejection")
	}

	v1, err := parangsae.RunCourt(courtCfg, func() parangsae.Strategy { return &operatorsTestStrategy{realm: realmUS, idA: idA} })
	if err != nil {
		t.Fatalf("RunCourt beta_audit: %v", err)
	}
	v2, err := parangsae.RunCourt(courtCfg, func() parangsae.Strategy { return &operatorsTestStrategy{realm: realmUS, idA: idA} })
	if err != nil {
		t.Fatalf("RunCourt repeat: %v", err)
	}
	if v1.Status != "AUDIT_PASS" || len(v1.PropositionsPassed) != 4 {
		t.Fatalf("expected AUDIT_PASS with 4 propositions, got %+v\n%s", v1, parangsae.FormatVerdict(v1))
	}

	var r1, r2 struct {
		Payload struct {
			ManifestSHA256 string `json:"dev_manifest_sha256"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(v1.ReceiptJSON, &r1); err != nil {
		t.Fatalf("unmarshal v1 receipt: %v", err)
	}
	if err := json.Unmarshal(v2.ReceiptJSON, &r2); err != nil {
		t.Fatalf("unmarshal v2 receipt: %v", err)
	}
	if r1.Payload.ManifestSHA256 == "" || r1.Payload.ManifestSHA256 != r2.Payload.ManifestSHA256 {
		t.Fatalf("expected deterministic non-empty ManifestSHA256, got %q vs %q", r1.Payload.ManifestSHA256, r2.Payload.ManifestSHA256)
	}
	if !strings.Contains(parangsae.FormatVerdict(v1), "AUDIT_PASS") {
		t.Fatal("FormatVerdict missing status")
	}

	loglessCfg := courtCfg
	loglessCfg.Track = ""
	vl, err := parangsae.RunCourt(loglessCfg, func() parangsae.Strategy { return &operatorsTestStrategy{realm: realmUS, idA: idA} })
	if err != nil {
		t.Fatalf("RunCourt logless alpha: %v", err)
	}
	if vl.Status != "UNCOUNTED_PASS" && vl.Status != "REFUTED" {
		t.Fatalf("expected UNCOUNTED_PASS or REFUTED for logless alpha, got %q", vl.Status)
	}

	alphaCfg := courtCfg
	alphaCfg.Track = ""
	alphaCfg.ScratchTrialLogPath = filepath.Join(t.TempDir(), "research", "prereg", "bad.jsonl")
	if _, err := parangsae.RunCourt(alphaCfg, func() parangsae.Strategy { return &operatorsTestStrategy{realm: realmUS, idA: idA} }); err == nil {
		t.Fatal("expected ScratchTrialLogPath inside research/prereg to be rejected")
	}

	preregBytes := []byte("hypothesis: facade_smoke\n")
	preregPath := filepath.Join(t.TempDir(), "prereg.md")
	if err := os.WriteFile(preregPath, preregBytes, 0o600); err != nil {
		t.Fatalf("write prereg: %v", err)
	}
	sum := sha256.Sum256(preregBytes)
	alphaCfg.PreregPath = preregPath
	alphaCfg.PreregSHA256 = hex.EncodeToString(sum[:])
	alphaCfg.ScratchTrialLogPath = filepath.Join(t.TempDir(), "scratch_trials.jsonl")
	va, err := parangsae.RunCourt(alphaCfg, func() parangsae.Strategy { return &operatorsTestStrategy{realm: realmUS, idA: idA} })
	if err != nil {
		t.Fatalf("RunCourt alpha: %v", err)
	}
	if va.Status != "UNCOUNTED_PASS" && va.Status != "REFUTED" {
		t.Fatalf("expected UNCOUNTED_PASS or REFUTED for alpha track, got %q", va.Status)
	}
	if _, err := os.Stat(alphaCfg.ScratchTrialLogPath); err != nil {
		t.Fatalf("expected scratch trial log written: %v", err)
	}

	if !strings.Contains(parangsae.FormatVerdict(parangsae.CourtVerdict{Status: "REFUTED", PropositionsPassed: []string{"P1"}}), "REFUTED") {
		t.Fatal("FormatVerdict fallback failed")
	}
}

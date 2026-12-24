package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type impersonatingStrategy struct {
	engine.Strategy
	name   string
	params string
}

func (s impersonatingStrategy) Name() string { return s.name }

func (s impersonatingStrategy) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, s.params) }

type provenRun struct {
	strategyKey string
	barMarket   string
	params      string
	config      engine.RunConfig
}

func provenRunOf(t *testing.T, strategyKey string) provenRun {
	t.Helper()
	cash, err := fixed.CashFromInt(100_000_000)
	if err != nil {
		t.Fatal(err)
	}
	return provenRun{
		strategyKey: strategyKey,
		params:      fmt.Sprintf("%+v", w2etfStrategy(t, strategyKey)),
		config: engine.RunConfig{
			Mode: execution.ModeBacktest, InitialCash: cash,
			Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), IdleCashRateBps: fixed.NewBps(300),
			FillDelayBars: 1, MaxParticipationBps: fixed.NewBps(1000), HoldoutStart: timeline.MakeDate(2025, time.January, 1),
		},
	}
}

type buyBeforeTheJump struct{ ordered map[string]bool }

func (*buyBeforeTheJump) Name() string { return "buy_before_the_jump" }

func (s *buyBeforeTheJump) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	qty, err := fixed.QtyFromInt(1000)
	if err != nil {
		return nil, err
	}
	var orders []execution.OrderRequest
	for f := range ctx.StepFacts() {
		bar, ok := f.Value().Payload.(pit.MarketBar)
		if !ok {
			continue
		}
		side, id := ledger.SideBuy, "buy-"+bar.Symbol
		if bar.RawClose.Ticks() > 10_000*fixed.Scale {
			side, id = ledger.SideSell, "sell-"+bar.Symbol
		}
		if s.ordered[id] {
			continue
		}
		s.ordered[id] = true
		orders = append(orders, execution.OrderRequest{ClientOrderID: id, Symbol: bar.Symbol, Market: bar.Market, Side: side, Type: execution.OrderMarket, Qty: qty})
	}
	return orders, nil
}

func writeBarsOfTheTenderFixture(t *testing.T, path, market string, year, cycles int) {
	t.Helper()
	bars := slices.DeleteFunc(buildCLITenderRecords(year, cycles), func(rec streamjsonl.Record) bool { return rec.Kind != "bar" })
	for i := range bars {
		bars[i].Market = market
	}
	if err := WriteStreamJSONL(path, bars); err != nil {
		t.Fatal(err)
	}
}

func (r provenRun) liveGateArgs(t *testing.T) []string {
	t.Helper()
	f := wp6NewCourtFixture(t)
	newTrader := func() engine.Strategy { return w2etfStrategy(t, "tender") }
	if r.barMarket != "" {
		newTrader = func() engine.Strategy { return &buyBeforeTheJump{ordered: map[string]bool{}} }
		writeBarsOfTheTenderFixture(t, f.dev, r.barMarket, 2024, 5)
		writeBarsOfTheTenderFixture(t, f.hold, r.barMarket, 2025, 3)
	}
	dev, _, err := LoadStreamJSONL(f.dev)
	if err != nil {
		t.Fatal(err)
	}
	hold, _, err := LoadStreamJSONL(f.hold)
	if err != nil {
		t.Fatal(err)
	}
	trialLog, err := court.CanonicalTrialLog(f.prereg)
	if err != nil {
		t.Fatal(err)
	}
	name := w2etfStrategy(t, r.strategyKey).Name()
	v, err := court.Judge(court.TrialRequest{
		HypothesisID: "H_LIVE_COVERAGE", PreregSHA256: testHex64, DataSHA256: testHex64, TrialLog: trialLog,
		Stream: dev, HoldoutStream: hold, UnlockHoldout: true, Config: r.config,
		StrategyFactory: func() engine.Strategy {
			return impersonatingStrategy{Strategy: newTrader(), name: name, params: r.params}
		},
	})
	if err != nil || v.Status != court.StatusProvenValid {
		t.Fatalf("setup: the judged run must be PROVEN_VALID, err=%v:\n%s", err, court.FormatVerdict(v))
	}
	raw, err := court.MarshalVerdictJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	receipt := filepath.Join(f.dir, "proven.json")
	if err := os.WriteFile(receipt, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"--strategy=" + r.strategyKey, "--proven-receipt=" + receipt, "--trial-log=" + f.canonical}
}

const judgedTenderFixtureUniverse = "001410:KRX_KOSPI,001010:KRX_KOSPI,001110:KRX_KOSPI,001210:KRX_KOSPI,001310:KRX_KOSPI"

func TestLiveAcceptsAReceiptOnlyForTheUniverseItWasJudgedOn(t *testing.T) {
	gate := provenRunOf(t, "etf_cta").liveGateArgs(t)
	if ok, logs := liveReceiptGateResult(t, append(gate, "--universe="+judgedTenderFixtureUniverse)...); !ok {
		t.Fatalf("live must accept the judged universe in any order: %s", logs)
	}
	for name, universe := range map[string]string{
		"unrelated stocks": "005930:KRX_KOSPI,035720:KRX_KOSPI,247540:KRX_KOSDAQ",
		"judged subset":    "001010:KRX_KOSPI",
		"judged and more":  judgedTenderFixtureUniverse + ",005930:KRX_KOSPI",
	} {
		if ok, logs := liveReceiptGateResult(t, append(gate, "--universe="+universe)...); ok || !strings.Contains(logs, "bar_symbols") {
			t.Errorf("%s: live must refuse a universe the court did not judge, accepted=%v logs=%s", name, ok, logs)
		}
	}
}

func TestLiveSellsUnderTheTaxThatTheReceiptWasJudgedWith(t *testing.T) {
	asStocks := judgedTenderFixtureUniverse
	asETFs := strings.ReplaceAll(asStocks, "KRX_KOSPI", "KRX_ETF")
	afterAMove := strings.Replace(asStocks, "001010:KRX_KOSPI", "001010:KRX_KOSDAQ", 1)
	for _, tc := range []struct {
		strategyKey, judged string
		universe            []string
		accepted            bool
	}{
		{"etf_cta", "KRX_ETF", []string{"--universe=" + asStocks}, false},
		{"etf_cta", "KRX_ETF", []string{"--universe=" + asETFs}, true},
		{"etf_cta", "KRX_KOSPI", []string{"--universe=" + asETFs}, false},
		{"etf_cta", "KRX_KOSPI", []string{"--universe=" + asStocks}, true},
		{"etf_cta", "KRX_KOSPI", []string{"--universe=" + afterAMove}, true},
		{"tender", "KRX_ETF", nil, false},
		{"tender", "KRX_KOSPI", nil, true},
		{"tender", "KRX_KOSDAQ", nil, true},
	} {
		judged := provenRunOf(t, tc.strategyKey)
		judged.barMarket = tc.judged
		ok, logs := liveReceiptGateResult(t, append(judged.liveGateArgs(t), tc.universe...)...)
		if ok != tc.accepted || (!tc.accepted && !strings.Contains(logs, "bar_symbols")) {
			t.Errorf("%s judged on %s bars, live with %v: accepted=%v, want %v, logs=%s", tc.strategyKey, tc.judged, tc.universe, ok, tc.accepted, logs)
		}
	}
}

func TestLiveRefusesAReceiptJudgedUnderOtherTermsThanItWillRunWith(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*provenRun)
		field  string
	}{
		"other parameters": {func(r *provenRun) { r.params = "&{never:trades}" }, "strategy_params"},
		"US costs": {func(r *provenRun) {
			r.barMarket, r.config.Costs = "US", defaultCostScheduleForMarket(instrument.MarketUS)
		}, "cost_market"},
		"cheaper slippage": {func(r *provenRun) { r.config.Costs.SlippageBps = fixed.NewBps(9) }, "slippage_bps"},
		"no idle interest": {func(r *provenRun) { r.config.IdleCashRateBps = fixed.NewBps(0) }, "idle_cash_rate_bps"},
		"other idle rate":  {func(r *provenRun) { r.config.IdleCashRateBps = fixed.NewBps(301) }, "idle_cash_rate_bps"},
	} {
		for strategyKey, universe := range map[string][]string{"etf_cta": {"--universe=" + judgedTenderFixtureUniverse}, "tender": nil} {
			t.Run(name+" "+strategyKey, func(t *testing.T) {
				judged := provenRunOf(t, strategyKey)
				tc.change(&judged)
				if ok, logs := liveReceiptGateResult(t, append(judged.liveGateArgs(t), universe...)...); ok || !strings.Contains(logs, tc.field) {
					t.Errorf("live must refuse the receipt naming %s, accepted=%v logs=%s", tc.field, ok, logs)
				}
			})
		}
	}
}

func TestLiveNeedsNoUniverseForAReceiptOfAFilingStrategy(t *testing.T) {
	if ok, logs := liveReceiptGateResult(t, provenRunOf(t, "tender").liveGateArgs(t)...); !ok {
		t.Fatalf("a strategy that picks its symbols from filings must not be held to a bar universe: %s", logs)
	}
}

func TestLiveIdleRateIsTheCourtDefault(t *testing.T) {
	t.Parallel()
	cf, err := parseCourtFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cf.idleRateBps != execution.LiveIdleCashRateBps {
		t.Fatalf("court judges at %d bps by default but live requires %d", cf.idleRateBps, execution.LiveIdleCashRateBps)
	}
}

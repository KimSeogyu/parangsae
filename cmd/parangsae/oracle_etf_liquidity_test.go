package main

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const monthlyETFOracleHoldout = "2024-03-04"

type oracleFixture struct {
	fac     forward.FactIteratorFactory
	path    string
	recs    []wp11OracleRecord
	holdout timeline.Date
}

func thinMonthlyETFFixture(t *testing.T, symbols []string) oracleFixture {
	t.Helper()
	cal := wp9KRXCal()
	sp := wp11SynthSpec{seed: 20220601, minVol: 40, maxVol: 4_000, noiseBps: 180, driftBps: 3}
	last := wp11MustOracleDate(t, "2024-03-08")
	for d := wp11MustOracleDate(t, "2022-06-02"); d.key() <= last.key(); d = d.addDays(1) {
		if cal.IsTradingDay(d.timeline()) {
			sp.sessions = append(sp.sessions, d)
		}
	}
	for i, code := range symbols {
		sp.symbols = append(sp.symbols, wp11SynthSymbol{code: code, market: "KRX_ETF", basePx: []int64{1_900, 10_000, 34_000, 52_000}[i%4]})
		if i%3 == 0 {
			sp.actions = append(sp.actions, wp11SynthCorpAction{symbol: code, date: "2023-10-31", kind: "CASH_DIVIDEND"})
		}
	}
	fac, path, recs := wp11SynthFactoryAndRecords(t, sp, spec.AssetKRXEquity)
	return oracleFixture{fac: fac, path: path, recs: recs, holdout: wp9Date(monthlyETFOracleHoldout)}
}

func (f oracleFixture) run(t *testing.T, c wp11OracleCase, mutate func(*wp11OracleParams)) wp11OracleOutcome {
	t.Helper()
	return wp11RunOracleCase(t, f.fac, f.path, f.recs, f.holdout, c, mutate)
}

func defaultCapOracleVariants(name string, factory func() runtime.Strategy, liquidity spec.LiquidityPolicy) []wp11OracleCase {
	policy := map[spec.LiquidityPolicy]string{spec.LiquidityVolumeCap: "volume_cap", spec.LiquidityETFLP: "etf_lp"}[liquidity]
	base := wp11OracleCase{name: name + "_" + policy + "_cap1000bps", factory: factory, delay: 1, partBps: 1000, liquidity: liquidity}
	delayed, costly := base, base
	delayed.name, delayed.delay = base.name+"_delay2", 2
	costly.name, costly.cost2x = base.name+"_cost2x", true
	return []wp11OracleCase{base, delayed, costly}
}

func assertLiquidityPolicyBinds(t *testing.T, c wp11OracleCase, out wp11OracleOutcome) {
	t.Helper()
	if c.liquidity != spec.LiquidityETFLP {
		wp11AssertCapBinds(t, c.name, c.partBps, out)
		return
	}
	if out.maxProviderFillToBarBps <= c.partBps {
		t.Errorf("%s: no ETF fill took more than %d bps of its bar's volume (largest %d bps)", c.name, c.partBps, out.maxProviderFillToBarBps)
	}
}

func TestEngineMatchesOracleForMonthlyETFStrategies(t *testing.T) {
	t.Parallel()
	fixtures := map[string]oracleFixture{}
	for _, strategy := range w2etfCases() {
		pool := strategy.assets[0]
		if _, built := fixtures[pool]; !built {
			fixtures[pool] = thinMonthlyETFFixture(t, strategy.streamSymbols())
		}
		factory := wp11StrategyFactoryForTest(t, strategy.key)
		cases := append(defaultCapOracleVariants(strategy.key, factory, spec.LiquidityVolumeCap), defaultCapOracleVariants(strategy.key, factory, spec.LiquidityETFLP)...)
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				out := fixtures[pool].run(t, c, nil)
				wp11ReportOracleDiffs(t, c.name, out)
				if out.fills == 0 {
					t.Fatalf("%s: nothing was compared: fills=0", c.name)
				}
				wp11AssertFillsWithinParticipationCap(t, c.name, c.partBps, out)
				assertLiquidityPolicyBinds(t, c, out)
				t.Logf("%s: fills=%d provider_fill_to_bar_bps=%d cancels=%v", c.name, out.fills, out.maxProviderFillToBarBps, out.cancelReasons)
			})
		}
	}
}

func TestOracleSeparatesTheETFLiquidityPolicies(t *testing.T) {
	t.Parallel()
	fixture := thinMonthlyETFFixture(t, append(append([]string(nil), w2etfMultiAsset...), w2etfCash))
	factory := wp11StrategyFactoryForTest(t, "etf_equal_weight")
	for _, liquidity := range []spec.LiquidityPolicy{spec.LiquidityVolumeCap, spec.LiquidityETFLP} {
		c := defaultCapOracleVariants("etf_equal_weight", factory, liquidity)[0]
		out := fixture.run(t, c, func(p *wp11OracleParams) { p.etfLiquidityProvider = !p.etfLiquidityProvider })
		if len(out.diffs) == 0 {
			t.Errorf("%s: an oracle with the other liquidity policy still agrees with the engine", c.name)
		}
	}
}

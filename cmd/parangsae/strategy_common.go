package main

import (
	"errors"
	"fmt"

	"parangsae/internal/engine"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

const (
	maxAbsReturnBps        int64 = 1_000_000
	rebalanceReserveBps    int64 = 150
	defaultRebalanceDriftB int64 = 500
	inverseVolScale        int64 = 1_000_000_000
)

var (
	errEventSelectedUniverse = errors.New("cross-sectional strategy refuses an event-selected stream")
	errRegimeSeriesMissing   = errors.New("regime series is missing")
	errRegimeSeriesStale     = errors.New("regime series is stale")
	errRegimeSeriesInvalid   = errors.New("regime series is unusable")
)

type seriesQuery struct {
	series    string
	wantUnit  pit.MetricUnit
	targetExp int8
}

type rebalanceConfig struct {
	targetsBps map[string]int64
	markets    map[string]instrument.Market
	driftBps   int64
	tif        execution.TimeInForce
}

func resolveStrategyFactory(name string) (func() engine.Strategy, error) {
	switch name {
	case "tender":
		return func() engine.Strategy { return &tenderExchangeStrat{minDiscountBps: 100} }, nil
	case "rights":
		return func() engine.Strategy { return &rightsExchangeStrat{} }, nil
	case "etf_cta":
		return func() engine.Strategy { return &etfCTAStrat{shortWin: 5, longWin: 20, volWin: 20, trailBps: 800} }, nil
	case "etf_risk_parity":
		return func() engine.Strategy { return &etfRiskParityStrat{volWin: 20, driftBps: defaultRebalanceDriftB} }, nil
	case "regime_switch":
		return func() engine.Strategy {
			return &regimeSwitchStrat{
				trendWin: 20, volWin: 20, driftBps: defaultRebalanceDriftB,
				vkospiStressX100: 2500, usdkrwStressX100: 145000, kr3yYieldStressBps: 400,
				maxSeriesLagSessions: 1,
			}
		}, nil
	case "residual_mom":
		return func() engine.Strategy { return &residualMomStrat{lookback: 20, skip: 2, topK: 3} }, nil
	case "buyback_cliff":
		return func() engine.Strategy { return &buybackCliffStrat{holdDays: 20} }, nil
	case "dividend_carry":
		return func() engine.Strategy { return &dividendCarryStrat{minYieldBps: 400, entryLeadDays: 10} }, nil
	case "cb_refix":
		return func() engine.Strategy { return &cbRefixStrat{holdDays: 20} }, nil
	case "flow_smart_money":
		return func() engine.Strategy { return &flowSmartMoneyStrat{streakDays: 3, exitSellDays: 2, holdDays: 10} }, nil
	case "nxt_post_disclosure":
		return func() engine.Strategy { return &nxtPostDisclosureStrat{maxGapBps: 600, holdDays: 5} }, nil
	case "long_short_pair":
		return func() engine.Strategy {
			return &longShortPairStrat{lookback: 20, holdDays: 5, locateID: "NSDS-PAIR"}
		}, nil
	case "etf_equal_weight", "etf_risk_parity_v2", "etf_tsmom_12_1", "etf_trend_10m",
		"etf_relative_strength", "etf_sector_mom_12_1", "etf_sector_lowvol", "etf_sector_reversal_1m":
		return monthlyETFFactory(name)
	default:
		return nil, fmt.Errorf("unknown strategy %q", name)
	}
}

func clampedReturnBps(cur, prev fixed.Price) (int64, bool) {
	if cur.Ticks() <= 0 || prev.Ticks() <= 0 {
		return 0, false
	}
	diff, err := fixed.CheckedSub(cur.Ticks(), prev.Ticks())
	if err != nil {
		if cur.Ticks() > prev.Ticks() {
			return maxAbsReturnBps, true
		}
		return -maxAbsReturnBps, true
	}
	bps, err := fixed.MulDivTrunc(diff, fixed.BpsDenom, prev.Ticks())
	if err != nil {
		if diff > 0 {
			return maxAbsReturnBps, true
		}
		return -maxAbsReturnBps, true
	}
	if bps > maxAbsReturnBps {
		return maxAbsReturnBps, true
	}
	if bps < -maxAbsReturnBps {
		return -maxAbsReturnBps, true
	}
	return bps, true
}

func rescaleMetricToExp(val int64, fromExp, targetExp int8) (int64, bool) {
	if fromExp == targetExp {
		return val, true
	}
	if fromExp > targetExp {
		cur := val
		for i := int8(0); i < fromExp-targetExp; i++ {
			next, err := fixed.CheckedMul(cur, 10)
			if err != nil {
				return 0, false
			}
			cur = next
		}
		return cur, true
	}
	cur := val
	for i := int8(0); i < targetExp-fromExp; i++ {
		cur /= 10
	}
	return cur, true
}

func refuseEventSelectedUniverse(ctx *engine.CausalContext) error {
	for _, cf := range ctx.StepFacts() {
		if f := cf.Value(); f.Kind == timeline.FactDisclosure {
			return fmt.Errorf("%w: stream carries a filing for %s, so its bar symbols were assembled around events; build the universe from a preregistered symbol list", errEventSelectedUniverse, f.Symbol)
		}
	}
	return nil
}

func lastCompletedKRXSession(ctx *engine.CausalContext) timeline.Date {
	today := ctx.Date()
	if instrument.IsKRXTradingDay(today) && ctx.DecisionTime().Micros() >= today.KSTMarketCloseMicros() {
		return today
	}
	return instrument.AddKRXTradingDays(today, -1)
}

func latestSeriesScaled(ctx *engine.CausalContext, q seriesQuery, maxLagSessions int) (int64, error) {
	rec, ok := ctx.LatestSeries(q.series, "")
	if !ok {
		return 0, fmt.Errorf("%w: no %s print visible at %s", errRegimeSeriesMissing, q.series, ctx.Date().ISO())
	}
	if rec.Unit != q.wantUnit {
		return 0, fmt.Errorf("%w: %s dated %s has unit %s, want %s", errRegimeSeriesInvalid, q.series, rec.Date.ISO(), rec.Unit, q.wantUnit)
	}
	oldest := instrument.AddKRXTradingDays(lastCompletedKRXSession(ctx), -maxLagSessions)
	if rec.Date.Before(oldest) {
		return 0, fmt.Errorf("%w: %s last dated %s, more than %d KRX session(s) before %s", errRegimeSeriesStale, q.series, rec.Date.ISO(), maxLagSessions, ctx.Date().ISO())
	}
	v, ok := rescaleMetricToExp(rec.Value, rec.ScaleExp, q.targetExp)
	if !ok {
		return 0, fmt.Errorf("%w: %s value %d at scale %d overflows scale %d", errRegimeSeriesInvalid, q.series, rec.Value, rec.ScaleExp, q.targetExp)
	}
	return v, nil
}

func estimateEquityTicks(ctx *engine.CausalContext) int64 {
	if eq, err := ctx.Equity(); err == nil {
		return eq.Ticks()
	}
	return ctx.Cash().Ticks()
}

func updateDisclosureParents(ctx *engine.CausalContext, parents map[string]string) {
	for _, cf := range ctx.StepFacts() {
		f := cf.Value()
		if f.Kind != timeline.FactDisclosure {
			continue
		}
		if dr, ok := f.Payload.(pit.DisclosureRecord); ok && dr.RceptNo != "" && dr.Supersedes != "" {
			parents[dr.RceptNo] = dr.Supersedes
		}
	}
	for _, dr := range ctx.ActiveDisclosures() {
		if dr.RceptNo != "" && dr.Supersedes != "" {
			parents[dr.RceptNo] = dr.Supersedes
		}
	}
}

func disclosureLineageRoot(rceptNo string, parents map[string]string) string {
	cur := rceptNo
	for hops := 0; hops <= len(parents); hops++ {
		p := parents[cur]
		if p == "" {
			return cur
		}
		cur = p
	}
	return cur
}

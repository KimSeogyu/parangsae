package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const liveAdapterWarmupSessions = 60

type liveUniverseMember struct {
	symbol string
	market instrument.Market
}

type liveBarProvider interface {
	FetchDailyDualOHLCV(ctx context.Context, req kis.DualOHLCVRequest) ([]kis.DualDailyBar, error)
}

type liveAdapterConfig struct {
	factory  func() engine.Strategy
	universe []liveUniverseMember
	bars     liveBarProvider
}

type liveAdapterWindow struct {
	from        timeline.Date
	to          timeline.Date
	totalReturn bool
}

type liveSymbolHistory struct {
	bars    []pit.MarketBar
	actions map[timeline.Date][]timeline.Fact
}

type liveAdapterFetch struct {
	window  liveAdapterWindow
	history map[string]liveSymbolHistory
}

type liveAdapterDay struct {
	bars    []pit.MarketBar
	actions []timeline.Fact
}

type liveAdapterOrder struct {
	symbol     string
	market     instrument.Market
	side       ledger.Side
	tif        execution.TimeInForce
	qty        fixed.Qty
	expected   fixed.Price
	reduceOnly bool
}

type liveAdapterPathState struct {
	peaks        map[string]fixed.Price
	stoppedPeaks map[string]fixed.Price
	plan         monthlyETFPlan
}

type liveAdapterState struct {
	strategy       string
	decidedThrough timeline.Date
	path           liveAdapterPathState
	book           []liveAdapterOrder
}

func resolveLiveAdapterStrategy(raw string) (string, func() engine.Strategy, error) {
	key := strings.TrimSpace(raw)
	switch key {
	case "etf_cta", "etf_risk_parity", "residual_mom",
		"etf_equal_weight", "etf_risk_parity_v2", "etf_tsmom_12_1", "etf_trend_10m",
		"etf_relative_strength", "etf_sector_mom_12_1", "etf_sector_lowvol", "etf_sector_reversal_1m":
		factory, err := resolveStrategyFactory(key)
		if err != nil {
			return "", nil, err
		}
		probe := factory()
		if _, err := exportLiveAdapterPathState(probe); err != nil {
			return "", nil, err
		}
		return probe.Name(), factory, nil
	case "long_short_pair", "nxt_post_disclosure", "flow_smart_money":
		return "", nil, fmt.Errorf("live --strategy %q is on hold and cannot run live or paper", raw)
	case "regime_switch":
		return "", nil, fmt.Errorf("live --strategy %q needs VKOSPI, USDKRW and KR_3Y_YIELD series that the live runner does not feed", raw)
	case "buyback_cliff", "dividend_carry", "cb_refix":
		return "", nil, fmt.Errorf("live --strategy %q needs an OpenDART disclosure-fact feed and a restart model for its exit schedule and seen filings, which the live adapter does not provide", raw)
	default:
		return "", nil, fmt.Errorf("unknown or unsupported live --strategy %q", raw)
	}
}

func parseLiveUniverseEntry(entry string) (liveUniverseMember, error) {
	sym, mktStr, ok := strings.Cut(entry, ":")
	if !ok {
		return liveUniverseMember{}, fmt.Errorf("--universe entry %q must be SYMBOL:MARKET", entry)
	}
	if err := opendart.ValidateKRXSymbol(sym); err != nil {
		return liveUniverseMember{}, fmt.Errorf("--universe entry %q: %w", entry, err)
	}
	mkt, err := ParseMarket(mktStr)
	if err != nil {
		return liveUniverseMember{}, fmt.Errorf("--universe entry %q: %w", entry, err)
	}
	if !instrument.IsKRXExchangeMarket(mkt) {
		return liveUniverseMember{}, fmt.Errorf("--universe entry %q: live KIS trades only KRX_KOSPI, KRX_KOSDAQ and KRX_ETF", entry)
	}
	return liveUniverseMember{symbol: sym, market: mkt}, nil
}

func parseLiveUniverse(raw string) ([]liveUniverseMember, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("--universe is required for bar strategies (SYMBOL:MARKET list)")
	}
	seen := make(map[string]bool)
	var out []liveUniverseMember
	for _, part := range strings.Split(raw, ",") {
		m, err := parseLiveUniverseEntry(strings.TrimSpace(part))
		if err != nil {
			return nil, err
		}
		if seen[m.symbol] {
			return nil, fmt.Errorf("--universe lists %s twice", m.symbol)
		}
		seen[m.symbol] = true
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].symbol < out[j].symbol })
	return out, nil
}

func liveLatestCompletedSession(now time.Time) timeline.Date {
	us := timeline.UtcMicros(now.UTC().UnixMicro())
	today := timeline.DateFromKSTMicros(us)
	finalAt := today.KSTMarketCloseMicros() + timeline.UtcMicros(kis.DailyRowFinalAfterClose.Microseconds())
	if instrument.IsKRXTradingDay(today) && us >= finalAt {
		return today
	}
	return instrument.PrevOrSameKRXTradingDay(today.AddDays(-1))
}

func cloneLivePriceMap(in map[string]fixed.Price) map[string]fixed.Price {
	out := make(map[string]fixed.Price, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func exportLiveAdapterPathState(strat engine.Strategy) (liveAdapterPathState, error) {
	switch s := strat.(type) {
	case *etfCTAStrat:
		return liveAdapterPathState{peaks: cloneLivePriceMap(s.peaks), stoppedPeaks: cloneLivePriceMap(s.stoppedPeak)}, nil
	case *etfRiskParityStrat, *residualMomStrat:
		return liveAdapterPathState{}, nil
	case *monthlyETFStrat:
		return liveAdapterPathState{plan: s.plan.clone()}, nil
	default:
		return liveAdapterPathState{}, fmt.Errorf("live adapter: strategy %s has no restart model", strat.Name())
	}
}

func importLiveAdapterPathState(strat engine.Strategy, st liveAdapterPathState) error {
	hasStops, hasPlan := len(st.peaks) > 0 || len(st.stoppedPeaks) > 0, !st.plan.decidedOn.IsZero()
	switch s := strat.(type) {
	case *etfCTAStrat:
		if hasPlan {
			return fmt.Errorf("live adapter: %s keeps no monthly plan but the snapshot holds one", s.Name())
		}
		if s.hist == nil {
			return fmt.Errorf("live adapter: %s path state needs a replayed bar history first", s.Name())
		}
		s.peaks = cloneLivePriceMap(st.peaks)
		s.stoppedPeak = cloneLivePriceMap(st.stoppedPeaks)
		return nil
	case *etfRiskParityStrat, *residualMomStrat:
		if hasStops || hasPlan {
			return fmt.Errorf("live adapter: %s carries no path state but the snapshot holds some", strat.Name())
		}
		return nil
	case *monthlyETFStrat:
		if hasStops {
			return fmt.Errorf("live adapter: %s keeps no trailing stops but the snapshot holds some", s.Name())
		}
		return s.restorePlan(st.plan)
	default:
		return fmt.Errorf("live adapter: strategy %s has no restart model", strat.Name())
	}
}

func liveAdapterDayFacts(day timeline.Date, data liveAdapterDay, seq *uint64) []timeline.Fact {
	facts := make([]timeline.Fact, 0, len(data.actions)+len(data.bars))
	for _, f := range data.actions {
		*seq++
		f.Seq = *seq
		facts = append(facts, f)
	}
	sorted := append([]pit.MarketBar(nil), data.bars...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Symbol < sorted[j].Symbol })
	closeUs := day.KSTMarketCloseMicros()
	ts := timeline.Timestamps{Event: timeline.NewEventTs(closeUs), Available: timeline.NewAvailableTs(closeUs), Received: timeline.NewReceivedTs(closeUs)}
	for _, b := range sorted {
		*seq++
		facts = append(facts, timeline.Fact{TS: ts, Seq: *seq, Symbol: b.Symbol, Kind: timeline.FactBar, Payload: b})
	}
	return facts
}

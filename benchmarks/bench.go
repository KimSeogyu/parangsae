// Package benchmarks provides reproducible throughput, L2 matching, and causality benchmark helpers.
package benchmarks

import (
	"time"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/timeline"
)

const (
	defaultBenchSymbols = 4
	defaultBenchSteps   = 252
)

// BenchmarkConfig configures synthetic multi-symbol throughput and causality benchmarks.
type BenchmarkConfig struct {
	// Symbols is the number of synthetic instruments in the stream.
	Symbols int

	// Steps is the number of causal decision timestamps in the stream.
	Steps int

	// Market specifies the venue and cost schedule rules.
	Market instrument.Market

	// InitialCashTicks sets starting cash in 10^8 ticks (defaults to 100,000,000 units).
	InitialCashTicks int64
}

// BenchSummary captures execution throughput, fills, and conservation verification status.
type BenchSummary struct {
	// Symbols is the number of instruments evaluated.
	Symbols int

	// Steps is the number of causal steps processed.
	Steps int

	// Fills is the total executed fill count.
	Fills int

	// RejectedOrders is the total rejected order count.
	RejectedOrders int

	// FinalEquityTicks is ending mark-to-market equity in 10^8 fixed-point ticks.
	FinalEquityTicks int64

	// ElapsedNs is wall-clock duration in nanoseconds.
	ElapsedNs int64

	// ThroughputPerSec is processed facts per second.
	ThroughputPerSec float64

	// ConservationOK reports whether 0-tick ledger conservation held throughout.
	ConservationOK bool

	// VerdictStatus reports the court status when court evaluation was run.
	VerdictStatus court.Status
}

func normalizeConfig(cfg BenchmarkConfig) (BenchmarkConfig, error) {
	if cfg.Symbols <= 0 {
		cfg.Symbols = defaultBenchSymbols
	}
	if cfg.Steps <= 0 {
		cfg.Steps = defaultBenchSteps
	}
	if cfg.Market == 0 {
		cfg.Market = instrument.MarketUS
	}
	if cfg.InitialCashTicks <= 0 {
		cash, err := fixed.CashFromInt(100_000_000)
		if err != nil {
			return BenchmarkConfig{}, err
		}
		cfg.InitialCashTicks = cash.Ticks()
	}
	return cfg, nil
}

// BuildEngineConfig constructs an engine.Config from cfg.
func BuildEngineConfig(cfg BenchmarkConfig) (engine.Config, error) {
	norm, err := normalizeConfig(cfg)
	if err != nil {
		return engine.Config{}, err
	}
	ec := engine.DefaultConfig(norm.Market)
	ec.InitialCash = fixed.NewCash(norm.InitialCashTicks)
	ec.HoldoutStart = timeline.MakeDate(2030, time.January, 1)
	return ec, nil
}

// RunThroughputBench executes a deterministic multi-symbol bar throughput run.
func RunThroughputBench(cfg BenchmarkConfig) (BenchSummary, error) {
	norm, err := normalizeConfig(cfg)
	if err != nil {
		return BenchSummary{}, err
	}
	stream, err := BuildBarStream(norm.Symbols, norm.Steps, norm.Market)
	if err != nil {
		return BenchSummary{}, err
	}
	ec, err := BuildEngineConfig(norm)
	if err != nil {
		return BenchSummary{}, err
	}
	start := time.Now()
	res, err := engine.Run(stream, NewRebalanceStrategy(), ec)
	elapsed := time.Since(start)
	if err != nil {
		return BenchSummary{}, err
	}
	return buildSummary(norm.Symbols, stream.Len(), res, elapsed)
}

// RunL2ThroughputBench executes a deterministic L2 book-walking throughput run.
func RunL2ThroughputBench(steps int, market instrument.Market) (BenchSummary, error) {
	if market == 0 {
		market = instrument.MarketUS
	}
	stream, err := BuildL2Stream(steps, market)
	if err != nil {
		return BenchSummary{}, err
	}
	ec, err := BuildEngineConfig(BenchmarkConfig{Symbols: 1, Steps: steps, Market: market})
	if err != nil {
		return BenchSummary{}, err
	}
	start := time.Now()
	res, err := engine.Run(stream, NewL2BookStrategy(), ec)
	elapsed := time.Since(start)
	if err != nil {
		return BenchSummary{}, err
	}
	return buildSummary(1, stream.Len(), res, elapsed)
}

func buildSummary(symbols, facts int, res *engine.Result, elapsed time.Duration) (BenchSummary, error) {
	finalEq, err := res.FinalEquity()
	if err != nil {
		return BenchSummary{}, err
	}
	ns := max(elapsed.Nanoseconds(), 1)
	tps := float64(facts) / (float64(ns) / 1e9)
	return BenchSummary{
		Symbols:          symbols,
		Steps:            facts,
		Fills:            len(res.Fills()),
		RejectedOrders:   len(res.RejectedOrders()),
		FinalEquityTicks: finalEq.Ticks(),
		ElapsedNs:        ns,
		ThroughputPerSec: tps,
		ConservationOK:   res.ConservationErr() == nil,
	}, nil
}

// RunCausalityBench executes concurrent P1 prefix-invariance verification via court.Judge.
func RunCausalityBench(cfg BenchmarkConfig) (BenchSummary, error) {
	norm, err := normalizeConfig(cfg)
	if err != nil {
		return BenchSummary{}, err
	}
	stream, err := BuildBarStream(norm.Symbols, norm.Steps, norm.Market)
	if err != nil {
		return BenchSummary{}, err
	}
	ec, err := BuildEngineConfig(norm)
	if err != nil {
		return BenchSummary{}, err
	}
	start := time.Now()
	v, err := court.Judge(court.Request{
		HypothesisID:    "bench_causality_p1",
		Stream:          stream,
		StrategyFactory: NewRebalanceStrategy,
		Config:          ec,
		Track:           court.TrackBetaAudit,
	})
	elapsed := time.Since(start)
	if err != nil {
		return BenchSummary{}, err
	}
	ns := max(elapsed.Nanoseconds(), 1)
	tps := float64(stream.Len()) / (float64(ns) / 1e9)
	return BenchSummary{
		Symbols:          norm.Symbols,
		Steps:            stream.Len(),
		FinalEquityTicks: v.FinalEquityTicks,
		ElapsedNs:        ns,
		ThroughputPerSec: tps,
		ConservationOK:   v.Propositions[0].Passed && v.Propositions[1].Passed,
		VerdictStatus:    v.Status,
	}, nil
}

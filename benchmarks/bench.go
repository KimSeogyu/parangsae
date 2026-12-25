package benchmarks

import (
	"context"
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type rebalanceBenchStrategy struct {
	realm   spec.Realm
	ids     []spec.InstrumentID
	everyN  int
	step    int
	lastDay int
}

// NewRebalanceBenchStrategy returns a deterministic periodic equal-weight KRX ETF strategy.
func NewRebalanceBenchStrategy(realm spec.Realm, ids []spec.InstrumentID, everyN int) runtime.Strategy {
	return &rebalanceBenchStrategy{realm: realm, ids: ids, everyN: max(1, everyN)}
}

func (*rebalanceBenchStrategy) CanonicalSpec() string { return "bench_rebalance" }
func (*rebalanceBenchStrategy) Ready() bool           { return true }
func (*rebalanceBenchStrategy) Snapshot() ([]byte, error) {
	return nil, nil
}
func (*rebalanceBenchStrategy) Restore([]byte) error { return nil }
func (s *rebalanceBenchStrategy) OnFact(ev timeline.Causal[timeline.Fact], _ runtime.PortfolioView) error {
	if ev.Value().Kind == timeline.FactBar {
		s.step++
	}
	return nil
}
func (s *rebalanceBenchStrategy) OnWarmupFact(ev timeline.Causal[timeline.Fact], v runtime.PortfolioView) error {
	return s.OnFact(ev, v)
}

func (s *rebalanceBenchStrategy) OnDecision(_ int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	if s.step == 0 || s.step == s.lastDay || (s.step/max(1, len(s.ids)))%s.everyN != 0 {
		return nil, nil
	}
	s.lastDay = s.step
	var sells, buys []runtime.Intent
	for i, id := range s.ids {
		pos := view.Position(s.realm, id).NetQty
		want := fixed.Int128FromRaw(10 * fixed.Scale)
		if (s.step/len(s.ids)+i)%2 == 0 {
			want = fixed.Int128FromRaw(20 * fixed.Scale)
		}
		if pos.Cmp(want) > 0 {
			q, _ := pos.Sub(want)
			sells = append(sells, runtime.Intent{
				Action: runtime.IntentSubmit, Realm: s.realm, InstrumentID: id,
				Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: q,
			})
		} else if pos.Cmp(want) < 0 {
			q, _ := want.Sub(pos)
			buys = append(buys, runtime.Intent{
				Action: runtime.IntentSubmit, Realm: s.realm, InstrumentID: id,
				Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: q,
			})
		}
	}
	return append(sells, buys...), nil
}

type l2BookBenchStrategy struct {
	realm  spec.Realm
	id     spec.InstrumentID
	everyN int
	step   int
}

// NewL2BookStrategy returns a deterministic L2 market-order execution strategy.
func NewL2BookStrategy(realm spec.Realm, id spec.InstrumentID, everyN int) runtime.Strategy {
	return &l2BookBenchStrategy{realm: realm, id: id, everyN: max(1, everyN)}
}

func (*l2BookBenchStrategy) CanonicalSpec() string { return "bench_l2_book" }
func (*l2BookBenchStrategy) Ready() bool           { return true }
func (*l2BookBenchStrategy) Snapshot() ([]byte, error) {
	return nil, nil
}
func (*l2BookBenchStrategy) Restore([]byte) error { return nil }
func (*l2BookBenchStrategy) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (*l2BookBenchStrategy) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}

func (s *l2BookBenchStrategy) OnDecision(_ int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	s.step++
	if s.step%s.everyN != 0 {
		return nil, nil
	}
	pos := view.Position(s.realm, s.id).NetQty
	side, qty := spec.SideBuy, fixed.Int128FromRaw(2*fixed.Scale)
	if pos.Sign() > 0 {
		side, qty = spec.SideSell, pos
	}
	return []runtime.Intent{{
		Action: runtime.IntentSubmit, Realm: s.realm, InstrumentID: s.id,
		Side: side, OrderType: spec.OrderMarket, TIF: spec.TIFIOC, Qty: qty,
	}}, nil
}

// RunBarThroughputBench executes a simulated multi-symbol daily bar backtest and returns throughput metrics.
func RunBarThroughputBench(cfg BenchmarkConfig) (BenchSummary, error) {
	u, err := NewBenchRegistry(cfg.Symbols)
	if err != nil {
		return BenchSummary{}, err
	}
	facts, meta, err := BuildBarStream(cfg, u.Interner, u.IDs)
	if err != nil {
		return BenchSummary{}, err
	}
	return runRuntimeBench(runtimeBenchReq{cfg, u.Registry, meta, facts, func(r spec.Realm) runtime.Strategy {
		return NewRebalanceBenchStrategy(r, u.IDs, 5)
	}})
}

// RunL2ThroughputBench executes an L2 book snapshot and delta matching benchmark.
func RunL2ThroughputBench(cfg BenchmarkConfig) (BenchSummary, error) {
	u, err := NewBenchRegistry(max(1, cfg.Symbols))
	if err != nil {
		return BenchSummary{}, err
	}
	facts, meta, err := BuildL2Stream(cfg, u.Interner, u.IDs)
	if err != nil {
		return BenchSummary{}, err
	}
	return runRuntimeBench(runtimeBenchReq{cfg, u.Registry, meta, facts, func(r spec.Realm) runtime.Strategy {
		return NewL2BookStrategy(r, u.IDs[0], 5)
	}})
}

// RunCausalityBench evaluates P1-P4 causality invariants using Court v2 over an in-memory bar stream.
func RunCausalityBench(cfg BenchmarkConfig) (BenchSummary, error) {
	u, err := NewBenchRegistry(cfg.Symbols)
	if err != nil {
		return BenchSummary{}, err
	}
	facts, meta, err := BuildBarStream(cfg, u.Interner, u.IDs)
	if err != nil {
		return BenchSummary{}, err
	}
	fac := forward.NewMemoryFactIteratorFactory(facts, meta)
	defer func() { _ = fac.Close() }()
	realm, initCap := benchRealmAndCapital(cfg.InitialCapital)
	t0 := time.Now()
	verdict, err := court.Judge(context.Background(), court.TrialRequest{
		Track: court.TrackBetaAudit, HypothesisID: "bench_p1", StrategyID: "bench_rebalance",
		StrategyFactory: func() runtime.Strategy { return NewRebalanceBenchStrategy(realm, u.IDs, 5) },
		Registry:        u.Registry, FactFactory: fac, DevManifestPath: "memory://dev",
		AssetClass: spec.AssetKRXEquity, DefaultRealm: realm, InitialCapital: initCap,
		ReportingCurrency: spec.AssetKRW, EvalReturnInterval: spec.ReturnInterval1D,
		LiquidityPolicy: spec.LiquidityETFLP, MaxParticipationBps: fixed.MustBps(1000),
		BenchmarkID: u.IDs[0],
	})
	if err != nil {
		return BenchSummary{}, err
	}
	elapsed := time.Since(t0)
	return BenchSummary{
		Facts: len(facts), Fills: verdict.Metrics.FillCount, Trades: verdict.Metrics.TradeCount,
		ConservationOK: verdict.Status == court.StatusAuditPass, Elapsed: elapsed,
		FactsPerSec: float64(len(facts)) / elapsed.Seconds(), VerdictStatus: verdict.Status,
	}, nil
}

type runtimeBenchReq struct {
	cfg   BenchmarkConfig
	reg   *spec.Registry
	meta  forward.ManifestMeta
	facts []timeline.Fact
	mk    func(spec.Realm) runtime.Strategy
}

func runRuntimeBench(r runtimeBenchReq) (BenchSummary, error) {
	fac := forward.NewMemoryFactIteratorFactory(r.facts, r.meta)
	defer func() { _ = fac.Close() }()
	it, _, err := fac.Open("memory://dev", forward.RangeFilter{})
	if err != nil {
		return BenchSummary{}, err
	}
	realm, initCap := benchRealmAndCapital(r.cfg.InitialCapital)
	runCfg := runtime.RunConfig{
		Mode: runtime.RunModeSimulatedBacktest, Registry: r.reg, Interner: r.meta.Interner,
		DefaultRealm: realm, DefaultSleeveID: "default", InitialCapital: initCap,
		ReportingCurrency: spec.AssetKRW, BarInterval: r.meta.BarInterval, EvalReturnInterval: spec.ReturnInterval1D,
		FillDelayBars: 1, CostStressMultiplier: 1, LiquidityPolicy: spec.LiquidityETFLP,
		MaxParticipationBps: fixed.MustBps(1000),
	}
	t0 := time.Now()
	res, err := runtime.Run(context.Background(), runCfg, it, r.mk(realm))
	if err != nil {
		return BenchSummary{}, err
	}
	elapsed := time.Since(t0)
	if !res.ConservationOK {
		return BenchSummary{}, fmt.Errorf("conservation violation: %s", res.ConservationErr)
	}
	return BenchSummary{
		Facts: len(r.facts), Fills: res.FillCount, Trades: res.TradeCount, Rejected: res.RejectedCount,
		ConservationOK: res.ConservationOK, Elapsed: elapsed, FactsPerSec: float64(len(r.facts)) / elapsed.Seconds(),
	}, nil
}

func benchRealmAndCapital(capKRW int64) (spec.Realm, map[spec.Realm]map[spec.AssetID]fixed.Int128) {
	if capKRW <= 0 {
		capKRW = 100_000_000
	}
	realm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDKRX, AccountID: "bench"}
	amt, err := fixed.Int128FromInt(capKRW)
	if err != nil {
		amt, _ = fixed.Int128FromInt(100_000_000)
	}
	return realm, map[spec.Realm]map[spec.AssetID]fixed.Int128{realm: {spec.AssetKRW: amt}}
}

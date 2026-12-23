package benchmarks_test

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/benchmarks"
	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	intfixed "github.com/KimSeogyu/parangsae/internal/fixed"
	intledger "github.com/KimSeogyu/parangsae/internal/ledger"
	inttimeline "github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBenchmarkHelpersConservationAndFills(t *testing.T) {
	barSum, err := benchmarks.RunThroughputBench(benchmarks.BenchmarkConfig{
		Symbols: 4,
		Steps:   60,
		Market:  instrument.MarketUS,
	})
	if err != nil {
		t.Fatalf("RunThroughputBench: %v", err)
	}
	if !barSum.ConservationOK {
		t.Fatalf("RunThroughputBench failed conservation")
	}
	if barSum.Fills == 0 {
		t.Fatalf("expected non-zero fills in bar throughput benchmark")
	}
	if barSum.FinalEquityTicks <= 0 {
		t.Fatalf("expected positive final equity, got %d", barSum.FinalEquityTicks)
	}

	l2Sum, err := benchmarks.RunL2ThroughputBench(20, instrument.MarketUS)
	if err != nil {
		t.Fatalf("RunL2ThroughputBench: %v", err)
	}
	if !l2Sum.ConservationOK {
		t.Fatalf("RunL2ThroughputBench failed conservation")
	}
	if l2Sum.Fills == 0 {
		t.Fatalf("expected non-zero fills in L2 benchmark")
	}
	if l2Sum.RejectedOrders != 0 {
		t.Fatalf("expected 0 rejected orders in L2 benchmark, got %d", l2Sum.RejectedOrders)
	}

	p1Sum, err := benchmarks.RunCausalityBench(benchmarks.BenchmarkConfig{
		Symbols: 2,
		Steps:   30,
		Market:  instrument.MarketUS,
	})
	if err != nil {
		t.Fatalf("RunCausalityBench: %v", err)
	}
	if !p1Sum.ConservationOK {
		t.Fatalf("RunCausalityBench P1/P2 failed")
	}
	if p1Sum.VerdictStatus != court.StatusAuditPass {
		t.Fatalf("expected AUDIT_PASS, got %s", p1Sum.VerdictStatus)
	}
}

func BenchmarkEngineBars(b *testing.B) {
	cfg := benchmarks.BenchmarkConfig{Symbols: 4, Steps: 252, Market: instrument.MarketUS}
	stream, err := benchmarks.BuildBarStream(cfg.Symbols, cfg.Steps, cfg.Market)
	if err != nil {
		b.Fatal(err)
	}
	ec, err := benchmarks.BuildEngineConfig(cfg)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, runErr := engine.Run(stream, benchmarks.NewRebalanceStrategy(), ec)
		if runErr != nil {
			b.Fatal(runErr)
		}
		if res.ConservationErr() != nil {
			b.Fatal(res.ConservationErr())
		}
	}
	b.StopTimer()
	if secs := b.Elapsed().Seconds(); secs > 0 {
		b.ReportMetric(float64(stream.Len()*b.N)/secs, "bars/sec")
	}
}

func BenchmarkEngineL2Ticks(b *testing.B) {
	const steps = 200
	stream, err := benchmarks.BuildL2Stream(steps, instrument.MarketUS)
	if err != nil {
		b.Fatal(err)
	}
	ec, err := benchmarks.BuildEngineConfig(benchmarks.BenchmarkConfig{Symbols: 1, Steps: steps, Market: instrument.MarketUS})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, runErr := engine.Run(stream, benchmarks.NewL2BookStrategy(), ec)
		if runErr != nil {
			b.Fatal(runErr)
		}
		if res.ConservationErr() != nil {
			b.Fatal(res.ConservationErr())
		}
	}
	b.StopTimer()
	if secs := b.Elapsed().Seconds(); secs > 0 {
		b.ReportMetric(float64(stream.Len()*b.N)/secs, "ticks/sec")
	}
}

func BenchmarkLedgerVerifyConservation(b *testing.B) {
	singleRes, err := buildSampleEngineResult()
	if err != nil {
		b.Fatal(err)
	}
	raw := singleRes.InternalResult()
	check := intledger.NewConservationCheck()
	b.Run("SingleCurrency", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if err := check.Verify(raw.FinalLedger, raw.Marks); err != nil {
				b.Fatal(err)
			}
		}
	})

	multiLed, marks, fxRates, err := buildMultiCurrencyLedger()
	if err != nil {
		b.Fatal(err)
	}
	b.Run("MultiCurrency", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if err := multiLed.VerifyMultiConservation(marks, fxRates); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkCourtCausalityP1(b *testing.B) {
	cfg := benchmarks.BenchmarkConfig{Symbols: 2, Steps: 40, Market: instrument.MarketUS}
	stream, err := benchmarks.BuildBarStream(cfg.Symbols, cfg.Steps, cfg.Market)
	if err != nil {
		b.Fatal(err)
	}
	ec, err := benchmarks.BuildEngineConfig(cfg)
	if err != nil {
		b.Fatal(err)
	}
	req := court.Request{
		HypothesisID:    "bench_p1_concurrent",
		Stream:          stream,
		StrategyFactory: benchmarks.NewRebalanceStrategy,
		Config:          ec,
		Track:           court.TrackBetaAudit,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		v, judgeErr := court.Judge(req)
		if judgeErr != nil {
			b.Fatal(judgeErr)
		}
		if !v.Propositions[0].Passed {
			b.Fatalf("P1 failed: %s", v.Propositions[0].Counterexample)
		}
	}
}

func buildSampleEngineResult() (*engine.Result, error) {
	cfg := benchmarks.BenchmarkConfig{Symbols: 4, Steps: 40, Market: instrument.MarketUS}
	stream, err := benchmarks.BuildBarStream(cfg.Symbols, cfg.Steps, cfg.Market)
	if err != nil {
		return nil, err
	}
	ec, err := benchmarks.BuildEngineConfig(cfg)
	if err != nil {
		return nil, err
	}
	return engine.Run(stream, benchmarks.NewRebalanceStrategy(), ec)
}

func buildMultiCurrencyLedger() (*intledger.Ledger, map[string]intfixed.Price, map[intledger.Currency]intfixed.Price, error) {
	initUSD, err := intfixed.CashFromInt(100_000)
	if err != nil {
		return nil, nil, nil, err
	}
	led, err := intledger.NewWithCurrency(initUSD, intledger.CurrencyUSD, intledger.AccountingFIFO)
	if err != nil {
		return nil, nil, nil, err
	}
	usdtDep, err := intfixed.CashFromInt(50_000)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := led.DepositCurrency(intledger.CurrencyUSDT, usdtDep); err != nil {
		return nil, nil, nil, err
	}
	if err := led.RegisterContract(intledger.ContractSpec{
		Symbol:               "BTCUSDT",
		QuoteCurrency:        intledger.CurrencyUSDT,
		Multiplier:           intfixed.NewRatio(intfixed.Scale),
		InitialMarginBps:     intfixed.NewBps(1000),
		MaintenanceMarginBps: intfixed.NewBps(500),
		IsPerpetual:          true,
	}); err != nil {
		return nil, nil, nil, err
	}
	px, err := intfixed.PriceFromInt(50_000)
	if err != nil {
		return nil, nil, nil, err
	}
	qty, err := intfixed.QtyFromInt(1)
	if err != nil {
		return nil, nil, nil, err
	}
	fee, err := intfixed.NotionalFromInt(25)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := led.ApplyDerivFill(intledger.DerivFillEvent{
		Date:   inttimeline.MakeDate(2024, time.January, 2),
		Symbol: "BTCUSDT",
		Side:   intledger.SideBuy,
		Qty:    qty,
		Price:  px,
		Fee:    fee,
	}); err != nil {
		return nil, nil, nil, err
	}
	markPx, err := intfixed.PriceFromInt(51_000)
	if err != nil {
		return nil, nil, nil, err
	}
	fxRate, err := intfixed.PriceFromInt(1)
	if err != nil {
		return nil, nil, nil, err
	}
	return led, map[string]intfixed.Price{"BTCUSDT": markPx}, map[intledger.Currency]intfixed.Price{intledger.CurrencyUSDT: fxRate}, nil
}

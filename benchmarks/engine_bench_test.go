package benchmarks_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/benchmarks"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func TestBenchmarkHelpersConservationAndFills(t *testing.T) {
	barSum, err := benchmarks.RunBarThroughputBench(benchmarks.BenchmarkConfig{
		Symbols: 5, Days: 30, InitialCapital: 100_000_000,
	})
	if err != nil {
		t.Fatalf("RunBarThroughputBench: %v", err)
	}
	if !barSum.ConservationOK || barSum.Fills == 0 {
		t.Fatalf("expected fills and conservation on bar bench, got %+v", barSum)
	}

	l2Sum, err := benchmarks.RunL2ThroughputBench(benchmarks.BenchmarkConfig{
		Symbols: 2, Days: 30, BookLevels: 10, InitialCapital: 100_000_000,
	})
	if err != nil {
		t.Fatalf("RunL2ThroughputBench: %v", err)
	}
	if !l2Sum.ConservationOK || l2Sum.Fills == 0 {
		t.Fatalf("expected fills and conservation on L2 bench, got %+v", l2Sum)
	}

	courtSum, err := benchmarks.RunCausalityBench(benchmarks.BenchmarkConfig{
		Symbols: 3, Days: 25, InitialCapital: 100_000_000,
	})
	if err != nil {
		t.Fatalf("RunCausalityBench: %v", err)
	}
	if !courtSum.ConservationOK || courtSum.VerdictStatus != "AUDIT_PASS" || courtSum.Fills == 0 {
		t.Fatalf("expected AUDIT_PASS with fills, got %+v", courtSum)
	}
}

func BenchmarkEngineBars(b *testing.B) {
	cfg := benchmarks.BenchmarkConfig{Symbols: 10, Days: 120, InitialCapital: 500_000_000}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		sum, err := benchmarks.RunBarThroughputBench(cfg)
		if err != nil || !sum.ConservationOK {
			b.Fatalf("bar bench failed: %v %+v", err, sum)
		}
		b.ReportMetric(sum.FactsPerSec, "facts/s")
	}
}

func BenchmarkEngineL2Ticks(b *testing.B) {
	cfg := benchmarks.BenchmarkConfig{Symbols: 2, Days: 100, BookLevels: 10, InitialCapital: 100_000_000}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		sum, err := benchmarks.RunL2ThroughputBench(cfg)
		if err != nil || !sum.ConservationOK {
			b.Fatalf("l2 bench failed: %v %+v", err, sum)
		}
		b.ReportMetric(sum.FactsPerSec, "ticks/s")
	}
}

func BenchmarkEngineL2BookDepth(b *testing.B) {
	for _, levels := range []int{5, 20, 50} {
		b.Run(fmt.Sprintf("levels=%d", levels), func(b *testing.B) {
			cfg := benchmarks.BenchmarkConfig{Symbols: 1, Days: 80, BookLevels: levels, InitialCapital: 100_000_000}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				sum, err := benchmarks.RunL2ThroughputBench(cfg)
				if err != nil || !sum.ConservationOK {
					b.Fatalf("l2 depth bench failed: %v %+v", err, sum)
				}
			}
		})
	}
}

func BenchmarkLedgerVerifyConservation(b *testing.B) {
	u, err := benchmarks.NewBenchRegistry(1)
	if err != nil {
		b.Fatalf("NewBenchRegistry: %v", err)
	}
	realm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDKRX, AccountID: "bench"}
	gl, err := ledger.NewGLControl(realm, u.Registry, u.Interner, nil)
	if err != nil {
		b.Fatalf("NewGLControl: %v", err)
	}
	t0 := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC).UnixMicro()
	initCash, _ := fixed.Int128FromInt(1_000_000_000)
	if _, err := gl.ApplyBootstrap(ledger.BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "default",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: initCash},
	}); err != nil {
		b.Fatalf("ApplyBootstrap: %v", err)
	}
	px := fixed.Int128FromRaw(10000 * fixed.Scale)
	qty := fixed.Int128FromRaw(1 * fixed.Scale)
	fee := fixed.Int128FromRaw(2 * fixed.Scale)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		ts := t0 + int64(i+1)*1000
		side := spec.SideBuy
		if i%2 == 1 {
			side = spec.SideSell
		}
		if _, err := gl.ApplyFill(ledger.FillPosting{
			AvailUs: ts, SleeveID: "default", InstrumentID: u.IDs[0], Side: side,
			Qty: qty, Price: px, MarkPrice: px, Fee: fee,
			Correlation: spec.CorrelationEnvelope{Realm: realm, SleeveID: "default", InstrumentID: u.IDs[0], ClientOrderID: "bench", VenueFillID: fmt.Sprintf("f-%d", i)},
		}); err != nil {
			b.Fatalf("ApplyFill: %v", err)
		}
		if i%100 == 0 {
			snap, err := gl.Snapshot()
			if err != nil {
				b.Fatalf("Snapshot: %v", err)
			}
			if err := gl.Restore(snap); err != nil {
				b.Fatalf("Restore conservation: %v", err)
			}
		}
	}
}

func BenchmarkCourtCausalityP1(b *testing.B) {
	cfg := benchmarks.BenchmarkConfig{Symbols: 3, Days: 25, InitialCapital: 100_000_000}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		sum, err := benchmarks.RunCausalityBench(cfg)
		if err != nil || !sum.ConservationOK {
			b.Fatalf("causality bench failed: %v %+v", err, sum)
		}
	}
}

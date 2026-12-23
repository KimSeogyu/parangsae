package engine

import (
	"errors"
	"iter"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func stepFactsTestStream(t *testing.T) *timeline.Stream {
	d1, d2 := timeline.MakeDate(2024, time.March, 5), timeline.MakeDate(2024, time.March, 6)
	return mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, d1, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(2, d1, "000660", instrument.MarketKRXKOSPI, 20_000, 20_000, 20_000, 20_000, 20_000),
		mkTestKRXBarFact(3, d2, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 10_000),
	})
}

func stepFactsTestConfig() RunConfig {
	return RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   fixed.NewCash(fixed.Scale * 1_000_000),
		Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1,
	}
}

func TestStepFactsYieldExactlyTheFactsOfTheStep(t *testing.T) {
	var steps [][]uint64
	strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		var seqs []uint64
		for cf := range ctx.StepFacts() {
			seqs = append(seqs, cf.Value().Seq)
		}
		for range ctx.StepFacts() {
			break
		}
		steps = append(steps, seqs)
		return nil, nil
	}}
	if _, err := Run(stepFactsTestStream(t), strat, stepFactsTestConfig()); err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || len(steps[0]) != 2 || steps[0][0] != 1 || steps[0][1] != 2 || len(steps[1]) != 1 || steps[1][0] != 3 {
		t.Fatalf("step facts by decision = %v, want [[1 2] [3]]", steps)
	}
}

func TestStepFactsKeptBeyondTheDecisionPanicAsClosed(t *testing.T) {
	var stashed func(yield func(timeline.Causal[timeline.Fact]) bool)
	strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		if stashed == nil {
			stashed = ctx.StepFacts()
		}
		return nil, nil
	}}
	if _, err := Run(stepFactsTestStream(t), strat, stepFactsTestConfig()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err, ok := recover().(error); !ok || !errors.Is(err, ErrContextClosed) {
			t.Fatalf("ranging over step facts of a closed decision must panic with ErrContextClosed, got %v", err)
		}
	}()
	for cf := range stashed {
		t.Fatalf("closed step facts yielded %v", cf.Value().Seq)
	}
}

func TestStepFactsIterationStartedInOneDecisionPanicsInTheNext(t *testing.T) {
	var next func() (timeline.Causal[timeline.Fact], bool)
	var recovered any
	strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		if next == nil {
			next, _ = iter.Pull(ctx.StepFacts())
			if cf, ok := next(); !ok || cf.Value().Seq != 1 {
				t.Fatalf("the first pull inside the decision must yield seq 1, got ok=%v", ok)
			}
			return nil, nil
		}
		defer func() { recovered = recover() }()
		if cf, ok := next(); ok {
			t.Errorf("an iteration of a closed decision yielded seq %d", cf.Value().Seq)
		}
		return nil, nil
	}}
	if _, err := Run(stepFactsTestStream(t), strat, stepFactsTestConfig()); err != nil {
		t.Fatal(err)
	}
	if err, ok := recovered.(error); !ok || !errors.Is(err, ErrContextClosed) {
		t.Fatalf("resuming an iteration after its decision closed must panic with ErrContextClosed, got %v", recovered)
	}
}

func TestConservationCheckIsReusableAcrossLedgers(t *testing.T) {
	check := ledger.NewConservationCheck()
	good := ledger.New(fixed.NewCash(5), ledger.AccountingFIFO)
	drifted := ledger.New(fixed.NewCash(5), ledger.AccountingFIFO)
	drifted.Cash = fixed.NewCash(6)
	for range 3 {
		if err := check.Verify(good, nil); err != nil {
			t.Fatal(err)
		}
		if err := check.Verify(drifted, nil); !errors.Is(err, ledger.ErrConservationDrift) {
			t.Fatalf("a drifted ledger must be reported on every check, got %v", err)
		}
	}
	if allocs := testing.AllocsPerRun(50, func() { _ = check.Verify(good, nil) }); allocs != 0 {
		t.Fatalf("the engine checks conservation on every step and must not allocate for it, got %.1f allocs", allocs)
	}
}

func TestAppendHeldSymbolsKeepsThePrefixAndSortsTheHoldings(t *testing.T) {
	stream := stepFactsTestStream(t)
	bought := false
	strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		if !bought {
			bought = true
			q, err := fixed.QtyFromInt(1)
			if err != nil {
				return nil, err
			}
			return []execution.OrderRequest{{ClientOrderID: "a", Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q}}, nil
		}
		if got := ctx.AppendHeldSymbols([]string{"kept"}); len(got) != 2 || got[0] != "kept" || got[1] != "005930" {
			t.Fatalf("AppendHeldSymbols = %v, want [kept 005930]", got)
		}
		if got := ctx.HeldSymbols(); len(got) != 1 || got[0] != "005930" {
			t.Fatalf("HeldSymbols = %v, want [005930]", got)
		}
		return nil, nil
	}}
	res, err := Run(stream, strat, stepFactsTestConfig())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fills) != 1 {
		t.Fatalf("the holding check needs one fill, got %d", len(res.Fills))
	}
}

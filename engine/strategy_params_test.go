package engine_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type lotHolder struct {
	Lots int
}

func (s *lotHolder) Name() string { return "lot_holder" }

func (s *lotHolder) OnBar(*strategy.Context) ([]strategy.Order, error) { return nil, nil }

type priceTable []float64

func (p priceTable) String() string { return fmt.Sprintf("%d prices, first %g", len(p), p[0]) }

type tableTrader struct {
	Prices priceTable
}

func (s *tableTrader) Name() string { return "table_trader" }

func (s *tableTrader) OnBar(*strategy.Context) ([]strategy.Order, error) { return nil, nil }

func judgedParams(t *testing.T, factory func() strategy.Strategy) string {
	t.Helper()
	var facts []timeline.Fact
	first := timeline.MakeDate(2024, time.March, 4)
	for i := range 5 {
		fact, err := strategy.NewBarFact(uint64(i+1), strategy.Bar{
			Date: first.AddDays(i), Symbol: "SPY", Market: instrument.MarketUS,
			Open: 100, High: 101, Low: 99, Close: 100, PrevClose: 100, Volume: 1_000_000, VerifiedRaw: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		facts = append(facts, fact)
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	cfg := engine.DefaultConfig(instrument.MarketUS)
	cfg.HoldoutStart = timeline.MakeDate(2025, time.January, 1)
	verdict, err := court.Judge(court.Request{
		HypothesisID:        "lot_holder",
		PreregSHA256:        strings.Repeat("a", 64),
		ScratchTrialLogPath: filepath.Join(t.TempDir(), "trials.jsonl"),
		Stream:              stream,
		StrategyFactory:     factory,
		Config:              cfg,
		Track:               court.TrackAlpha,
	})
	if err != nil {
		t.Fatal(err)
	}
	return verdict.Provenance.Config.StrategyParams
}

func TestCourtRecordsTheParametersOfAnSDKStrategy(t *testing.T) {
	holder := func(lots int) func() strategy.Strategy {
		return func() strategy.Strategy { return &lotHolder{Lots: lots} }
	}
	seven, sevenAgain, nine := judgedParams(t, holder(7)), judgedParams(t, holder(7)), judgedParams(t, holder(9))
	if !strings.Contains(seven, "Lots:7") || !strings.Contains(nine, "Lots:9") {
		t.Fatalf("strategy_params = %q and %q, want the Lots values", seven, nine)
	}
	if seven != sevenAgain {
		t.Fatalf("equal parameters were recorded as %q and %q", seven, sevenAgain)
	}
}

func TestCourtRecordsTheSummaryOfALargeTableField(t *testing.T) {
	params := judgedParams(t, func() strategy.Strategy {
		return &tableTrader{Prices: append(priceTable{42}, make(priceTable, 99_999)...)}
	})
	if want := "&{Prices:100000 prices, first 42}"; params != want {
		t.Fatalf("strategy_params has %d bytes, want %q", len(params), want)
	}
}

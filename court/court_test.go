package court

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type demoTrendStrat struct {
	bought bool
}

func (s *demoTrendStrat) Name() string { return "demo_trend" }

func (s *demoTrendStrat) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	if s.bought || len(ctx.StepBars()) == 0 {
		return nil, nil
	}
	s.bought = true
	ord, err := strategy.MarketBuy("SPY", 100)
	if err != nil {
		return nil, err
	}
	return []strategy.Order{ord}, nil
}

func buildDemoStream(t *testing.T) *timeline.Stream {
	t.Helper()
	var facts []timeline.Fact
	d := timeline.MakeDate(2024, time.January, 2)
	px := 100.0
	for i := range 30 {
		for d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			d = d.AddDays(1)
		}
		f, err := strategy.NewBarFact(uint64(i+1), strategy.Bar{
			Date: d, Symbol: "SPY", Market: instrument.MarketUS,
			Open: px, High: px + 2, Low: px - 0.5, Close: px + 1, PrevClose: px, Volume: 1_000_000, VerifiedRaw: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		facts = append(facts, f)
		px += 0.8
		d = d.AddDays(1)
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestJudgeBetaAuditAndScratchAlpha(t *testing.T) {
	stream := buildDemoStream(t)
	cfg := engine.DefaultConfig(instrument.MarketUS)
	cfg.HoldoutStart = timeline.MakeDate(2025, time.January, 1)

	auditVerdict, err := Judge(Request{
		HypothesisID:    "beta_demo",
		Stream:          stream,
		StrategyFactory: func() strategy.Strategy { return &demoTrendStrat{} },
		Config:          cfg,
		Track:           TrackBetaAudit,
		BenchmarkSymbol: "SPY",
	})
	if err != nil {
		t.Fatalf("Judge TrackBetaAudit: %v", err)
	}
	if auditVerdict.Status != StatusAuditPass || auditVerdict.AuditMetrics == nil {
		t.Fatalf("unexpected audit verdict: %s", FormatVerdict(auditVerdict))
	}

	scratch := filepath.Join(t.TempDir(), "trials.jsonl")
	alphaVerdict, err := Judge(Request{
		HypothesisID:        "alpha_demo",
		PreregSHA256:        strings.Repeat("a", 64),
		ScratchTrialLogPath: scratch,
		Stream:              stream,
		StrategyFactory:     func() strategy.Strategy { return &demoTrendStrat{} },
		Config:              cfg,
		Track:               TrackAlpha,
	})
	if err != nil {
		t.Fatalf("Judge TrackAlpha: %v", err)
	}
	if alphaVerdict.Status == "" {
		t.Fatal("empty alpha status")
	}
	if _, err := MarshalVerdictJSON(alphaVerdict); err != nil {
		t.Fatalf("MarshalVerdictJSON: %v", err)
	}
}

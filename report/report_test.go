package report

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intengine "github.com/KimSeogyu/parangsae/internal/engine"
	intexecution "github.com/KimSeogyu/parangsae/internal/execution"
	intledger "github.com/KimSeogyu/parangsae/internal/ledger"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

type stubHoldStrat struct {
	name string
	qty  int64
	step int
}

func (s *stubHoldStrat) Name() string { return s.name }

func (s *stubHoldStrat) OnDecision(ctx *intengine.CausalContext) ([]intexecution.OrderRequest, error) {
	if _, ok := ctx.LatestBar("SPY"); !ok {
		return nil, nil
	}
	s.step++
	if s.step == 1 {
		qty, _ := fixed.QtyFromInt(s.qty)
		return []intexecution.OrderRequest{{
			ClientOrderID: "buy-1",
			Symbol:        "SPY",
			Market:        instrument.MarketUS,
			Side:          intledger.SideBuy,
			Type:          intexecution.OrderMarket,
			TIF:           intexecution.TIFDay,
			Qty:           qty,
			DecisionTime:  ctx.DecisionTime(),
			Date:          ctx.Date(),
		}}, nil
	}
	if s.step == 30 {
		pos := ctx.PositionQty("SPY")
		if pos.IsZero() {
			return nil, nil
		}
		return []intexecution.OrderRequest{{
			ClientOrderID: "sell-1",
			Symbol:        "SPY",
			Market:        instrument.MarketUS,
			Side:          intledger.SideSell,
			Type:          intexecution.OrderMarket,
			TIF:           intexecution.TIFDay,
			Qty:           pos,
			ReduceOnly:    true,
			DecisionTime:  ctx.DecisionTime(),
			Date:          ctx.Date(),
		}}, nil
	}
	return nil, nil
}

func buildReportTestStream(t *testing.T) *timeline.Stream {
	t.Helper()
	var facts []timeline.Fact
	d := timeline.MakeDate(2024, time.January, 2)
	px := int64(100)
	for i := range 45 {
		for d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			d = d.AddDays(1)
		}
		pOpen, _ := fixed.PriceFromInt(px)
		pHigh, _ := fixed.PriceFromInt(px + 2)
		pLow, _ := fixed.PriceFromInt(px - 1)
		pClose, _ := fixed.PriceFromInt(px + 1)
		pPrev, _ := fixed.PriceFromInt(px)
		vol, _ := fixed.QtyFromInt(1_000_000)
		closeUs := d.USMarketCloseMicros()
		facts = append(facts, timeline.Fact{
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(closeUs),
				Available: timeline.NewAvailableTs(closeUs),
				Received:  timeline.NewReceivedTs(closeUs),
			},
			Seq:    uint64(i + 1),
			Symbol: "SPY",
			Kind:   timeline.FactBar,
			Payload: intpit.MarketBar{
				Date: d, Symbol: "SPY", Market: instrument.MarketUS,
				RawOpen: pOpen, RawHigh: pHigh, RawLow: pLow, RawClose: pClose, PrevClose: pPrev,
				Volume: vol, VerifiedRaw: true,
			},
		})
		if i%5 == 4 {
			px += 2
		} else {
			px++
		}
		d = d.AddDays(1)
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRenderHTMLAndWriteHTMLFileOffline(t *testing.T) {
	stream := buildReportTestStream(t)
	cfg := engine.DefaultConfig(instrument.MarketUS)
	cfg.HoldoutStart = timeline.MakeDate(2025, time.January, 1)

	verdict := court.Verdict{
		Status:            court.StatusAuditPass,
		Track:             court.TrackBetaAudit,
		StrategyName:      "stub_hold",
		HypothesisID:      "hyp_tearsheet",
		PreregSHA256:      strings.Repeat("a", 64),
		CumulativeTrialsM: 1,
		Propositions: [4]court.Proposition{
			{Index: 1, Name: "Causality", Passed: true, Summary: "0-tick prefix invariance"},
			{Index: 2, Name: "Conservation", Passed: true, Summary: "0-tick ledger conservation"},
			{Index: 3, Name: "Survival", Passed: true, Summary: "survives +1bar & 2x cost"},
			{Index: 4, Name: "Beta Audit", Passed: true, Summary: "ok"},
		},
		AuditMetrics: &court.BetaAuditMetrics{
			RawAnnualSharpe:    1.25,
			ExcessAnnualSharpe: 1.05,
			CAGR:               0.15,
			AnnualVol:          0.12,
			MaxDrawdown:        0.03,
			BenchmarkSymbol:    "SPY",
			BenchmarkCAGR:      0.14,
			BenchmarkSharpe:    1.20,
			TrackingError:      0.04,
			InformationRatio:   0.25,
			Beta:               0.85,
		},
	}
	verdict.Provenance.CodeVersion = "test-code-ver"
	verdict.Provenance.Config.InitialCashTicks = cfg.InitialCash.Ticks()
	verdict.Provenance.Config.IdleCashRateBps = cfg.IdleCashRateBps.Int64()

	rawRes, err := intengine.Run(stream, &stubHoldStrat{name: "stub_hold", qty: 500}, intengine.RunConfig{
		InitialCash:         cfg.InitialCash,
		Costs:               cfg.Costs,
		IdleCashRateBps:     cfg.IdleCashRateBps,
		FillDelayBars:       1,
		MaxParticipationBps: cfg.MaxParticipationBps,
		HoldoutStart:        cfg.HoldoutStart,
	})
	if err != nil {
		t.Fatal(err)
	}
	bench := ExtractBenchmarkCurve(stream, "SPY")
	outPath := filepath.Join(t.TempDir(), "tearsheet.html")
	if err := WriteInternalHTMLFile(outPath, verdict, rawRes, bench); err != nil {
		t.Fatalf("WriteInternalHTMLFile: %v", err)
	}
	htmlBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlBytes)
	if strings.Contains(html, "ZgotmplZ") {
		t.Fatal("HTML tearsheet contains values blocked by html/template")
	}
	if strings.Contains(html, "http://") || strings.Contains(html, "https://") || strings.Contains(html, "<script") {
		t.Fatalf("HTML tearsheet must be 100%% offline with zero external links/scripts")
	}
	for _, want := range []string{"stub_hold", "AUDIT_PASS", "<svg", "Underwater Drawdown", "Monthly Returns Heatmap", "Top-1 Outlier Attribution", "Epistemic Court Propositions"} {
		if !strings.Contains(html, want) {
			t.Fatalf("tearsheet missing %q", want)
		}
	}

	nilResHTML, err := RenderHTML(TearsheetInput{Verdict: verdict})
	if err != nil {
		t.Fatalf("RenderHTML with nil Result: %v", err)
	}
	if !strings.Contains(string(nilResHTML), "No equity curve data available") {
		t.Fatal("expected graceful fallback when Result is nil")
	}

	pubPath := filepath.Join(t.TempDir(), "public_tearsheet.html")
	if err := WriteHTMLFile(pubPath, TearsheetInput{Verdict: verdict, Benchmark: bench}); err != nil {
		t.Fatalf("WriteHTMLFile: %v", err)
	}
	if _, err := os.Stat(pubPath); err != nil {
		t.Fatalf("WriteHTMLFile output missing: %v", err)
	}
}

func TestCompareRefusesHoldoutAndRendersHTML(t *testing.T) {
	stream := buildReportTestStream(t)
	cfg := engine.DefaultConfig(instrument.MarketUS)
	cfg.HoldoutStart = timeline.MakeDate(2025, time.January, 1)

	_, err := Compare(CompareRequest{
		Stream:        stream,
		Config:        cfg,
		UnlockHoldout: true,
		Candidates: []CompareCandidate{{
			Name: "s1",
			Outcome: &CompareOutcome{
				Verdict: court.Verdict{Status: court.StatusAuditPass},
			},
		}},
	})
	if !errors.Is(err, ErrCompareHoldoutForbidden) {
		t.Fatalf("expected ErrCompareHoldoutForbidden, got %v", err)
	}

	rep, err := Compare(CompareRequest{
		Stream:          stream,
		Config:          cfg,
		Track:           court.TrackBetaAudit,
		BenchmarkSymbol: "SPY",
		Candidates: []CompareCandidate{
			{
				Name: "small_pos",
				Outcome: &CompareOutcome{
					Verdict: court.Verdict{
						Status:       court.StatusAuditPass,
						StrategyName: "small_pos",
						AuditMetrics: &court.BetaAuditMetrics{ExcessAnnualSharpe: 0.4, RawAnnualSharpe: 0.6, CAGR: 0.05},
					},
				},
			},
			{
				Name: "large_pos",
				Outcome: &CompareOutcome{
					Verdict: court.Verdict{
						Status:       court.StatusAuditPass,
						StrategyName: "large_pos",
						AuditMetrics: &court.BetaAuditMetrics{ExcessAnnualSharpe: 1.2, RawAnnualSharpe: 1.4, CAGR: 0.12},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	if len(rep.Rows) != 2 || rep.Rows[0].Name != "large_pos" || rep.Rows[0].Rank != 1 {
		t.Fatalf("unexpected ranking: %+v", rep.Rows)
	}
	outPath := filepath.Join(t.TempDir(), "compare.html")
	if err := WriteCompareHTMLFile(outPath, rep); err != nil {
		t.Fatalf("WriteCompareHTMLFile: %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "http://") || strings.Contains(string(raw), "https://") {
		t.Fatal("compare HTML must have zero external links")
	}
}

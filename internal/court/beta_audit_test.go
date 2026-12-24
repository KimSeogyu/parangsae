package court

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func buildBetaAuditSyntheticStream(sessions int) *timeline.Stream {
	var facts []timeline.Fact
	seq := uint64(1)
	d := timeline.MakeDate(2024, time.January, 2)
	for i := 0; i < sessions; i++ {
		d = instrument.NextOrSameKRXTradingDay(d)
		benchWon := int64(10_000 + i*25 + (i%4)*20)
		etfWon := int64(10_000 + (i/10)*5 + (i%4)*5)
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
		}
		for _, item := range []struct {
			sym string
			px  int64
		}{
			{"BENCH", benchWon},
			{"069500", etfWon},
		} {
			p, _ := fixed.PriceFromInt(item.px)
			vol, _ := fixed.QtyFromInt(10)
			facts = append(facts, timeline.Fact{
				TS:     ts,
				Seq:    seq,
				Symbol: item.sym,
				Kind:   timeline.FactBar,
				Payload: pit.MarketBar{
					Date:        d,
					Symbol:      item.sym,
					Market:      instrument.MarketKRXETF,
					RawOpen:     p,
					RawHigh:     p,
					RawLow:      p,
					RawClose:    p,
					PrevClose:   p,
					Volume:      vol,
					VerifiedRaw: true,
				},
			})
			seq++
		}
		d = d.AddDays(1)
	}
	s, _ := timeline.NewStream(facts)
	return s
}

type betaSingleBuyHoldStrat struct {
	bought bool
}

func (s *betaSingleBuyHoldStrat) Name() string { return "beta_single_buy_hold" }

func (s *betaSingleBuyHoldStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.bought {
		return nil, nil
	}
	if _, ok := ctx.LatestBar("069500"); !ok {
		return nil, nil
	}
	s.bought = true
	qty, _ := fixed.QtyFromInt(9000)
	return []execution.OrderRequest{{
		ClientOrderID: "buy-069500-" + ctx.Date().Compact(),
		Symbol:        "069500",
		Market:        instrument.MarketKRXETF,
		Side:          ledger.SideBuy,
		Type:          execution.OrderMarket,
		Qty:           qty,
	}}, nil
}

type betaLookaheadStrat struct {
	runID int64
}

func (s *betaLookaheadStrat) Name() string { return "beta_lookahead" }

func (s *betaLookaheadStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.runID > 1 && ctx.Date() == timeline.MakeDate(2024, time.January, 2) {
		qty, _ := fixed.QtyFromInt(10)
		return []execution.OrderRequest{{
			ClientOrderID: "peek-" + ctx.Date().Compact(),
			Symbol:        "069500",
			Market:        instrument.MarketKRXETF,
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty,
		}}, nil
	}
	return nil, nil
}

func TestBetaAuditPassWithBenchmarkAndIdleCashDecoupling(t *testing.T) {
	stream := buildBetaAuditSyntheticStream(40)
	initCash, _ := fixed.CashFromInt(100_000_000)
	cfg := engine.RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		LiquidityPolicy:     instrument.LiquidityETFLP,
		IdleCashRateBps:     fixed.NewBps(1500),
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1000),
	}

	auditVerdict, err := Judge(TrialRequest{
		HypothesisID:    "H_BETA_BENCH",
		PreregSHA256:    strings.Repeat("a", 64),
		Stream:          stream,
		StrategyFactory: func() engine.Strategy { return &betaSingleBuyHoldStrat{} },
		Config:          cfg,
		Track:           TrackBetaAudit,
		BenchmarkSymbol: "BENCH",
	})
	if err != nil {
		t.Fatalf("Judge beta audit error: %v", err)
	}
	if auditVerdict.Status != StatusAuditPass {
		t.Fatalf("expected StatusAuditPass even below high idle rate & 1 trade, got:\n%s", FormatVerdict(auditVerdict))
	}
	if auditVerdict.Track != TrackBetaAudit {
		t.Fatalf("Track = %q, want %q", auditVerdict.Track, TrackBetaAudit)
	}
	if auditVerdict.NetExcessTicks >= 0 {
		t.Fatalf("expected negative excess vs 15%% idle rate to test P3-Audit decoupling, got %d", auditVerdict.NetExcessTicks)
	}
	if auditVerdict.AuditMetrics == nil {
		t.Fatalf("AuditMetrics is nil")
	}
	am := auditVerdict.AuditMetrics
	if am.RejectedCount != 0 {
		t.Fatalf("ETFLP RejectedCount = %d, want 0", am.RejectedCount)
	}
	if am.BenchmarkSymbol != "BENCH" || am.BenchmarkCAGR <= 0 || am.BenchmarkSharpe <= 0 || am.TrackingError <= 0 {
		t.Fatalf("unexpected benchmark stats: %+v", am)
	}
	if am.Beta <= 0 || am.Beta >= 1.0 || math.IsNaN(am.InformationRatio) {
		t.Fatalf("unexpected Beta/IR: %+v", am)
	}
	if am.RawAnnualSharpe <= 0 || am.ExcessAnnualSharpe >= am.RawAnnualSharpe {
		t.Fatalf("expected RawAnnualSharpe > ExcessAnnualSharpe, got %+v", am)
	}

	rawAudit, err := MarshalVerdictJSON(auditVerdict)
	if err != nil {
		t.Fatalf("MarshalVerdictJSON failed: %v", err)
	}
	if _, err := execution.VerifyProvenReceiptBytes(rawAudit, "beta_single_buy_hold"); !errors.Is(err, execution.ErrInvalidReceipt) {
		t.Fatalf("VerifyProvenReceiptBytes must reject AUDIT_PASS receipt for --mode=live, got %v", err)
	}

	alphaCfg := cfg
	alphaCfg.HoldoutStart = timeline.MakeDate(2025, time.January, 1)
	alphaCfg.LiquidityPolicy = instrument.LiquidityVolumeCap
	alphaVerdict, err := Judge(TrialRequest{
		HypothesisID:    "H_ALPHA_CONTROL",
		PreregSHA256:    strings.Repeat("a", 64),
		Stream:          stream,
		StrategyFactory: func() engine.Strategy { return &betaSingleBuyHoldStrat{} },
		Config:          alphaCfg,
		Track:           TrackAlpha,
	})
	if err != nil {
		t.Fatalf("Judge alpha error: %v", err)
	}
	if alphaVerdict.Status != StatusRefuted || alphaVerdict.Track != TrackAlpha || alphaVerdict.AuditMetrics != nil {
		t.Fatalf("Alpha court must refute and keep Track empty / AuditMetrics nil, got status=%s track=%q", alphaVerdict.Status, alphaVerdict.Track)
	}
}

func TestBetaAuditRefusalsFailuresAndLogging(t *testing.T) {
	stream := buildBetaAuditSyntheticStream(20)
	initCash, _ := fixed.CashFromInt(100_000_000)
	cfg := engine.RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		LiquidityPolicy:     instrument.LiquidityETFLP,
		IdleCashRateBps:     fixed.NewBps(300),
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1000),
		HoldoutStart:        timeline.MakeDate(2025, time.January, 1),
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "H_BETA_HOLD",
		PreregSHA256:    strings.Repeat("b", 64),
		Stream:          stream,
		StrategyFactory: func() engine.Strategy { return &betaSingleBuyHoldStrat{} },
		Config:          cfg,
		Track:           TrackBetaAudit,
		UnlockHoldout:   true,
	}); !errors.Is(err, ErrBetaAuditHoldoutForbidden) {
		t.Fatalf("expected ErrBetaAuditHoldoutForbidden, got %v", err)
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "H_BAD_TRACK",
		PreregSHA256:    strings.Repeat("b", 64),
		Stream:          stream,
		StrategyFactory: func() engine.Strategy { return &betaSingleBuyHoldStrat{} },
		Config:          cfg,
		Track:           Track("unknown"),
	}); !errors.Is(err, ErrInvalidTrack) {
		t.Fatalf("expected ErrInvalidTrack, got %v", err)
	}

	missBench, err := Judge(TrialRequest{
		HypothesisID:    "H_BETA_MISS_BENCH",
		PreregSHA256:    strings.Repeat("b", 64),
		Stream:          stream,
		StrategyFactory: func() engine.Strategy { return &betaSingleBuyHoldStrat{} },
		Config:          cfg,
		Track:           TrackBetaAudit,
		BenchmarkSymbol: "NO_SUCH_ETF",
	})
	if err != nil {
		t.Fatalf("Judge missing benchmark error: %v", err)
	}
	if missBench.Status != StatusAuditFail || missBench.Propositions[3].Passed {
		t.Fatalf("expected StatusAuditFail for missing benchmark, got:\n%s", FormatVerdict(missBench))
	}

	rawFail, err := MarshalVerdictJSON(missBench)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.VerifyProvenReceiptBytes(rawFail, "beta_single_buy_hold"); !errors.Is(err, execution.ErrInvalidReceipt) {
		t.Fatalf("VerifyProvenReceiptBytes must reject AUDIT_FAIL receipt, got %v", err)
	}

	var peekNonce atomic.Int64
	peekVerdict, err := Judge(TrialRequest{
		HypothesisID:    "H_BETA_PEEK",
		PreregSHA256:    strings.Repeat("b", 64),
		Stream:          stream,
		StrategyFactory: func() engine.Strategy { return &betaLookaheadStrat{runID: peekNonce.Add(1)} },
		Config:          cfg,
		Track:           TrackBetaAudit,
	})
	if err != nil {
		t.Fatalf("Judge lookahead error: %v", err)
	}
	if peekVerdict.Status != StatusAuditFail || peekVerdict.Propositions[0].Passed {
		t.Fatalf("expected StatusAuditFail with P1=false, got:\n%s", FormatVerdict(peekVerdict))
	}

	scratchPath := filepath.Join(t.TempDir(), "scratch_trials.jsonl")
	scratchLog, err := ScratchTrialLog(scratchPath)
	if err != nil {
		t.Fatal(err)
	}
	logged, err := Judge(TrialRequest{
		HypothesisID:    "H_BETA_LOGGED",
		PreregSHA256:    strings.Repeat("b", 64),
		DataSHA256:      strings.Repeat("c", 64),
		TrialLog:        scratchLog,
		Date:            "2026-12-23",
		Stream:          stream,
		StrategyFactory: func() engine.Strategy { return &betaSingleBuyHoldStrat{} },
		Config:          cfg,
		Track:           TrackBetaAudit,
	})
	if err != nil {
		t.Fatalf("Judge logged beta audit error: %v", err)
	}
	if logged.Status != StatusAuditPass || logged.CumulativeTrialsM != 1 {
		t.Fatalf("expected logged StatusAuditPass M=1, got status=%s M=%d", logged.Status, logged.CumulativeTrialsM)
	}
	rows, err := forward.ReadTrials(scratchPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Status != "BETA_AUDIT" || rows[0].Config.LiquidityPolicy != "etf_lp" {
		t.Fatalf("unexpected recorded trial row: %+v", rows)
	}
}

func TestAlphaReceiptOmitsTrackAndAuditMetricsForStrictVerifier(t *testing.T) {
	raw, _ := wp6ProvenReceipt(t)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, hasTrack := m["track"]; hasTrack {
		t.Fatalf("Alpha PROVEN_VALID receipt must omit track field")
	}
	if _, hasAudit := m["audit_metrics"]; hasAudit {
		t.Fatalf("Alpha PROVEN_VALID receipt must omit audit_metrics field")
	}
	if _, err := execution.VerifyProvenReceiptBytes(raw, "multi_trade_event"); err != nil {
		t.Fatalf("VerifyProvenReceiptBytes failed on Alpha PROVEN_VALID receipt: %v", err)
	}
	for _, validLP := range []string{"volume_cap", "etf_lp"} {
		mutated := wp6MutateReceipt(t, raw, func(prov map[string]any) {
			prov["config"].(map[string]any)["liquidity_policy"] = validLP
		})
		if _, err := execution.VerifyProvenReceiptBytes(mutated, "multi_trade_event"); err != nil {
			t.Fatalf("VerifyProvenReceiptBytes failed for liquidity_policy=%q: %v", validLP, err)
		}
	}
	badLP := wp6MutateReceipt(t, raw, func(prov map[string]any) {
		prov["config"].(map[string]any)["liquidity_policy"] = "unlimited"
	})
	if _, err := execution.VerifyProvenReceiptBytes(badLP, "multi_trade_event"); !errors.Is(err, execution.ErrInvalidReceipt) {
		t.Fatalf("VerifyProvenReceiptBytes must reject invalid liquidity_policy, got %v", err)
	}
}

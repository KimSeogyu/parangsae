package court

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func scriptedETFOrders(orders func(step int, availUs int64, etfID spec.InstrumentID, realm spec.Realm) []runtime.Intent, etfID spec.InstrumentID) func() runtime.Strategy {
	return func() runtime.Strategy {
		step := 0
		return &funcTestStrat{
			name: "scripted_etf_orders",
			fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
				step++
				return orders(step, availUs, etfID, view.DefaultRealm()), nil
			},
		}
	}
}

func etfBuyIntent(step int, etfID spec.InstrumentID, realm spec.Realm, ot spec.OrderType, limitWon int64) runtime.Intent {
	return runtime.Intent{
		IntentID:     fmt.Sprintf("buy-%d", step),
		Action:       runtime.IntentSubmit,
		Realm:        realm,
		InstrumentID: etfID,
		Side:         spec.SideBuy,
		OrderType:    ot,
		TIF:          spec.TIFDay,
		Qty:          mustInt128(1),
		LimitPrice:   mustInt128(limitWon),
	}
}

func auditScriptedETFOrdersWithCash(t *testing.T, sessions int, orders func(int, int64, spec.InstrumentID, spec.Realm) []runtime.Intent, cashWon int64) Verdict {
	t.Helper()
	fac, etfID, _ := buildBetaAuditSyntheticDataset(sessions)
	req := defaultCourtTestRequest(t, fac, "beta.manifest.json")
	req.Track = TrackBetaAudit
	req.LiquidityPolicy = spec.LiquidityETFLP
	req.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{krxTestRealm(): {spec.AssetKRW: mustInt128(cashWon)}}
	req.StrategyFactory = scriptedETFOrders(orders, etfID)
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestBetaAuditFailsWhenNothingTraded(t *testing.T) {
	buyAtStep := func(at int) func(int, int64, spec.InstrumentID, spec.Realm) []runtime.Intent {
		return func(step int, _ int64, etfID spec.InstrumentID, realm spec.Realm) []runtime.Intent {
			if step != at {
				return nil
			}
			return []runtime.Intent{etfBuyIntent(step, etfID, realm, spec.OrderMarket, 0)}
		}
	}
	offTickLimit := func(step int, _ int64, etfID spec.InstrumentID, realm spec.Realm) []runtime.Intent {
		return []runtime.Intent{etfBuyIntent(step, etfID, realm, spec.OrderLimit, 20_001)}
	}
	for _, tc := range []struct {
		name       string
		sessions   int
		orders     func(int, int64, spec.InstrumentID, spec.Realm) []runtime.Intent
		wantReason string
	}{
		{"one bar", 1, buyAtStep(1), "orders sent: 1, but the stream ended before any could fill"},
		{"every order rejected", 10, offTickLimit, `rejected orders: 10, most often for "off_tick_grid" (10)`},
		{"strategy never trades", 10, buyAtStep(0), "the strategy sent no order"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := auditScriptedETFOrdersWithCash(t, tc.sessions, tc.orders, 100_000_000)
			p3 := v.Propositions[2]
			if v.Status != StatusAuditFail || p3.Passed || p3.Summary != "zero fills executed" || !strings.HasSuffix(p3.Counterexample, tc.wantReason) {
				t.Fatalf("want AUDIT_FAIL with P3 reason %q, got:\n%s", tc.wantReason, FormatVerdict(v))
			}
			if v.AuditMetrics == nil || v.AuditMetrics.ZeroFillReason != tc.wantReason {
				t.Fatalf("AuditMetrics.ZeroFillReason = %v, want %q", v.AuditMetrics, tc.wantReason)
			}
		})
	}
}

func TestBetaAuditFailsWhenAStressRunDoesNotTrade(t *testing.T) {
	const sessions = 10
	buyAtStep := func(at int) func(int, int64, spec.InstrumentID, spec.Realm) []runtime.Intent {
		return func(step int, _ int64, etfID spec.InstrumentID, realm spec.Realm) []runtime.Intent {
			if step != at {
				return nil
			}
			return []runtime.Intent{etfBuyIntent(step, etfID, realm, spec.OrderMarket, 0)}
		}
	}
	v := auditScriptedETFOrdersWithCash(t, sessions, buyAtStep(sessions-1), 100_000_000)
	if v.Metrics.FillCount != 1 {
		t.Fatalf("undelayed run must fill once, got %d", v.Metrics.FillCount)
	}
	p3 := v.Propositions[2]
	if v.Status != StatusAuditFail || p3.Passed || p3.Summary != "+1 bar entry delay run executed zero fills" {
		t.Fatalf("want AUDIT_FAIL because delayed run has no fill, got:\n%s", FormatVerdict(v))
	}
	if okV := auditScriptedETFOrdersWithCash(t, sessions, buyAtStep(sessions-2), 100_000_000); okV.Status != StatusAuditPass {
		t.Fatalf("order filling in every run must pass, got:\n%s", FormatVerdict(okV))
	}
}

func TestBetaAuditFailsWhenDoubledCostsLeaveNoFill(t *testing.T) {
	const cashForOneNormal, cashForOneDoubled = 10_035, 10_060
	buyAt3 := func(step int, _ int64, etfID spec.InstrumentID, realm spec.Realm) []runtime.Intent {
		if step != 3 {
			return nil
		}
		return []runtime.Intent{etfBuyIntent(step, etfID, realm, spec.OrderMarket, 0)}
	}
	v := auditScriptedETFOrdersWithCash(t, 10, buyAt3, cashForOneNormal)
	if v.Metrics.FillCount != 1 {
		t.Fatalf("run at normal cost must fill once, got %d", v.Metrics.FillCount)
	}
	p3 := v.Propositions[2]
	if v.Status != StatusAuditFail || p3.Passed || p3.Summary != "2x friction stress run executed zero fills" {
		t.Fatalf("want AUDIT_FAIL because order unaffordable at doubled cost, got:\n%s", FormatVerdict(v))
	}
	if okV := auditScriptedETFOrdersWithCash(t, 10, buyAt3, cashForOneDoubled); okV.Status != StatusAuditPass {
		t.Fatalf("order affordable at doubled cost must pass, got:\n%s", FormatVerdict(okV))
	}
}

func TestZeroFillReasonNamesTheMostCommonRejection(t *testing.T) {
	res := runtime.RunResult{
		EquityCurve:        []timeline.EquityPoint{{AvailUs: 100, Equity: mustInt128(100)}},
		RejectedCount:      3,
		RejectReasonCounts: map[string]int{"duplicate": 1, "halted": 2},
	}
	if got := explainZeroFills(res); got != `rejected orders: 3, most often for "halted" (2)` {
		t.Errorf("reason = %q", got)
	}
	res2 := runtime.RunResult{
		EquityCurve:        []timeline.EquityPoint{{AvailUs: 100, Equity: mustInt128(100)}},
		RejectedCount:      2,
		RejectReasonCounts: map[string]int{"halted": 1, "duplicate": 1},
	}
	if got := explainZeroFills(res2); got != `rejected orders: 2, most often for "duplicate" (1)` {
		t.Errorf("reason = %q", got)
	}
	_ = forward.ErrInvalidEntry
}

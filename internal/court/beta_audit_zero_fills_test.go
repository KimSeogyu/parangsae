package court

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type scriptedETFOrders struct {
	step   int
	orders func(step int) []execution.OrderRequest
}

func (*scriptedETFOrders) Name() string { return "scripted_etf_orders" }

func (s *scriptedETFOrders) OnDecision(*engine.CausalContext) ([]execution.OrderRequest, error) {
	s.step++
	return s.orders(s.step), nil
}

func etfBuy(step int, orderType execution.OrderType, limitWon int64) execution.OrderRequest {
	qty, _ := fixed.QtyFromInt(1)
	limit, _ := fixed.PriceFromInt(limitWon)
	return execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("buy-%d", step), Symbol: "069500", Market: instrument.MarketKRXETF,
		Side: ledger.SideBuy, Type: orderType, Qty: qty, LimitPrice: limit,
	}
}

func buyAtStep(at int) func(int) []execution.OrderRequest {
	return func(step int) []execution.OrderRequest {
		if step != at {
			return nil
		}
		return []execution.OrderRequest{etfBuy(step, execution.OrderMarket, 0)}
	}
}

func offTickLimitEveryStep(step int) []execution.OrderRequest {
	return []execution.OrderRequest{etfBuy(step, execution.OrderLimit, 20_001)}
}

func auditScriptedETFOrders(t *testing.T, stream *timeline.Stream, orders func(int) []execution.OrderRequest) Verdict {
	t.Helper()
	return auditScriptedETFOrdersWithCash(t, stream, orders, 100_000_000)
}

func auditScriptedETFOrdersWithCash(t *testing.T, stream *timeline.Stream, orders func(int) []execution.OrderRequest, cashWon int64) Verdict {
	t.Helper()
	req := krxETFBuyHoldRequest(t, TrackBetaAudit, instrument.LiquidityETFLP)
	req.Stream = stream
	req.StrategyFactory = func() engine.Strategy { return &scriptedETFOrders{orders: orders} }
	req.Config.InitialCash, _ = fixed.CashFromInt(cashWon)
	v, err := Judge(req)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestBetaAuditFailsWhenNothingTraded(t *testing.T) {
	empty, err := timeline.NewStream(nil)
	if err != nil {
		t.Fatal(err)
	}
	tenDays := buildBetaAuditSyntheticStream(10)
	for _, tc := range []struct {
		name       string
		stream     *timeline.Stream
		orders     func(int) []execution.OrderRequest
		wantReason string
	}{
		{"empty stream", empty, buyAtStep(1), "the stream has no data in the audited period"},
		{"one bar", buildBetaAuditSyntheticStream(1), buyAtStep(1), "orders sent: 1, but the stream ended before any could fill"},
		{"every order rejected", tenDays, offTickLimitEveryStep, `rejected orders: 9, most often for "limit_price_off_tick_grid" (9)`},
		{"strategy never trades", tenDays, buyAtStep(0), "the strategy sent no order"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := auditScriptedETFOrders(t, tc.stream, tc.orders)
			p3 := v.Propositions[2]
			if v.Status != StatusAuditFail || p3.Passed || p3.Summary != "zero fills executed" || !strings.HasSuffix(p3.Counterexample, tc.wantReason) {
				t.Fatalf("want AUDIT_FAIL with P3 reason %q, got:\n%s", tc.wantReason, FormatVerdict(v))
			}
		})
	}
}

func TestBetaAuditFailsWhenAStressRunDoesNotTrade(t *testing.T) {
	const sessions = 10
	v := auditScriptedETFOrders(t, buildBetaAuditSyntheticStream(sessions), buyAtStep(sessions-1))
	if len(v.devRun.Fills) != 1 {
		t.Fatalf("the undelayed run must fill once, got %d fills", len(v.devRun.Fills))
	}
	p3 := v.Propositions[2]
	if v.Status != StatusAuditFail || p3.Passed || p3.Summary != "+1 bar entry delay run executed zero fills" {
		t.Fatalf("want AUDIT_FAIL because the delayed run has no fill, got:\n%s", FormatVerdict(v))
	}
	if v := auditScriptedETFOrders(t, buildBetaAuditSyntheticStream(sessions), buyAtStep(sessions-2)); v.Status != StatusAuditPass {
		t.Fatalf("an order that fills in every run must pass, got:\n%s", FormatVerdict(v))
	}
}

func TestBetaAuditFailsWhenDoubledCostsLeaveNoFill(t *testing.T) {
	const cashForOneShareAtNormalCost, cashForOneShareAtDoubledCost = 10_035, 10_060
	audit := func(cashWon int64) Verdict {
		return auditScriptedETFOrdersWithCash(t, buildBetaAuditSyntheticStream(10), buyAtStep(3), cashWon)
	}
	v := audit(cashForOneShareAtNormalCost)
	if len(v.devRun.Fills) != 1 {
		t.Fatalf("the run at normal cost must fill once, got %d fills", len(v.devRun.Fills))
	}
	p3 := v.Propositions[2]
	if v.Status != StatusAuditFail || p3.Passed || p3.Summary != "2x friction stress run executed zero fills" ||
		!strings.HasSuffix(p3.Counterexample, `rejected orders: 1, most often for "ledger: insufficient settled cash" (1)`) {
		t.Fatalf("want AUDIT_FAIL because the order is unaffordable at doubled cost, got:\n%s", FormatVerdict(v))
	}
	if v := audit(cashForOneShareAtDoubledCost); v.Status != StatusAuditPass {
		t.Fatalf("an order that is affordable at doubled cost must pass, got:\n%s", FormatVerdict(v))
	}
}

func TestZeroFillReasonNamesTheMostCommonRejection(t *testing.T) {
	rejected := func(reasons ...string) *engine.RunResult {
		res := &engine.RunResult{EquityCurve: []engine.EquityPoint{{Date: timeline.MakeDate(2024, time.January, 2)}}}
		for _, reason := range reasons {
			res.RejectedOrders = append(res.RejectedOrders, engine.RejectedOrder{Reason: reason})
		}
		return res
	}
	for want, res := range map[string]*engine.RunResult{
		`rejected orders: 3, most often for "halted" (2)`:    rejected("duplicate", "halted", "halted"),
		`rejected orders: 2, most often for "duplicate" (1)`: rejected("halted", "duplicate"),
	} {
		if got := explainZeroFills(res); got != want {
			t.Errorf("reason = %q, want %q", got, want)
		}
	}
}

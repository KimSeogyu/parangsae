package main

import (
	"fmt"
	"strings"

	"parangsae/internal/engine"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func isKISSupportedOrder(req execution.OrderRequest) error {
	if req.Type != execution.OrderMarket && req.Type != execution.OrderLimit {
		return fmt.Errorf("%w: live KIS rejects unsupported order type %d before PRE_SUBMIT", execution.ErrInvalidOrder, req.Type)
	}
	effTIF := req.TIF
	if effTIF == 0 {
		effTIF = execution.TIFDay
	}
	if effTIF != execution.TIFDay {
		return fmt.Errorf("%w: live KIS rejects unsupported tif %d before PRE_SUBMIT", execution.ErrInvalidOrder, effTIF)
	}
	if req.LocateID != "" {
		return fmt.Errorf("%w: live KIS rejects short locate orders before PRE_SUBMIT", execution.ErrInvalidOrder)
	}
	return nil
}

func livePendingBySymbol(r *liveRunner) map[string]int {
	out := make(map[string]int)
	if r == nil {
		return out
	}
	for _, e := range r.uniqueWALOrderEntries() {
		if e.Symbol != "" && isLiveOrderActiveAtVenue(e) {
			out[e.Symbol]++
		}
	}
	return out
}

func prepareLiveOrder(req execution.OrderRequest, approvalEpoch uint64, latestBar pit.MarketBar, nowUs timeline.UtcMicros, seq uint64) (execution.OrderRequest, error) {
	if err := isKISSupportedOrder(req); err != nil {
		return execution.OrderRequest{}, err
	}
	if req.TIF == 0 {
		req.TIF = execution.TIFDay
	}
	if req.ExpectedPrice.IsZero() && latestBar.RawClose.Ticks() > 0 {
		req.ExpectedPrice = latestBar.RawClose
	}
	if req.ExpectedPrice.IsZero() {
		return execution.OrderRequest{}, execution.ErrMissingReferencePrice
	}
	if req.Market == 0 && latestBar.Market != 0 {
		req.Market = latestBar.Market
	}
	if strings.TrimSpace(req.IntentID) == "" {
		base := req.ClientOrderID
		if base == "" {
			base = fmt.Sprintf("%s:%d", req.Symbol, req.Side)
		}
		req.IntentID = fmt.Sprintf("intent:%s", base)
	}
	req.ClientOrderID = fmt.Sprintf("%s:%d", req.IntentID, seq)
	req.ApprovalEpoch = approvalEpoch
	req.DecisionTime = timeline.NewDecisionTime(nowUs)
	return req, nil
}

func clampedLiveLedger(led *ledger.Ledger, availableCashTicks int64) *ledger.Ledger {
	cp := led.Clone()
	if availableCashTicks < 0 {
		availableCashTicks = 0
	}
	if availableCashTicks < cp.Cash.Ticks() {
		cp.Cash = fixed.NewCash(availableCashTicks)
	}
	return cp
}

type liveStrategyAdapter struct {
	strat engine.Strategy
	feed  *engine.LiveFeedState
}

func newLiveStrategyAdapter(strat engine.Strategy) *liveStrategyAdapter {
	return &liveStrategyAdapter{
		strat: strat,
		feed:  engine.NewLiveFeedState(),
	}
}

func (a *liveStrategyAdapter) Name() string { return a.strat.Name() }

func (a *liveStrategyAdapter) EvaluateCycle(
	led *ledger.Ledger,
	availableCashTicks int64,
	decision timeline.DecisionTime,
	date timeline.Date,
	facts []timeline.Fact,
	pendingBySym map[string]int,
) ([]execution.OrderRequest, error) {
	var eligible []timeline.Fact
	for _, f := range facts {
		if f.TS.Available.Micros() > decision.Micros() {
			continue
		}
		if err := a.feed.IngestFact(f); err != nil {
			return nil, err
		}
		eligible = append(eligible, f)
	}
	var stepFacts []timeline.Causal[timeline.Fact]
	if len(eligible) > 0 {
		tmpStream, err := timeline.NewStream(eligible)
		if err != nil {
			return nil, err
		}
		stepFacts = tmpStream.CausalSlice(decision)
	}
	clamped := clampedLiveLedger(led, availableCashTicks)
	return a.feed.InvokeStrategy(a.strat, clamped, decision, date, stepFacts, pendingBySym)
}

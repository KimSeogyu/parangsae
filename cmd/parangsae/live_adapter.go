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
	if strings.TrimSpace(req.Symbol) == "" || req.Symbol != strings.TrimSpace(req.Symbol) {
		return fmt.Errorf("%w: live KIS requires non-empty trimmed symbol", execution.ErrInvalidOrder)
	}
	if req.Side != ledger.SideBuy && req.Side != ledger.SideSell {
		return fmt.Errorf("%w: live KIS rejects invalid side %d before PRE_SUBMIT", execution.ErrInvalidOrder, req.Side)
	}
	if req.Qty.Ticks() <= 0 {
		return fmt.Errorf("%w: live KIS rejects non-positive qty %d before PRE_SUBMIT", execution.ErrInvalidOrder, req.Qty.Ticks())
	}
	if req.Type != execution.OrderMarket && req.Type != execution.OrderLimit {
		return fmt.Errorf("%w: live KIS rejects unsupported order type %d before PRE_SUBMIT", execution.ErrInvalidOrder, req.Type)
	}
	if req.Type == execution.OrderMarket && !req.LimitPrice.IsZero() {
		return fmt.Errorf("%w: live KIS rejects market order with limit price", execution.ErrInvalidOrder)
	}
	if req.Type == execution.OrderLimit && req.LimitPrice.Ticks() <= 0 {
		return fmt.Errorf("%w: live KIS rejects limit order without positive limit price", execution.ErrInvalidOrder)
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
	if req.ReduceOnly && req.Side == ledger.SideBuy {
		return fmt.Errorf("%w: live KIS rejects reduce-only buy order before PRE_SUBMIT", execution.ErrInvalidOrder)
	}
	return nil
}

func isValidLiveReferenceBar(bar pit.MarketBar, symbol string) bool {
	if bar.Symbol != "" && symbol != "" && bar.Symbol != symbol {
		return false
	}
	if !bar.VerifiedRaw || bar.IsHalted || bar.IsDelisted || bar.IsVITriggered || bar.Volume.IsZero() {
		return false
	}
	if bar.RawOpen.Ticks() <= 0 || bar.RawHigh.Ticks() <= 0 || bar.RawLow.Ticks() <= 0 || bar.RawClose.Ticks() <= 0 {
		return false
	}
	if bar.RawLow.Ticks() > bar.RawOpen.Ticks() || bar.RawLow.Ticks() > bar.RawClose.Ticks() ||
		bar.RawOpen.Ticks() > bar.RawHigh.Ticks() || bar.RawClose.Ticks() > bar.RawHigh.Ticks() {
		return false
	}
	return true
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
	hasBar := latestBar.Symbol != "" || !latestBar.Date.IsZero() || latestBar.RawClose.Ticks() > 0 || latestBar.IsHalted || latestBar.IsDelisted || latestBar.IsVITriggered
	if hasBar && !isValidLiveReferenceBar(latestBar, req.Symbol) {
		return execution.OrderRequest{}, fmt.Errorf("%w: latest bar for %s is halted, delisted, or unverified", execution.ErrInvalidOrder, req.Symbol)
	}
	if req.IntentID != strings.TrimSpace(req.IntentID) {
		return execution.OrderRequest{}, fmt.Errorf("%w: live KIS rejects untrimmed intent id %q", execution.ErrInvalidOrder, req.IntentID)
	}
	if req.ClientOrderID != strings.TrimSpace(req.ClientOrderID) {
		return execution.OrderRequest{}, fmt.Errorf("%w: live KIS rejects untrimmed client order id %q", execution.ErrInvalidOrder, req.ClientOrderID)
	}
	if req.ExpectedPrice.Ticks() < 0 {
		return execution.OrderRequest{}, fmt.Errorf("%w: live KIS rejects negative expected price", execution.ErrInvalidOrder)
	}
	if req.TIF == 0 {
		req.TIF = execution.TIFDay
	}
	if req.ExpectedPrice.IsZero() && isValidLiveReferenceBar(latestBar, req.Symbol) {
		req.ExpectedPrice = latestBar.RawClose
	}
	if req.ExpectedPrice.IsZero() {
		return execution.OrderRequest{}, execution.ErrMissingReferencePrice
	}
	if req.Market == 0 && latestBar.Market != 0 {
		req.Market = latestBar.Market
	}
	if req.IntentID == "" {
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
		if f.TS.Event.Micros() <= 0 || f.TS.Available.Micros() <= 0 {
			return nil, timeline.ErrInvalidTimestamp
		}
		if f.TS.Available.Micros() < f.TS.Event.Micros() {
			return nil, timeline.ErrAcausalTimestamp
		}
		if f.TS.Available.Micros() > decision.Micros() {
			continue
		}
		eligible = append(eligible, f)
	}
	if err := a.feed.IngestFacts(eligible); err != nil {
		return nil, err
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

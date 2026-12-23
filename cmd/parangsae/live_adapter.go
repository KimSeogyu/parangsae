package main

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liveOrderParams struct {
	approvalEpoch uint64
	latestBar     pit.MarketBar
	nowUs         timeline.UtcMicros
	seq           uint64
}

type liveEvalRequest struct {
	led                *ledger.Ledger
	availableCashTicks int64
	decision           timeline.DecisionTime
	date               timeline.Date
	facts              []timeline.Fact
	pendingBySym       map[string]int
}

func validateKISOrderCore(req execution.OrderRequest) error {
	if strings.TrimSpace(req.Symbol) == "" || req.Symbol != strings.TrimSpace(req.Symbol) {
		return fmt.Errorf("%w: live KIS requires non-empty trimmed symbol", execution.ErrInvalidOrder)
	}
	if req.Side != ledger.SideBuy && req.Side != ledger.SideSell {
		return fmt.Errorf("%w: live KIS rejects invalid side %d before PRE_SUBMIT", execution.ErrInvalidOrder, req.Side)
	}
	if req.Qty.Ticks() <= 0 {
		return fmt.Errorf("%w: live KIS rejects non-positive qty %d before PRE_SUBMIT", execution.ErrInvalidOrder, req.Qty.Ticks())
	}
	if req.LocateID != "" {
		return fmt.Errorf("%w: live KIS rejects short locate orders before PRE_SUBMIT", execution.ErrInvalidOrder)
	}
	if req.ReduceOnly && req.Side == ledger.SideBuy {
		return fmt.Errorf("%w: live KIS rejects reduce-only buy order before PRE_SUBMIT", execution.ErrInvalidOrder)
	}
	return nil
}

func validateKISOrderTypeAndTIF(req execution.OrderRequest) error {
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
	return nil
}

func isKISSupportedOrder(req execution.OrderRequest) error {
	if err := validateKISOrderCore(req); err != nil {
		return err
	}
	return validateKISOrderTypeAndTIF(req)
}

func isValidLiveBarOHLC(bar pit.MarketBar) bool {
	o, h, l, c := bar.RawOpen.Ticks(), bar.RawHigh.Ticks(), bar.RawLow.Ticks(), bar.RawClose.Ticks()
	if o <= 0 || h <= 0 || l <= 0 || c <= 0 {
		return false
	}
	return l <= o && l <= c && o <= h && c <= h
}

func isValidLiveReferenceBar(bar pit.MarketBar, symbol string) bool {
	if bar.Symbol != "" && symbol != "" && bar.Symbol != symbol {
		return false
	}
	if !bar.VerifiedRaw || bar.IsHalted || bar.IsDelisted || bar.IsVITriggered || bar.Volume.IsZero() {
		return false
	}
	return isValidLiveBarOHLC(bar)
}

func hasAnyBarField(bar pit.MarketBar) bool {
	return bar.Symbol != "" || !bar.Date.IsZero() || bar.RawClose.Ticks() > 0 ||
		bar.IsHalted || bar.IsDelisted || bar.IsVITriggered
}

func validateLiveOrderIDs(req execution.OrderRequest) error {
	if req.IntentID != strings.TrimSpace(req.IntentID) {
		return fmt.Errorf("%w: live KIS rejects untrimmed intent id %q", execution.ErrInvalidOrder, req.IntentID)
	}
	if req.ClientOrderID != strings.TrimSpace(req.ClientOrderID) {
		return fmt.Errorf("%w: live KIS rejects untrimmed client order id %q", execution.ErrInvalidOrder, req.ClientOrderID)
	}
	if req.ExpectedPrice.Ticks() < 0 {
		return fmt.Errorf("%w: live KIS rejects negative expected price", execution.ErrInvalidOrder)
	}
	return nil
}

func prepareLiveOrder(req execution.OrderRequest, params liveOrderParams) (execution.OrderRequest, error) {
	if err := isKISSupportedOrder(req); err != nil {
		return execution.OrderRequest{}, err
	}
	if hasAnyBarField(params.latestBar) && !isValidLiveReferenceBar(params.latestBar, req.Symbol) {
		return execution.OrderRequest{}, fmt.Errorf("%w: latest bar for %s is halted, delisted, or unverified", execution.ErrInvalidOrder, req.Symbol)
	}
	if err := validateLiveOrderIDs(req); err != nil {
		return execution.OrderRequest{}, err
	}
	if req.TIF == 0 {
		req.TIF = execution.TIFDay
	}
	if req.ExpectedPrice.IsZero() && isValidLiveReferenceBar(params.latestBar, req.Symbol) {
		req.ExpectedPrice = params.latestBar.RawClose
	}
	if req.ExpectedPrice.IsZero() {
		return execution.OrderRequest{}, execution.ErrMissingReferencePrice
	}
	if req.Market == 0 && params.latestBar.Market != 0 {
		req.Market = params.latestBar.Market
	}
	if req.IntentID == "" {
		base := req.ClientOrderID
		if base == "" {
			base = fmt.Sprintf("%s:%d", req.Symbol, req.Side)
		}
		req.IntentID = fmt.Sprintf("intent:%s", base)
	}
	req.ClientOrderID = fmt.Sprintf("%s:%d", req.IntentID, params.seq)
	req.ApprovalEpoch = params.approvalEpoch
	req.DecisionTime = timeline.NewDecisionTime(params.nowUs)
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

func filterEligibleFacts(facts []timeline.Fact, decision timeline.DecisionTime) ([]timeline.Fact, error) {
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
	return eligible, nil
}

func (a *liveStrategyAdapter) EvaluateCycle(req liveEvalRequest) ([]execution.OrderRequest, error) {
	eligible, err := filterEligibleFacts(req.facts, req.decision)
	if err != nil {
		return nil, err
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
		stepFacts = tmpStream.CausalSlice(req.decision)
	}
	clamped := clampedLiveLedger(req.led, req.availableCashTicks)
	return a.feed.InvokeStrategy(engine.InvokeRequest{
		Strategy:     a.strat,
		Ledger:       clamped,
		Decision:     req.decision,
		Date:         req.date,
		StepFacts:    stepFacts,
		PendingBySym: req.pendingBySym,
	})
}

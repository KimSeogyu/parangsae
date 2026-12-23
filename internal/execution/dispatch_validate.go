package execution

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (g *GuardedExecutor) validateDispatchLocked(local *ledger.Ledger, req OrderRequest) (fixed.Price, error) {
	if g.flags.Mode == ModeLive && !g.liveBootReconciled {
		return fixed.Price{}, ErrNotReconciled
	}
	if err := g.validateDispatchBasicsLocked(req); err != nil {
		return fixed.Price{}, err
	}
	if req.ApprovalEpoch != g.haltEpoch {
		return fixed.Price{}, fmt.Errorf("%w: approval=%d current=%d", ErrStaleApprovalEpoch, req.ApprovalEpoch, g.haltEpoch)
	}
	if err := g.entryGateLocked(req); err != nil {
		return fixed.Price{}, err
	}
	if req.ReduceOnly {
		if err := g.validateReduceOnlyLocked(local, req); err != nil {
			return fixed.Price{}, err
		}
	}
	refPrice, err := g.resolveDispatchRefPriceLocked(req)
	if err != nil {
		return fixed.Price{}, err
	}
	notional, err := fixed.CalcNotional(refPrice, req.Qty)
	if err != nil {
		return fixed.Price{}, err
	}
	if !req.ReduceOnly && g.flags.MaxOrderKRW.Ticks() > 0 && notional.Ticks() > g.flags.MaxOrderKRW.Ticks() {
		return fixed.Price{}, fmt.Errorf("%w: notional=%d cap=%d", ErrOrderNotionalCap, notional.Ticks(), g.flags.MaxOrderKRW.Ticks())
	}
	return refPrice, nil
}

func (g *GuardedExecutor) entryGateLocked(req OrderRequest) error {
	if req.ReduceOnly {
		return nil
	}
	if g.halted {
		return ErrHalted
	}
	if g.statusUnconfirmed {
		return ErrStatusUnconfirmed
	}
	return nil
}

func (g *GuardedExecutor) validateDispatchBasicsLocked(req OrderRequest) error {
	cidTrim := strings.TrimSpace(req.ClientOrderID)
	if cidTrim == "" {
		return ErrEmptyClientOrderID
	}
	if req.ClientOrderID != cidTrim {
		return fmt.Errorf("%w: untrimmed client order id %q", ErrInvalidOrder, req.ClientOrderID)
	}
	if req.IntentID != strings.TrimSpace(req.IntentID) {
		return fmt.Errorf("%w: untrimmed intent id %q", ErrInvalidOrder, req.IntentID)
	}
	if _, exists := g.orders[req.ClientOrderID]; exists || (g.wal != nil && g.wal.Has(req.ClientOrderID)) {
		return fmt.Errorf("%w: %s", ErrDuplicateOrder, req.ClientOrderID)
	}
	if err := validateDispatchOrderTerms(req); err != nil {
		return err
	}
	return nil
}

func validateDispatchOrderTerms(req OrderRequest) error {
	if strings.TrimSpace(req.Symbol) == "" || req.Symbol != strings.TrimSpace(req.Symbol) {
		return fmt.Errorf("%w: invalid symbol %q", ErrInvalidOrder, req.Symbol)
	}
	if !isValidDispatchTIF(req.TIF) {
		return fmt.Errorf("%w: invalid time-in-force %d", ErrInvalidOrder, req.TIF)
	}
	if hasNegativeOrderPriceOrCost(req) {
		return fmt.Errorf("%w: negative order price or cost", ErrInvalidOrder)
	}
	if req.Side != ledger.SideBuy && req.Side != ledger.SideSell {
		return fmt.Errorf("%w: invalid side %d", ErrInvalidOrder, req.Side)
	}
	if req.Qty.Ticks() <= 0 {
		return fmt.Errorf("%w: non-positive qty", ErrInvalidOrder)
	}
	if req.Market != instrument.MarketUS && req.Qty.Ticks()%fixed.Scale != 0 {
		return fmt.Errorf("%w: fractional KRX qty %d", ErrInvalidOrder, req.Qty.Ticks())
	}
	return nil
}

func isValidDispatchTIF(tif TimeInForce) bool {
	return tif == 0 || tif == TIFDay || tif == TIFGTC || tif == TIFMOO || tif == TIFMOC
}

func hasNegativeOrderPriceOrCost(req OrderRequest) bool {
	return req.ExpectedPrice.Ticks() < 0 || req.LimitPrice.Ticks() < 0 || req.StopPrice.Ticks() < 0 || req.ExpectedCost.Ticks() < 0
}

func (g *GuardedExecutor) validateReduceOnlyLocked(local *ledger.Ledger, req OrderRequest) error {
	if local == nil {
		return fmt.Errorf("%w: nil local ledger", ErrReduceOnlyViolation)
	}
	if g.hasUnknownOrderLocked() {
		return fmt.Errorf("%w: unresolved Unknown order exposure", ErrReduceOnlyViolation)
	}
	if g.foreignOpen {
		return fmt.Errorf("%w: foreign open order exposure", ErrReduceOnlyViolation)
	}
	if req.Side != ledger.SideSell {
		return fmt.Errorf("%w: reduce-only order must be sell", ErrReduceOnlyViolation)
	}
	workingSellRem, err := g.workingSellRemainingLocked(req.Symbol)
	if err != nil {
		return err
	}
	var localPosTicks int64
	if pos := local.Positions[req.Symbol]; pos != nil {
		localPosTicks = pos.Qty.Ticks()
	}
	availTicks := localPosTicks - workingSellRem
	if availTicks <= 0 || req.Qty.Ticks() > availTicks {
		return fmt.Errorf("%w: qty=%d exceeds reducible=%d", ErrReduceOnlyViolation, req.Qty.Ticks(), availTicks)
	}
	return nil
}

func (g *GuardedExecutor) workingSellRemainingLocked(symbol string) (int64, error) {
	var workingSellRem int64
	for _, e := range g.orders {
		if e.Symbol != symbol || !isOpenAtVenueLocal(e) {
			continue
		}
		if e.Side == ledger.SideBuy {
			return 0, fmt.Errorf("%w: working buy order exists on %s", ErrReduceOnlyViolation, symbol)
		}
		rem := e.OrderQty.Ticks() - e.FilledQty.Ticks()
		if rem <= 0 {
			continue
		}
		var err error
		workingSellRem, err = fixed.CheckedAdd(workingSellRem, rem)
		if err != nil {
			return 0, err
		}
	}
	return workingSellRem, nil
}

func (g *GuardedExecutor) resolveDispatchRefPriceLocked(req OrderRequest) (fixed.Price, error) {
	effMarket := req.Market
	if effMarket == 0 {
		effMarket = instrument.MarketKRXKOSPI
	}
	effDate := req.Date
	if effDate.IsZero() {
		effDate = timeline.DateFromKSTMicros(g.nowMicrosLocked())
	}
	isKRXExch := instrument.IsKRXExchangeMarket(effMarket)
	switch req.Type {
	case OrderLimit:
		return resolveLimitRefPrice(req, effMarket, effDate, isKRXExch)
	case OrderStop:
		return resolveStopRefPrice(req, effMarket, effDate, isKRXExch)
	case OrderStopLimit:
		return resolveStopLimitRefPrice(req, effMarket, effDate, isKRXExch)
	case OrderMarket:
		return resolveMarketRefPrice(req)
	default:
		return fixed.Price{}, fmt.Errorf("%w: unknown order type %d", ErrInvalidOrder, req.Type)
	}
}

func resolveLimitRefPrice(req OrderRequest, effMarket instrument.Market, effDate timeline.Date, isKRXExch bool) (fixed.Price, error) {
	if req.TIF == TIFMOO || req.TIF == TIFMOC {
		return fixed.Price{}, fmt.Errorf("%w: auction tif requires market order", ErrInvalidOrder)
	}
	if !req.StopPrice.IsZero() {
		return fixed.Price{}, fmt.Errorf("%w: limit order must not set stop price", ErrInvalidOrder)
	}
	if req.LimitPrice.Ticks() <= 0 {
		return fixed.Price{}, fmt.Errorf("%w: limit order requires positive limit price", ErrInvalidOrder)
	}
	if isKRXExch && !instrument.IsOnKRXTickGrid(req.LimitPrice, effMarket, effDate) {
		return fixed.Price{}, fmt.Errorf("%w: limit price %d off KRX tick grid", ErrInvalidOrder, req.LimitPrice.Ticks())
	}
	return maxPrice(req.LimitPrice, req.ExpectedPrice), nil
}

func resolveStopRefPrice(req OrderRequest, effMarket instrument.Market, effDate timeline.Date, isKRXExch bool) (fixed.Price, error) {
	if req.TIF == TIFMOO || req.TIF == TIFMOC {
		return fixed.Price{}, fmt.Errorf("%w: auction tif requires market order", ErrInvalidOrder)
	}
	if !req.LimitPrice.IsZero() {
		return fixed.Price{}, fmt.Errorf("%w: stop order must not set limit price", ErrInvalidOrder)
	}
	if req.StopPrice.Ticks() <= 0 {
		return fixed.Price{}, fmt.Errorf("%w: stop order requires positive stop price", ErrInvalidOrder)
	}
	if isKRXExch && !instrument.IsOnKRXTickGrid(req.StopPrice, effMarket, effDate) {
		return fixed.Price{}, fmt.Errorf("%w: stop price %d off KRX tick grid", ErrInvalidOrder, req.StopPrice.Ticks())
	}
	return maxPrice(req.StopPrice, req.ExpectedPrice), nil
}

func resolveStopLimitRefPrice(req OrderRequest, effMarket instrument.Market, effDate timeline.Date, isKRXExch bool) (fixed.Price, error) {
	if req.TIF == TIFMOO || req.TIF == TIFMOC {
		return fixed.Price{}, fmt.Errorf("%w: auction tif requires market order", ErrInvalidOrder)
	}
	if req.StopPrice.Ticks() <= 0 || req.LimitPrice.Ticks() <= 0 {
		return fixed.Price{}, fmt.Errorf("%w: stop-limit order requires positive stop and limit prices", ErrInvalidOrder)
	}
	if isKRXExch && !instrument.IsOnKRXTickGrid(req.StopPrice, effMarket, effDate) {
		return fixed.Price{}, fmt.Errorf("%w: stop price %d off KRX tick grid", ErrInvalidOrder, req.StopPrice.Ticks())
	}
	if isKRXExch && !instrument.IsOnKRXTickGrid(req.LimitPrice, effMarket, effDate) {
		return fixed.Price{}, fmt.Errorf("%w: limit price %d off KRX tick grid", ErrInvalidOrder, req.LimitPrice.Ticks())
	}
	return maxPrice(maxPrice(req.LimitPrice, req.StopPrice), req.ExpectedPrice), nil
}

func resolveMarketRefPrice(req OrderRequest) (fixed.Price, error) {
	if !req.LimitPrice.IsZero() {
		return fixed.Price{}, fmt.Errorf("%w: market order must not set limit price", ErrInvalidOrder)
	}
	if !req.StopPrice.IsZero() {
		return fixed.Price{}, fmt.Errorf("%w: market order must not set stop price", ErrInvalidOrder)
	}
	if req.ExpectedPrice.Ticks() <= 0 {
		return fixed.Price{}, ErrMissingReferencePrice
	}
	return req.ExpectedPrice, nil
}

func maxPrice(a, b fixed.Price) fixed.Price {
	if b.Ticks() > a.Ticks() {
		return b
	}
	return a
}

type intentScan struct {
	filledSum       int64
	nextAttempt     int
	unsentRetryPrev *OrderEntry
}

func (g *GuardedExecutor) scanIntentOrdersLocked(intentID string) (intentScan, error) {
	var scan intentScan
	for _, e := range g.orders {
		if e.IntentID != intentID {
			continue
		}
		if e.State == StateUnknown || isOpenAtVenueLocal(e) {
			return intentScan{}, fmt.Errorf("%w: intent %s active order %s (%s)", ErrIntentConflict, intentID, e.ClientOrderID, e.State)
		}
		if e.State == StatePendingNew && !e.Sent {
			scan.unsentRetryPrev = e
		}
		if consumed := attemptsConsumed(e); consumed > scan.nextAttempt {
			scan.nextAttempt = consumed
		}
		var err error
		scan.filledSum, err = fixed.CheckedAdd(scan.filledSum, e.FilledQty.Ticks())
		if err != nil {
			return intentScan{}, err
		}
	}
	return scan, nil
}

func (g *GuardedExecutor) resolveIntentAttemptLocked(req OrderRequest) (int, *OrderEntry, error) {
	if strings.TrimSpace(req.IntentID) == "" {
		return 0, nil, nil
	}
	scan, err := g.scanIntentOrdersLocked(req.IntentID)
	if err != nil {
		return 0, nil, err
	}
	if err := g.checkIntentApprovedQtyLocked(req, scan.filledSum); err != nil {
		return 0, nil, err
	}
	attempt := nextIntentAttempt(scan.unsentRetryPrev, scan.nextAttempt)
	if attempt >= g.maxAttempts {
		return 0, nil, fmt.Errorf("%w: intent %s attempt %d exhausted max=%d", ErrIntentConflict, req.IntentID, attempt, g.maxAttempts)
	}
	return attempt, scan.unsentRetryPrev, nil
}

func (g *GuardedExecutor) checkIntentApprovedQtyLocked(req OrderRequest, intentFilledSum int64) error {
	approvedTicks := g.intentApproved[req.IntentID]
	if approvedTicks == 0 {
		approvedTicks = req.Qty.Ticks()
	}
	totalWithNew, err := fixed.CheckedAdd(intentFilledSum, req.Qty.Ticks())
	if err != nil {
		return err
	}
	if totalWithNew > approvedTicks {
		return fmt.Errorf("%w: intent %s fills+qty=%d exceeds approved=%d", ErrIntentConflict, req.IntentID, totalWithNew, approvedTicks)
	}
	return nil
}

func nextIntentAttempt(unsentRetryPrev *OrderEntry, nextAttempt int) int {
	if unsentRetryPrev != nil {
		return unsentRetryPrev.Attempt
	}
	return nextAttempt
}

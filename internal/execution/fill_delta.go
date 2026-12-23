package execution

import (
	"context"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type fillDeltaResult struct {
	deltaQty       fixed.Qty
	deltaNotional  fixed.Notional
	slicePx        fixed.Price
	newCumNotional fixed.Notional
	effAvgPx       fixed.Price
}

func computeFillDelta(entry *OrderEntry, newCumQty fixed.Qty, repAvgPx fixed.Price, repCumNotional fixed.Notional) (fillDeltaResult, error) {
	if entry == nil || newCumQty.Ticks() <= entry.FilledQty.Ticks() {
		return fillDeltaResult{}, ErrPayloadInvalid
	}
	deltaQtyTicks, err := fixed.CheckedSub(newCumQty.Ticks(), entry.FilledQty.Ticks())
	if err != nil || deltaQtyTicks <= 0 {
		return fillDeltaResult{}, ErrPayloadInvalid
	}
	deltaQty, err := fixed.NewQty(deltaQtyTicks)
	if err != nil {
		return fillDeltaResult{}, err
	}
	prevNotional, err := existingFilledNotional(entry)
	if err != nil {
		return fillDeltaResult{}, err
	}
	effAvgPx, newCumNotional, err := resolveCumFillMetrics(newCumQty, repAvgPx, repCumNotional)
	if err != nil {
		return fillDeltaResult{}, err
	}
	if newCumNotional.Ticks() <= prevNotional.Ticks() {
		return fillDeltaResult{}, ErrPayloadInvalid
	}
	deltaNotionalTicks, err := fixed.CheckedSub(newCumNotional.Ticks(), prevNotional.Ticks())
	if err != nil || deltaNotionalTicks <= 0 {
		return fillDeltaResult{}, ErrPayloadInvalid
	}
	deltaNotional, err := fixed.NewNotional(deltaNotionalTicks)
	if err != nil {
		return fillDeltaResult{}, err
	}
	slicePx, err := calcSlicePrice(deltaNotional, deltaQty)
	if err != nil {
		return fillDeltaResult{}, err
	}
	return fillDeltaResult{
		deltaQty:       deltaQty,
		deltaNotional:  deltaNotional,
		slicePx:        slicePx,
		newCumNotional: newCumNotional,
		effAvgPx:       effAvgPx,
	}, nil
}

func existingFilledNotional(entry *OrderEntry) (fixed.Notional, error) {
	if entry.FilledNotional.Ticks() != 0 {
		return entry.FilledNotional, nil
	}
	if entry.FilledQty.Ticks() > 0 && entry.AvgFillPrice.Ticks() > 0 {
		return fixed.CalcNotional(entry.AvgFillPrice, entry.FilledQty)
	}
	return fixed.Notional{}, nil
}

func resolveCumFillMetrics(newCumQty fixed.Qty, repAvgPx fixed.Price, repCumNotional fixed.Notional) (fixed.Price, fixed.Notional, error) {
	effAvgPx := repAvgPx
	if effAvgPx.IsZero() && repCumNotional.Ticks() > 0 {
		avgTicks, err := fixed.MulDivTrunc(repCumNotional.Ticks(), fixed.Scale, newCumQty.Ticks())
		if err != nil {
			return fixed.Price{}, fixed.Notional{}, err
		}
		effAvgPx, err = fixed.NewPrice(avgTicks)
		if err != nil {
			return fixed.Price{}, fixed.Notional{}, err
		}
	}
	newCumNotional := repCumNotional
	if newCumNotional.Ticks() == 0 && effAvgPx.Ticks() > 0 {
		var err error
		newCumNotional, err = fixed.CalcNotional(effAvgPx, newCumQty)
		if err != nil {
			return fixed.Price{}, fixed.Notional{}, err
		}
	}
	return effAvgPx, newCumNotional, nil
}

func calcSlicePrice(deltaNotional fixed.Notional, deltaQty fixed.Qty) (fixed.Price, error) {
	if deltaNotional.Ticks() <= 0 {
		return fixed.Price{}, nil
	}
	ticks, err := fixed.MulDivTrunc(deltaNotional.Ticks(), fixed.Scale, deltaQty.Ticks())
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.NewPrice(ticks)
}

type residualInput struct {
	clientOrderID string
	symbol        string
	side          ledger.Side
	expectedPrice fixed.Price
	actualPrice   fixed.Price
	expectedCost  fixed.Notional
	fee           fixed.Notional
	tax           fixed.Notional
}

func (g *GuardedExecutor) recordResidualLocked(in residualInput) {
	actualCost, err := fixed.CheckedAdd(in.fee.Ticks(), in.tax.Ticks())
	if err != nil {
		return
	}
	priceDiff, err := fixed.CheckedSub(in.actualPrice.Ticks(), in.expectedPrice.Ticks())
	if err != nil {
		return
	}
	costDiff, err := fixed.CheckedSub(actualCost, in.expectedCost.Ticks())
	if err != nil {
		return
	}
	g.residuals = append(g.residuals, ResidualRecord{
		ClientOrderID:  in.clientOrderID,
		Symbol:         in.symbol,
		Side:           uint8(in.side),
		ExpectedTicks:  in.expectedPrice.Ticks(),
		ActualTicks:    in.actualPrice.Ticks(),
		PriceDiffTicks: priceDiff,
		ExpectedCost:   in.expectedCost.Ticks(),
		ActualCost:     actualCost,
		CostDiffTicks:  costDiff,
	})
}

type preparedOrderQuery struct {
	clientOrderID string
	orgNo         string
	ordID         string
	date          timeline.Date
	useUnattr     bool
	unattr        UnattributedOrderQuery
}

func (g *GuardedExecutor) isBrokerOrderIDBoundToOtherLocked(selfCID, brokerOrderID string) bool {
	bid := strings.TrimSpace(brokerOrderID)
	if bid == "" {
		return false
	}
	for cid, oe := range g.orders {
		if cid != selfCID && oe != nil && strings.TrimSpace(oe.BrokerOrderID) == bid {
			return true
		}
	}
	return false
}

func (g *GuardedExecutor) prepareOrderQueryLocked(e *OrderEntry, date timeline.Date) preparedOrderQuery {
	qDate := date
	if qDate.IsZero() && e.SentAtMicros > 0 {
		qDate = timeline.DateFromKSTMicros(e.SentAtMicros)
	}
	orgNo := strings.TrimSpace(e.BrokerOrgNo)
	ordID := strings.TrimSpace(e.BrokerOrderID)
	pq := preparedOrderQuery{
		clientOrderID: e.ClientOrderID,
		orgNo:         orgNo,
		ordID:         ordID,
		date:          qDate,
	}
	if ordID != "" {
		return pq
	}
	if _, ok := g.port.(UnattributedOrderPort); !ok {
		return pq
	}
	pq.useUnattr = true
	pq.unattr = UnattributedOrderQuery{
		ClientOrderID:         e.ClientOrderID,
		Symbol:                e.Symbol,
		Side:                  e.Side,
		OrderQty:              e.OrderQty,
		SentAtMicros:          e.SentAtMicros,
		Date:                  qDate,
		ExcludeBrokerOrderIDs: g.boundBrokerOrderIDsLocked(),
	}
	return pq
}

func (g *GuardedExecutor) boundBrokerOrderIDsLocked() map[string]bool {
	excl := make(map[string]bool)
	for _, oe := range g.orders {
		if oe == nil {
			continue
		}
		if bid := strings.TrimSpace(oe.BrokerOrderID); bid != "" {
			excl[bid] = true
		}
	}
	return excl
}

func (g *GuardedExecutor) executeOrderQuery(ctx context.Context, pq preparedOrderQuery) (OrderReport, error) {
	if pq.useUnattr {
		if uPort, ok := g.port.(UnattributedOrderPort); ok {
			return uPort.QueryUnattributedOrder(ctx, pq.unattr)
		}
	}
	return g.port.QueryOrder(ctx, QueryOrderRequest{
		ClientOrderID: pq.clientOrderID,
		BrokerOrgNo:   pq.orgNo,
		BrokerOrderID: pq.ordID,
		Date:          pq.date,
	})
}

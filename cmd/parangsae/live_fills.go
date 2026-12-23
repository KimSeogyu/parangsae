package main

import (
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type exactFillRequest struct {
	fillDate       timeline.Date
	settleDate     timeline.Date
	symbol         string
	side           ledger.Side
	qty            fixed.Qty
	fillPx         fixed.Price
	targetNotional fixed.Notional
	fee            fixed.Notional
	tax            fixed.Notional
}

func (req exactFillRequest) singleEvent(px fixed.Price) []ledger.FillEvent {
	return []ledger.FillEvent{{
		Date: req.fillDate, SettleDate: req.settleDate, Symbol: req.symbol,
		Side: req.side, Qty: req.qty, Price: px, Fee: req.fee, Tax: req.tax,
	}}
}

func splitExactNotionalEvents(req exactFillRequest, basePx fixed.Price) ([]ledger.FillEvent, error) {
	q1, err := fixed.QtyFromInt(req.qty.WholeInt() - 1)
	if err != nil {
		return nil, err
	}
	n1, err := fixed.CalcNotional(basePx, q1)
	if err != nil {
		return nil, err
	}
	remTicks, err := fixed.CheckedSub(req.targetNotional.Ticks(), n1.Ticks())
	if err != nil {
		return nil, err
	}
	p2, err := fixed.NewPrice(remTicks)
	if err != nil {
		return nil, err
	}
	q2, err := fixed.QtyFromInt(1)
	if err != nil {
		return nil, err
	}
	zeroNotional, _ := fixed.NewNotional(0)
	return []ledger.FillEvent{
		{Date: req.fillDate, SettleDate: req.settleDate, Symbol: req.symbol, Side: req.side, Qty: q1, Price: basePx, Fee: zeroNotional, Tax: zeroNotional},
		{Date: req.fillDate, SettleDate: req.settleDate, Symbol: req.symbol, Side: req.side, Qty: q2, Price: p2, Fee: req.fee, Tax: req.tax},
	}, nil
}

func buildExactNotionalFillEvents(req exactFillRequest) ([]ledger.FillEvent, error) {
	if req.qty.IsZero() {
		return nil, nil
	}
	fillPx := req.fillPx
	if fillPx.IsZero() && req.targetNotional.Ticks() > 0 {
		pxTicks, err := fixed.MulDivTrunc(req.targetNotional.Ticks(), fixed.Scale, req.qty.Ticks())
		if err != nil {
			return nil, err
		}
		if fillPx, err = fixed.NewPrice(pxTicks); err != nil {
			return nil, err
		}
	}
	if req.targetNotional.Ticks() <= 0 || req.qty.WholeInt() < 2 || req.qty.Ticks()%fixed.Scale != 0 {
		return req.singleEvent(fillPx), nil
	}
	singleNotional, err := fixed.CalcNotional(fillPx, req.qty)
	if err != nil {
		return nil, err
	}
	if singleNotional == req.targetNotional {
		return req.singleEvent(fillPx), nil
	}
	baseTicks, err := fixed.MulDivTrunc(req.targetNotional.Ticks(), fixed.Scale, req.qty.Ticks())
	if err != nil {
		return nil, err
	}
	basePx, err := fixed.NewPrice(baseTicks)
	if err != nil {
		return nil, err
	}
	singleBase, err := fixed.CalcNotional(basePx, req.qty)
	if err != nil {
		return nil, err
	}
	if singleBase == req.targetNotional {
		return req.singleEvent(basePx), nil
	}
	return splitExactNotionalEvents(req, basePx)
}

func (r *liveRunner) recordFillEventsAndLoss(fillDate timeline.Date, clientOrderID string, events []ledger.FillEvent, applied liveAppliedFill) error {
	if len(events) == 0 {
		return nil
	}
	prevRealizedTicks := r.led.RealizedPnL.Ticks()
	snap := r.led.Clone()
	var totalCostTicks int64
	for _, ev := range events {
		if err := bookConfirmedFill(r.led, ev); err != nil {
			r.led = snap
			r.logger.Error("apply fill to local ledger failed", "client_order_id", clientOrderID, "err", err)
			return err
		}
		cTicks, cErr := fixed.CheckedAdd(ev.Fee.Ticks(), ev.Tax.Ticks())
		if cErr != nil {
			r.led = snap
			return cErr
		}
		if totalCostTicks, cErr = fixed.CheckedAdd(totalCostTicks, cTicks); cErr != nil {
			r.led = snap
			return cErr
		}
	}
	if err := r.state.addAppliedFill(clientOrderID, applied); err != nil {
		r.led = snap
		return err
	}
	r.updateStateAfterFill(events[len(events)-1])
	if err := r.recordDailyLossDelta(fillDate, clientOrderID, prevRealizedTicks, totalCostTicks); err != nil {
		return err
	}
	if err := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); err != nil {
		r.logger.Error("persist ledger snapshot after fill failed", "client_order_id", clientOrderID, "err", err)
		return err
	}
	return nil
}

func (r *liveRunner) updateStateAfterFill(lastEv ledger.FillEvent) {
	if lastEv.Side == ledger.SideBuy {
		r.state.markAllSymbolOffersFilled(lastEv.Symbol)
		return
	}
	if lastEv.Side == ledger.SideSell && livePosQty(r.led, lastEv.Symbol).IsZero() && !r.hasActiveSymbolOrder(lastEv.Symbol) {
		r.state.markAllSymbolOffersFilled(lastEv.Symbol)
		r.state.bumpExitEpoch(lastEv.Symbol)
		r.clearSymbolTarget(lastEv.Symbol)
	}
}

func (r *liveRunner) recordDailyLossDelta(fillDate timeline.Date, clientOrderID string, prevRealizedTicks, totalCostTicks int64) error {
	pnlDelta, err := fixed.CheckedSub(r.led.RealizedPnL.Ticks(), prevRealizedTicks)
	if err != nil {
		return err
	}
	if pnlDelta, err = fixed.CheckedSub(pnlDelta, totalCostTicks); err != nil {
		return err
	}
	if pnlDelta >= 0 {
		return nil
	}
	bookedTicks, err := fixed.CheckedSub(r.state.bookedLoss[fillDate.ISO()], pnlDelta)
	if err != nil {
		return err
	}
	r.state.bookedLoss[fillDate.ISO()] = bookedTicks
	unloggedTicks, err := fixed.CheckedSub(bookedTicks, r.guard.DailyLoss(fillDate).Ticks())
	if err != nil || unloggedTicks <= 0 {
		return err
	}
	if lErr := r.guard.AddDailyLoss(fillDate, fixed.NewCash(unloggedTicks)); lErr != nil {
		r.logger.Error("record daily loss failed", "client_order_id", clientOrderID, "err", lErr)
		return lErr
	}
	return nil
}

func (r *liveRunner) recordFillAndLoss(fillDate timeline.Date, clientOrderID string, ev ledger.FillEvent) error {
	notional, err := fixed.CalcNotional(ev.Price, ev.Qty)
	if err != nil {
		return err
	}
	return r.recordFillEventsAndLoss(fillDate, clientOrderID, []ledger.FillEvent{ev}, liveAppliedFill{qtyTicks: ev.Qty.Ticks(), notionalTicks: notional.Ticks()})
}

func (r *liveRunner) applyDispatchedFill(todayDate timeline.Date, ord execution.OrderRequest, rep execution.OrderReport) error {
	fillPx := rep.AvgFillPrice
	if fillPx.IsZero() {
		fillPx = ord.ExpectedPrice
	}
	settleDate := instrument.AddKRXTradingDays(todayDate, 2)
	if ord.Market == instrument.MarketUS {
		settleDate = instrument.AddNYSETradingDays(todayDate, 1)
	}
	events, err := buildExactNotionalFillEvents(exactFillRequest{
		fillDate: todayDate, settleDate: settleDate, symbol: ord.Symbol, side: ord.Side,
		qty: rep.FilledQty, fillPx: fillPx, targetNotional: rep.CumFillNotional, fee: rep.Fee, tax: rep.Tax,
	})
	if err != nil {
		return err
	}
	appliedNotional := rep.CumFillNotional
	if appliedNotional.Ticks() <= 0 {
		if appliedNotional, err = fixed.CalcNotional(fillPx, rep.FilledQty); err != nil {
			return err
		}
	}
	return r.recordFillEventsAndLoss(todayDate, ord.ClientOrderID, events, liveAppliedFill{qtyTicks: rep.FilledQty.Ticks(), notionalTicks: appliedNotional.Ticks()})
}

func resolveDeltaFillPrice(delta execution.FillDelta, ordEntry execution.OrderEntry, hasOrd bool) (fixed.Price, error) {
	fillPx := delta.FillPrice
	if fillPx.IsZero() && delta.DeltaNotional.Ticks() > 0 {
		pxTicks, err := fixed.MulDivTrunc(delta.DeltaNotional.Ticks(), fixed.Scale, delta.DeltaQty.Ticks())
		if err != nil {
			return fixed.Price{}, err
		}
		return fixed.NewPrice(pxTicks)
	}
	if fillPx.IsZero() && hasOrd {
		fillPx = ordEntry.ExpectedPrice
		if fillPx.IsZero() {
			fillPx = ordEntry.RefPrice
		}
	}
	return fillPx, nil
}

func (r *liveRunner) applyFillDelta(todayDate timeline.Date, delta execution.FillDelta) error {
	if delta.DeltaQty.IsZero() {
		return nil
	}
	ordEntry, hasOrd := r.guard.Order(delta.ClientOrderID)
	fillDate := todayDate
	if hasOrd && ordEntry.SentAtMicros > 0 {
		if sd := timeline.DateFromKSTMicros(ordEntry.SentAtMicros); !sd.IsZero() {
			fillDate = sd
		}
	}
	effMarket := r.resolveDeltaMarket(delta, ordEntry, hasOrd)
	fillPx, err := resolveDeltaFillPrice(delta, ordEntry, hasOrd)
	if err != nil {
		return err
	}
	settleDate := instrument.AddKRXTradingDays(fillDate, 2)
	if effMarket == instrument.MarketUS {
		settleDate = instrument.AddNYSETradingDays(fillDate, 1)
	}
	deltaNotional := delta.DeltaNotional
	if deltaNotional.Ticks() <= 0 {
		if deltaNotional, err = fixed.CalcNotional(fillPx, delta.DeltaQty); err != nil {
			return err
		}
	}
	costs, err := computeDeltaCosts(deltaCostRequest{
		side: delta.Side, notional: deltaNotional, priorNotionalTicks: r.state.appliedFills[delta.ClientOrderID].notionalTicks,
		market: effMarket, settleDate: settleDate,
	})
	if err != nil {
		return err
	}
	events, err := buildExactNotionalFillEvents(exactFillRequest{
		fillDate: fillDate, settleDate: settleDate, symbol: delta.Symbol, side: delta.Side,
		qty: delta.DeltaQty, fillPx: fillPx, targetNotional: deltaNotional, fee: costs.fee, tax: costs.tax,
	})
	if err != nil {
		return err
	}
	return r.recordFillEventsAndLoss(fillDate, delta.ClientOrderID, events, liveAppliedFill{qtyTicks: delta.DeltaQty.Ticks(), notionalTicks: deltaNotional.Ticks(), costSlackTicks: costs.slackTicks})
}

func (r *liveRunner) resolveDeltaMarket(delta execution.FillDelta, ordEntry execution.OrderEntry, hasOrd bool) instrument.Market {
	if delta.Market != 0 {
		return delta.Market
	}
	if hasOrd && ordEntry.Market != 0 {
		return ordEntry.Market
	}
	if m := r.state.symbolMarket[delta.Symbol]; m != 0 {
		return m
	}
	return instrument.MarketKRXKOSPI
}

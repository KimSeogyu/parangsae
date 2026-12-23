package engine

import (
	"errors"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type orderCommit struct {
	dt       timeline.DecisionTime
	po       pendingOrder
	bar      pit.MarketBar
	ec       execOrderCtx
	ev       ledger.FillEvent
	notional fixed.Notional
}

type execQtyResolution struct {
	qty         fixed.Qty
	partial     bool
	capExceeded bool
}

func (rs *runState) resolveExecQty(po pendingOrder, bar pit.MarketBar, capKey barCapKey) (execQtyResolution, error) {
	if rs.isETFLPLiquidityExempt(bar) {
		return execQtyResolution{qty: po.req.Qty}, nil
	}
	availCap, err := rs.calcBarAvailCap(bar, capKey)
	if err != nil {
		return execQtyResolution{}, err
	}
	if availCap <= 0 {
		return execQtyResolution{capExceeded: true}, nil
	}
	if po.req.Qty.Ticks() <= availCap {
		return execQtyResolution{qty: po.req.Qty}, nil
	}
	if po.req.TIF == execution.TIFFOK {
		return execQtyResolution{capExceeded: true}, nil
	}
	eq, err := fixed.NewQty(availCap)
	if err != nil {
		return execQtyResolution{}, err
	}
	return execQtyResolution{qty: eq, partial: true}, nil
}

func (rs *runState) checkShortRules(po pendingOrder, bar pit.MarketBar, uptickBasePx fixed.Price) string {
	if !rs.cfg.AllowShort {
		return "short_disabled"
	}
	if po.req.LocateID == "" {
		return "locate_required"
	}
	if !isKRXMarket(bar.Market) {
		return ""
	}
	refPrevClose := bar.PrevClose
	if refPrevClose.IsZero() && rs.preCloseMarks != nil {
		refPrevClose = rs.preCloseMarks[bar.Symbol]
	}
	if refPrevClose.IsZero() || uptickBasePx.Ticks() < refPrevClose.Ticks() {
		return "uptick_rule_violation"
	}
	return ""
}

func (rs *runState) checkShortMargin(po pendingOrder, ev ledger.FillEvent) (string, error) {
	return rs.checkShortMarginOn(rs.led, po, ev)
}

func (rs *runState) checkShortMarginOn(baseLed *ledger.Ledger, po pendingOrder, ev ledger.FillEvent) (string, error) {
	simLed := baseLed.Clone()
	if err := simLed.ApplyFill(ev); err != nil {
		return err.Error(), nil
	}
	baseMarks := rs.res.Marks
	if po.req.TIF != execution.TIFMOC && rs.openMarks != nil {
		baseMarks = rs.openMarks
	}
	collMarks := make(map[string]fixed.Price, len(baseMarks)+1)
	for k, v := range baseMarks {
		collMarks[k] = v
	}
	collMarks[po.req.Symbol] = ev.Price
	eqAfter, err := simLed.Equity(collMarks)
	if err != nil {
		return "", err
	}
	reqColl, err := simLed.ShortCollateralRequired(collMarks, rs.effCollateralBps)
	if err != nil {
		return "", err
	}
	if eqAfter.Ticks() < reqColl.Ticks() {
		return ledger.ErrInsufficientMargin.Error(), nil
	}
	return "", nil
}

func (rs *runState) buildOrderFillEvent(po pendingOrder, bar pit.MarketBar, ec execOrderCtx) (ledger.FillEvent, fixed.Notional, error) {
	return rs.buildOrderFillEventOn(rs.led, po, bar, ec)
}

func (rs *runState) buildOrderFillEventOn(led *ledger.Ledger, po pendingOrder, bar pit.MarketBar, ec execOrderCtx) (ledger.FillEvent, fixed.Notional, error) {
	isBuy := po.req.Side == ledger.SideBuy
	notional, err := calcFillNotional(fillNotionalReq{
		led:    led,
		symbol: po.req.Symbol,
		isBuy:  isBuy,
		price:  ec.fillPrice,
		qty:    ec.execQty,
	})
	if err != nil {
		return ledger.FillEvent{}, fixed.Notional{}, err
	}
	feeBps := rs.cfg.Costs.SellFeeBps
	if isBuy {
		feeBps = rs.cfg.Costs.BuyFeeBps
	}
	fee, err := notional.FeeCeil(feeBps)
	if err != nil {
		return ledger.FillEvent{}, fixed.Notional{}, err
	}
	settleDate := settleDateForMarket(bar.Date, bar.Market, isBuy, ec.longQtyTicks)
	tax, _ := fixed.NewNotional(0)
	if !isBuy {
		tax, err = notional.FeeCeil(rs.cfg.Costs.SellTaxBpsForMarket(bar.Market, settleDate))
		if err != nil {
			return ledger.FillEvent{}, fixed.Notional{}, err
		}
	}
	return ledger.FillEvent{
		Date:         bar.Date,
		SettleDate:   settleDate,
		Symbol:       po.req.Symbol,
		Side:         po.req.Side,
		Qty:          ec.execQty,
		Price:        ec.fillPrice,
		Fee:          fee,
		Tax:          tax,
		AllowShort:   ec.opensShort && rs.cfg.AllowShort,
		LocateID:     po.req.LocateID,
		BorrowFeeBps: rs.cfg.DefaultBorrowFeeBps,
		MaturityDays: rs.effMaturityDays,
	}, notional, nil
}

func settleDateForMarket(date timeline.Date, market instrument.Market, isBuy bool, longQtyTicks int64) timeline.Date {
	if isBuy || longQtyTicks <= 0 {
		return date
	}
	switch market {
	case instrument.MarketUS:
		return instrument.AddNYSETradingDays(date, 1)
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return date
	default:
		return instrument.AddKRXTradingDays(date, 2)
	}
}

func (rs *runState) executeOrderAtPrice(dt timeline.DecisionTime, po pendingOrder, bar pit.MarketBar, ec execOrderCtx) (pendingOrder, bool, error) {
	qtyRes, err := rs.resolveExecQty(po, bar, ec.capKey)
	if err != nil {
		return pendingOrder{}, false, err
	}
	if qtyRes.capExceeded {
		updated, keep := rs.requeueOrRejectGTC(dt, bar.Date, po, "participation_cap_exceeded")
		return updated, keep, nil
	}
	isBuy := po.req.Side == ledger.SideBuy
	longQtyTicks, lockedErr := rs.checkLongLock(po, isBuy, qtyRes.qty)
	if lockedErr != "" {
		rs.rejectOrder(dt, bar.Date, po.req, lockedErr)
		return pendingOrder{}, false, nil
	}
	ec.execQty = qtyRes.qty
	ec.longQtyTicks = longQtyTicks
	ec.opensShort = !isBuy && qtyRes.qty.Ticks() > longQtyTicks
	ec.partialFill = qtyRes.partial
	if ec.opensShort {
		if reason := rs.checkShortRules(po, bar, ec.uptickBasePx); reason != "" {
			rs.rejectOrder(dt, bar.Date, po.req, reason)
			return pendingOrder{}, false, nil
		}
	}
	ev, notional, err := rs.buildOrderFillEvent(po, bar, ec)
	if err != nil {
		if errors.Is(err, ledger.ErrZeroNotional) {
			rs.rejectOrder(dt, bar.Date, po.req, err.Error())
			return pendingOrder{}, false, nil
		}
		return pendingOrder{}, false, err
	}
	if ec.opensShort {
		reason, mErr := rs.checkShortMargin(po, ev)
		if mErr != nil {
			return pendingOrder{}, false, mErr
		}
		if reason != "" {
			rs.rejectOrder(dt, bar.Date, po.req, reason)
			return pendingOrder{}, false, nil
		}
	}
	return rs.commitOrderFill(orderCommit{
		dt:       dt,
		po:       po,
		bar:      bar,
		ec:       ec,
		ev:       ev,
		notional: notional,
	})
}

func (rs *runState) checkLongLock(po pendingOrder, isBuy bool, execQty fixed.Qty) (int64, string) {
	lp := rs.led.Positions[po.req.Symbol]
	if lp == nil {
		return 0, ""
	}
	if !isBuy && lp.LockedQty.Ticks() > 0 && execQty.Ticks() > rs.led.UnlockedQty(po.req.Symbol).Ticks() {
		return 0, "shares_locked"
	}
	return lp.Qty.Ticks(), ""
}

func (rs *runState) commitOrderFill(oc orderCommit) (pendingOrder, bool, error) {
	if err := rs.led.ApplyFill(oc.ev); err != nil {
		rs.rejectOrder(oc.dt, oc.bar.Date, oc.po.req, err.Error())
		return pendingOrder{}, false, nil
	}
	rs.barFilledQtyTicks[oc.ec.capKey] += oc.ev.Qty.Ticks()
	rs.recordFill(oc.dt, oc.ev, oc.bar.VerifiedRaw)
	if err := rs.recordFillEpisode(fillEpisodeUpdate{
		symbol:     oc.po.req.Symbol,
		date:       oc.bar.Date,
		isBuy:      oc.po.req.Side == ledger.SideBuy,
		opensShort: oc.ec.opensShort,
		notional:   oc.notional,
		fee:        oc.ev.Fee,
		tax:        oc.ev.Tax,
	}); err != nil {
		return pendingOrder{}, false, err
	}
	if !oc.ec.partialFill {
		return pendingOrder{}, false, nil
	}
	return rs.handlePartialFill(oc.dt, oc.po, oc.bar.Date, oc.ev.Qty)
}

func (rs *runState) recordFill(dt timeline.DecisionTime, ev ledger.FillEvent, verifiedRaw bool) {
	rs.res.Fills = append(withRoom(rs, rs.res.Fills), ev)
	rs.res.FillDecisionTimes = append(withRoom(rs, rs.res.FillDecisionTimes), dt)
	rs.res.AllFillsVerifiedRaw = rs.res.AllFillsVerifiedRaw && verifiedRaw
}

func (rs *runState) handlePartialFill(dt timeline.DecisionTime, po pendingOrder, barDate timeline.Date, execQty fixed.Qty) (pendingOrder, bool, error) {
	remTicks := po.req.Qty.Ticks() - execQty.Ticks()
	if po.req.TIF != execution.TIFGTC || remTicks <= 0 {
		rs.rejectOrder(dt, barDate, po.req, "partial_fill_participation_cap")
		return pendingOrder{}, false, nil
	}
	remQty, err := fixed.NewQty(remTicks)
	if err != nil {
		return pendingOrder{}, false, err
	}
	po.req.Qty = remQty
	if advanceGTCTTL(&po, barDate) {
		rs.rejectOrder(dt, barDate, po.req, "expired_gtc_ttl")
		return pendingOrder{}, false, nil
	}
	po.barsRemaining = 1
	return po, true, nil
}

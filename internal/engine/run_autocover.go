package engine

import (
	"fmt"
	"sort"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func (rs *runState) calcEffectiveSlippage(bar pit.MarketBar) (fixed.Bps, error) {
	eff := rs.cfg.Costs.SlippageBps
	if bar.Session != instrument.SessionNXTPre && bar.Session != instrument.SessionNXTAfter {
		return eff, nil
	}
	sumSlip, err := fixed.CheckedAdd(eff.Int64(), rs.cfg.Costs.NXTSlippageExtraBps.Int64())
	if err != nil {
		return fixed.Bps{}, err
	}
	return fixed.NewBps(sumSlip), nil
}

func (rs *runState) calcBarAvailCap(bar pit.MarketBar, capKey barCapKey) (int64, bool, error) {
	if rs.cfg.MaxParticipationBps.Int64() <= 0 {
		return 0, false, nil
	}
	capTicks, err := fixed.MulDivFloor(bar.Volume.Ticks(), rs.cfg.MaxParticipationBps.Int64(), fixed.BpsDenom)
	if err != nil {
		return 0, false, err
	}
	if isKRXMarket(bar.Market) {
		capTicks = (capTicks / fixed.Scale) * fixed.Scale
	}
	return capTicks - rs.barFilledQtyTicks[capKey], true, nil
}

func (rs *runState) autoCoverExpiredShorts(dt timeline.DecisionTime, acctDate timeline.Date) error {
	if len(rs.led.ShortPositions) == 0 {
		return nil
	}
	shortSyms := make([]string, 0, len(rs.led.ShortPositions))
	for sym := range rs.led.ShortPositions {
		shortSyms = append(shortSyms, sym)
	}
	sort.Strings(shortSyms)
	for _, sym := range shortSyms {
		if err := rs.autoCoverSymbol(dt, acctDate, sym); err != nil {
			return err
		}
	}
	return nil
}

func (rs *runState) autoCoverSymbol(dt timeline.DecisionTime, acctDate timeline.Date, sym string) error {
	symBars := rs.barsBySym[sym]
	for barIdx, bar := range symBars {
		expQty, err := rs.led.ExpiredShortQty(sym, acctDate)
		if err != nil {
			return err
		}
		if expQty.IsZero() {
			return nil
		}
		if bar.RawOpen.Ticks() <= 0 || !bar.VerifiedRaw || pit.CheckKRXBarHygiene(bar, true) != pit.HygieneOK {
			continue
		}
		if err := rs.autoCoverAtBar(dt, bar, barCapKey{sym: sym, idx: barIdx}, expQty); err != nil {
			return err
		}
	}
	return nil
}

func (rs *runState) autoCoverAtBar(dt timeline.DecisionTime, bar pit.MarketBar, capKey barCapKey, expQty fixed.Qty) error {
	autoReq := execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("auto-cover:%s:%s", capKey.sym, bar.Date.ISO()),
		Symbol:        capKey.sym,
		Side:          ledger.SideBuy,
	}
	coverQty := expQty
	availCap, capped, err := rs.calcBarAvailCap(bar, capKey)
	if err != nil {
		return err
	}
	if capped {
		if availCap <= 0 {
			rs.rejectOrder(dt, bar.Date, autoReq, "participation_cap_exceeded")
			return nil
		}
		if coverQty.Ticks() > availCap {
			coverQty, err = fixed.NewQty(availCap)
			if err != nil {
				return err
			}
		}
	}
	effSlip, err := rs.calcEffectiveSlippage(bar)
	if err != nil {
		return err
	}
	fillPrice, err := fixed.ApplySlippage(bar.RawOpen, effSlip, true)
	if err != nil {
		return err
	}
	notional, err := fixed.CalcNotionalCeil(fillPrice, coverQty)
	if err != nil {
		return err
	}
	if notional.Ticks() <= 0 {
		rs.rejectOrder(dt, bar.Date, autoReq, ledger.ErrZeroNotional.Error())
		return nil
	}
	fee, err := notional.FeeCeil(rs.cfg.Costs.BuyFeeBps)
	if err != nil {
		return err
	}
	return rs.applyAutoCoverFill(autoCoverFill{
		dt:      dt,
		bar:     bar,
		autoReq: autoReq,
		ev: ledger.FillEvent{
			Date:       bar.Date,
			SettleDate: bar.Date,
			Symbol:     capKey.sym,
			Side:       ledger.SideBuy,
			Qty:        coverQty,
			Price:      fillPrice,
			Fee:        fee,
		},
		capKey:   capKey,
		notional: notional,
	})
}

type autoCoverFill struct {
	dt       timeline.DecisionTime
	bar      pit.MarketBar
	autoReq  execution.OrderRequest
	ev       ledger.FillEvent
	capKey   barCapKey
	notional fixed.Notional
}

func (rs *runState) applyAutoCoverFill(af autoCoverFill) error {
	if err := rs.led.ApplyFill(af.ev); err != nil {
		rs.rejectOrder(af.dt, af.bar.Date, af.autoReq, err.Error())
		return nil
	}
	rs.barFilledQtyTicks[af.capKey] += af.ev.Qty.Ticks()
	rs.res.Fills = append(rs.res.Fills, af.ev)
	rs.res.FillDecisionTimes = append(rs.res.FillDecisionTimes, af.dt)
	rs.res.AllFillsVerifiedRaw = rs.res.AllFillsVerifiedRaw && af.bar.VerifiedRaw
	r := rootSym(rs.parentSym, af.capKey.sym)
	ep := rs.activeEpisodes[r]
	if ep == nil {
		return nil
	}
	outflow, err := fixed.CheckedAdd(af.notional.Ticks(), af.ev.Fee.Ticks())
	if err != nil {
		return err
	}
	ep.netPnLTicks, err = fixed.CheckedSub(ep.netPnLTicks, outflow)
	if err != nil {
		return err
	}
	ep.exitDate = af.bar.Date
	return nil
}

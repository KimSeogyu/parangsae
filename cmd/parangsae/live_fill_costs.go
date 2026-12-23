package main

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type deltaCostRequest struct {
	side               ledger.Side
	notional           fixed.Notional
	priorNotionalTicks int64
	market             instrument.Market
	settleDate         timeline.Date
}

type liveDeltaCosts struct {
	fee        fixed.Notional
	tax        fixed.Notional
	slackTicks int64
}

func floorWholeWonBps(notionalTicks int64, bps fixed.Bps) (int64, error) {
	t, err := fixed.MulDivFloor(notionalTicks, bps.Int64(), fixed.BpsDenom)
	if err != nil {
		return 0, err
	}
	return t - t%fixed.Scale, nil
}

func wholeWonOrderCostDelta(priorNotionalTicks, deltaNotionalTicks int64, bps fixed.Bps) (int64, error) {
	cumTicks, err := fixed.CheckedAdd(priorNotionalTicks, deltaNotionalTicks)
	if err != nil {
		return 0, err
	}
	after, err := floorWholeWonBps(cumTicks, bps)
	if err != nil {
		return 0, err
	}
	before, err := floorWholeWonBps(priorNotionalTicks, bps)
	if err != nil {
		return 0, err
	}
	return fixed.CheckedSub(after, before)
}

func exactCostWithWholeWonSlack(req deltaCostRequest, bps fixed.Bps) (fixed.Notional, int64, error) {
	cost, err := req.notional.FeeCeil(bps)
	if err != nil {
		return fixed.Notional{}, 0, err
	}
	wholeTicks, err := wholeWonOrderCostDelta(req.priorNotionalTicks, req.notional.Ticks(), bps)
	if err != nil {
		return fixed.Notional{}, 0, err
	}
	slackTicks, err := fixed.CheckedSub(cost.Ticks(), wholeTicks)
	if err != nil {
		return fixed.Notional{}, 0, err
	}
	return cost, slackTicks, nil
}

func computeDeltaCosts(req deltaCostRequest) (liveDeltaCosts, error) {
	sched := instrument.DefaultKRXSchedule(req.market)
	feeBps := sched.SellFeeBps
	if req.side == ledger.SideBuy {
		feeBps = sched.BuyFeeBps
	}
	fee, feeSlack, err := exactCostWithWholeWonSlack(req, feeBps)
	if err != nil {
		return liveDeltaCosts{}, err
	}
	zero, _ := fixed.NewNotional(0)
	if req.side != ledger.SideSell {
		return liveDeltaCosts{fee: fee, tax: zero, slackTicks: feeSlack}, nil
	}
	tax, taxSlack, err := exactCostWithWholeWonSlack(req, sched.SellTaxBpsForMarket(req.market, req.settleDate))
	if err != nil {
		return liveDeltaCosts{}, err
	}
	slackTicks, err := fixed.CheckedAdd(feeSlack, taxSlack)
	if err != nil {
		return liveDeltaCosts{}, err
	}
	return liveDeltaCosts{fee: fee, tax: tax, slackTicks: slackTicks}, nil
}

package main

import (
	"errors"
	"fmt"
	"sort"

	"parangsae/internal/broker/kis"
	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

var ErrSurvivorshipGap = errors.New("collect: missing verified raw bars for event symbol")

type DelistInfo struct {
	IsDelisted   bool
	DelistDate   timeline.Date
	CashPerShare fixed.Price
}

type reconcileRequest struct {
	symbol        string
	market        instrument.Market
	fromDate      timeline.Date
	toDate        timeline.Date
	kisDualBars   []kis.DualDailyBar
	krxRawBars    []pit.MarketBar
	fchartBars    []pit.MarketBar
	dartActions   []opendart.CorpActionEvent
	dartActionsOK bool
	delist        DelistInfo
}

type corpActionIndex struct {
	sorted []opendart.CorpActionEvent
	byDate map[int]dayCorpActions
	delist DelistInfo
}

type kisReconcileState struct {
	prevClose   fixed.Price
	prevDual    kis.DualDailyBar
	hasPrevDual bool
	synthesized []opendart.CorpActionEvent
}

func (st *kisReconcileState) applyBar(req reconcileRequest, byDate map[int]dayCorpActions, db kis.DualDailyBar) (pit.MarketBar, bool, error) {
	b := db.Bar
	if b.Date.After(req.toDate) {
		return pit.MarketBar{}, false, nil
	}
	isHalted := b.IsHalted || b.RawOpen.IsZero() || b.Volume.IsZero()
	if b.Date.Before(req.fromDate) {
		st.advancePrev(b, db.AdjClose, isHalted)
		return pit.MarketBar{}, false, nil
	}
	b.Symbol, b.Market, b.IsHalted = req.symbol, req.market, isHalted
	if !isHalted && !isBarOHLCValid(barToOHLC(b)) {
		return pit.MarketBar{}, false, fmt.Errorf("reconcile kis %s %s: invalid OHLC bounds", req.symbol, b.Date.ISO())
	}
	b.PrevClose = st.computePrevClose(req, byDate[b.Date.Int()], b, db.AdjClose)
	b.VerifiedRaw = b.VerifiedRaw && !isHalted && isBarOnKRXTickGrid(barToOHLC(b), req.market, b.Date)
	st.advancePrev(b, db.AdjClose, isHalted)
	return b, true, nil
}

func (st *kisReconcileState) advancePrev(b pit.MarketBar, adjClose fixed.Price, isHalted bool) {
	if b.RawClose.IsZero() {
		return
	}
	st.prevClose = b.RawClose
	if !isHalted {
		st.prevDual, st.hasPrevDual = kis.DualDailyBar{Bar: b, AdjClose: adjClose}, true
	}
}

func (st *kisReconcileState) computePrevClose(req reconcileRequest, day dayCorpActions, b pit.MarketBar, adjClose fixed.Price) fixed.Price {
	effPrev := st.prevClose
	if effPrev.IsZero() {
		effPrev = b.PrevClose
	}
	if st.hasPrevDual && len(day.splits) == 0 && day.rights == nil {
		if det, ok := detectUnfiledKISParSplit(st.prevDual, kis.DualDailyBar{Bar: b, AdjClose: adjClose}, req.market); ok {
			st.synthesized = append(st.synthesized, opendart.CorpActionEvent{
				StockCode: req.symbol, Kind: opendart.ActionSplit, EffectiveDate: b.Date, Num: det.num, Den: det.den,
			})
			return det.basePrev
		}
	}
	return adjustPrevCloseForCorpActions(effPrev, day, req.market, b.Date)
}

func reconcileKISDualBars(req reconcileRequest, byDate map[int]dayCorpActions) ([]pit.MarketBar, []opendart.CorpActionEvent, error) {
	src, err := dedupAndSortKISDualBars(req.symbol, req.kisDualBars)
	if err != nil {
		return nil, nil, err
	}
	var st kisReconcileState
	outBars := make([]pit.MarketBar, 0, len(src))
	for _, db := range src {
		b, keep, err := st.applyBar(req, byDate, db)
		if err != nil {
			return nil, nil, err
		}
		if keep {
			outBars = append(outBars, b)
		}
	}
	return outBars, st.synthesized, nil
}

func reconcileKRXRawBars(req reconcileRequest, byDate map[int]dayCorpActions) ([]pit.MarketBar, error) {
	src, err := dedupAndSortMarketBars(req.symbol, req.krxRawBars)
	if err != nil {
		return nil, err
	}
	var prevClose fixed.Price
	outBars := make([]pit.MarketBar, 0, len(src))
	for _, b := range src {
		if b.Date.After(req.toDate) {
			continue
		}
		if b.Date.Before(req.fromDate) {
			if !b.RawClose.IsZero() {
				prevClose = b.RawClose
			}
			continue
		}
		b, err = normalizeKRXRawBar(req, b, prevClose, byDate[b.Date.Int()])
		if err != nil {
			return nil, err
		}
		outBars = append(outBars, b)
		if !b.RawClose.IsZero() {
			prevClose = b.RawClose
		}
	}
	return outBars, nil
}

func normalizeKRXRawBar(req reconcileRequest, b pit.MarketBar, prevClose fixed.Price, day dayCorpActions) (pit.MarketBar, error) {
	isHalted := b.IsHalted || b.RawOpen.IsZero() || b.Volume.IsZero()
	b.Symbol, b.Market, b.IsHalted = req.symbol, req.market, isHalted
	if !isHalted && !isBarOHLCValid(barToOHLC(b)) {
		return pit.MarketBar{}, fmt.Errorf("reconcile krx raw %s %s: invalid OHLC bounds", req.symbol, b.Date.ISO())
	}
	effPrev := prevClose
	if effPrev.IsZero() {
		effPrev = b.PrevClose
	}
	b.PrevClose = adjustPrevCloseForCorpActions(effPrev, day, req.market, b.Date)
	b.VerifiedRaw = !isHalted && isBarOnKRXTickGrid(barToOHLC(b), req.market, b.Date)
	return b, nil
}

func applySplitChainToBar(b *pit.MarketBar, chain []splitRatio) error {
	var err error
	if b.RawOpen, err = applySplitChainToPrice(b.RawOpen, chain); err != nil {
		return err
	}
	if b.RawHigh, err = applySplitChainToPrice(b.RawHigh, chain); err != nil {
		return err
	}
	if b.RawLow, err = applySplitChainToPrice(b.RawLow, chain); err != nil {
		return err
	}
	b.RawClose, err = applySplitChainToPrice(b.RawClose, chain)
	return err
}

func sortedActiveSplitsDesc(sortedActions []opendart.CorpActionEvent) []opendart.CorpActionEvent {
	var activeSplits []opendart.CorpActionEvent
	for _, ev := range sortedActions {
		if ev.Kind == opendart.ActionSplit {
			activeSplits = append(activeSplits, ev)
		}
	}
	sort.SliceStable(activeSplits, func(i, j int) bool {
		return activeSplits[i].EffectiveDate.Int() > activeSplits[j].EffectiveDate.Int()
	})
	return activeSplits
}

func reverseAdjustFChartBars(src []pit.MarketBar, req reconcileRequest, sortedActions []opendart.CorpActionEvent) error {
	activeSplits := sortedActiveSplitsDesc(sortedActions)
	var chain []splitRatio
	splitIdx := 0
	for i := len(src) - 1; i >= 0; i-- {
		b := &src[i]
		for splitIdx < len(activeSplits) && b.Date.Before(activeSplits[splitIdx].EffectiveDate) {
			chain = combineSplitChains(chain, activeSplits[splitIdx].Num, activeSplits[splitIdx].Den)
			splitIdx++
		}
		b.Symbol, b.Market = req.symbol, req.market
		b.IsHalted = b.IsHalted || b.RawOpen.IsZero() || b.Volume.IsZero()
		if !b.IsHalted && len(chain) > 0 {
			if err := applySplitChainToBar(b, chain); err != nil {
				return err
			}
		}
		if !b.IsHalted && !isBarOHLCValid(barToOHLC(*b)) {
			return fmt.Errorf("reconcile fchart %s %s: invalid reconstructed OHLC bounds", req.symbol, b.Date.ISO())
		}
	}
	return nil
}

func reconcileFChartBars(req reconcileRequest, idx corpActionIndex) ([]pit.MarketBar, error) {
	src, err := dedupAndSortMarketBars(req.symbol, req.fchartBars)
	if err != nil {
		return nil, err
	}
	if err := reverseAdjustFChartBars(src, req, idx.sorted); err != nil {
		return nil, err
	}
	var prevClose fixed.Price
	outBars := make([]pit.MarketBar, 0, len(src))
	for _, b := range src {
		if b.Date.After(req.toDate) {
			continue
		}
		if b.Date.Before(req.fromDate) {
			if !b.RawClose.IsZero() {
				prevClose = b.RawClose
			}
			continue
		}
		adjPrev := prevClose
		for _, sp := range idx.byDate[b.Date.Int()].splits {
			adjPrev = adjustPrevCloseForSplit(adjPrev, sp)
		}
		b.PrevClose, b.VerifiedRaw = adjPrev, false
		outBars = append(outBars, b)
		if !b.RawClose.IsZero() {
			prevClose = b.RawClose
		}
	}
	return outBars, nil
}

func ReconcileSymbolTimeline(req reconcileRequest) ([]pit.MarketBar, []StreamRecord, error) {
	if err := opendart.ValidateKRXSymbol(req.symbol); err != nil {
		return nil, nil, err
	}
	if req.market != instrument.MarketKRXKOSPI && req.market != instrument.MarketKRXKOSDAQ {
		return nil, nil, fmt.Errorf("%w: %d", instrument.ErrInvalidMarket, req.market)
	}
	if req.fromDate.IsZero() || req.toDate.IsZero() || req.fromDate.After(req.toDate) {
		return nil, nil, fmt.Errorf("reconcile %s: invalid date range %s..%s", req.symbol, req.fromDate.ISO(), req.toDate.ISO())
	}
	if _, err := FormatMarket(req.market); err != nil {
		return nil, nil, err
	}
	idx, err := indexCorpActions(req)
	if err != nil {
		return nil, nil, err
	}
	var outBars []pit.MarketBar
	var synthesized []opendart.CorpActionEvent
	usedTier3FChart := false
	switch {
	case len(req.kisDualBars) > 0:
		outBars, synthesized, err = reconcileKISDualBars(req, idx.byDate)
	case len(req.krxRawBars) > 0:
		outBars, err = reconcileKRXRawBars(req, idx.byDate)
	case len(req.fchartBars) > 0:
		usedTier3FChart = true
		outBars, err = reconcileFChartBars(req, idx)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(synthesized) > 0 {
		idx.sorted = append(idx.sorted, synthesized...)
		sortCorpActionEvents(idx.sorted)
	}
	corpRecs, err := buildCorpActionRecords(req, idx, outBars, usedTier3FChart)
	if err != nil {
		return nil, nil, err
	}
	return outBars, corpRecs, nil
}

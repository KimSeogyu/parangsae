package main

import (
	"errors"
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

var ErrSurvivorshipGap = errors.New("collect: missing verified raw bars for event symbol")

type DelistInfo struct {
	IsDelisted   bool
	DelistDate   timeline.Date
	CashPerShare fixed.Int128
}

type reconciledCorpAction struct {
	Date    timeline.Date
	Symbol  string
	Board   spec.Board
	Payload timeline.CorpActionPayload
	Derived bool
}

type reconcileRequest struct {
	symbol            string
	board             spec.Board
	fromDate          timeline.Date
	toDate            timeline.Date
	kisDualBars       []kis.DualDailyBar
	krxRawBars        []timeline.BarPayload
	fchartBars        []timeline.BarPayload
	fchartCollectedOn timeline.Date
	dartActions       []opendart.CorpActionEvent
	delist            DelistInfo
	spans             []sessionSpan
}

func (req reconcileRequest) spanIndex(d timeline.Date) int {
	for i, s := range req.spans {
		if !d.After(s.To) {
			return i
		}
	}
	return len(req.spans)
}

func (req reconcileRequest) spanEnd(d timeline.Date) timeline.Date {
	if i := req.spanIndex(d); i < len(req.spans) {
		return req.spans[i].To
	}
	return req.toDate
}

type corpActionIndex struct {
	sorted           []opendart.CorpActionEvent
	byDate           map[int]dayCorpActions
	delist           DelistInfo
	synthesizedDates map[int]bool
	derived          []reconciledCorpAction
	lastTradedDual   kis.DualDailyBar
}

func (idx *corpActionIndex) addSynthesizedSplits(evs []opendart.CorpActionEvent) {
	if len(evs) == 0 {
		return
	}
	idx.synthesizedDates = make(map[int]bool, len(evs))
	for _, ev := range evs {
		idx.synthesizedDates[ev.EffectiveDate.Int()] = true
	}
	idx.sorted = append(idx.sorted, evs...)
	sortCorpActionEvents(idx.sorted)
}

func reconcileKRXRawBars(req reconcileRequest, byDate map[int]dayCorpActions) ([]timeline.BarPayload, error) {
	if req.board == spec.BoardETF {
		return nil, fmt.Errorf("%w: %s KRX raw CSV bars carry no KIS adjusted close, so ETF distributions cannot be derived from them; collect the symbol with --kis", ErrUnmappedKISAdjFactorJump, req.symbol)
	}
	src, err := dedupAndSortMarketBars(req.symbol, req.krxRawBars)
	if err != nil {
		return nil, err
	}
	var prevClose fixed.Int128
	outBars := make([]timeline.BarPayload, 0, len(src))
	for _, b := range src {
		if b.Date.After(req.toDate) {
			continue
		}
		if b.Date.Before(req.fromDate) {
			if !b.Close.IsZero() {
				prevClose = b.Close
			}
			continue
		}
		b, err = normalizeKRXRawBar(req, b, prevClose, byDate[b.Date.Int()])
		if err != nil {
			return nil, err
		}
		outBars = append(outBars, b)
		if !b.Close.IsZero() {
			prevClose = b.Close
		}
	}
	return outBars, nil
}

func normalizeKRXRawBar(req reconcileRequest, b timeline.BarPayload, prevClose fixed.Int128, day dayCorpActions) (timeline.BarPayload, error) {
	halted := isBarHalted(b)
	b.Symbol = req.symbol
	b.Flags = setBarFlag(b.Flags, timeline.FactFlagBarHalted, halted)
	if !halted && !isBarOHLCValid(b) {
		return timeline.BarPayload{}, fmt.Errorf("reconcile krx raw %s %s: invalid OHLC bounds", req.symbol, b.Date.ISO())
	}
	effPrev := prevClose
	if effPrev.IsZero() {
		effPrev = b.PrevClose
	}
	b.PrevClose = adjustPrevCloseForCorpActions(effPrev, day, req.board, b.Date)
	b.Flags = setBarFlag(b.Flags, timeline.FactFlagBarVerifiedRaw, !halted && isBarOnKRXTickGrid(b, req.board, b.Date))
	return b, nil
}

func applySplitChainToBar(b *timeline.BarPayload, chain []splitRatio) error {
	var err error
	if b.Open, err = applySplitChainToPrice(b.Open, chain); err != nil {
		return err
	}
	if b.High, err = applySplitChainToPrice(b.High, chain); err != nil {
		return err
	}
	if b.Low, err = applySplitChainToPrice(b.Low, chain); err != nil {
		return err
	}
	b.Close, err = applySplitChainToPrice(b.Close, chain)
	return err
}

func splitsEffectiveThroughDesc(sortedActions []opendart.CorpActionEvent, collectedOn timeline.Date) []opendart.CorpActionEvent {
	var activeSplits []opendart.CorpActionEvent
	for _, ev := range sortedActions {
		if ev.Kind == opendart.ActionSplit && !ev.EffectiveDate.After(collectedOn) {
			activeSplits = append(activeSplits, ev)
		}
	}
	sort.SliceStable(activeSplits, func(i, j int) bool {
		return activeSplits[i].EffectiveDate.Int() > activeSplits[j].EffectiveDate.Int()
	})
	return activeSplits
}

func reverseAdjustFChartBars(src []timeline.BarPayload, req reconcileRequest, sortedActions []opendart.CorpActionEvent) error {
	activeSplits := splitsEffectiveThroughDesc(sortedActions, req.fchartCollectedOn)
	var chain []splitRatio
	splitIdx := 0
	for i := len(src) - 1; i >= 0; i-- {
		b := &src[i]
		for splitIdx < len(activeSplits) && b.Date.Before(activeSplits[splitIdx].EffectiveDate) {
			chain = combineSplitChains(chain, activeSplits[splitIdx].Num, activeSplits[splitIdx].Den)
			splitIdx++
		}
		b.Symbol = req.symbol
		halted := isBarHalted(*b)
		b.Flags = setBarFlag(b.Flags, timeline.FactFlagBarHalted, halted)
		if !halted && len(chain) > 0 {
			if err := applySplitChainToBar(b, chain); err != nil {
				return err
			}
		}
		if !halted && !isBarOHLCValid(*b) {
			return fmt.Errorf("reconcile fchart %s %s: invalid reconstructed OHLC bounds", req.symbol, b.Date.ISO())
		}
	}
	return nil
}

func reconcileFChartBars(req reconcileRequest, idx corpActionIndex) ([]timeline.BarPayload, error) {
	if req.fchartCollectedOn.IsZero() {
		return nil, fmt.Errorf("reconcile fchart %s: the collection date of today-anchored adjusted bars is required to reverse their splits", req.symbol)
	}
	src, err := dedupAndSortMarketBars(req.symbol, req.fchartBars)
	if err != nil {
		return nil, err
	}
	if err := reverseAdjustFChartBars(src, req, idx.sorted); err != nil {
		return nil, err
	}
	var prevClose fixed.Int128
	outBars := make([]timeline.BarPayload, 0, len(src))
	for _, b := range src {
		if b.Date.After(req.toDate) {
			continue
		}
		if b.Date.Before(req.fromDate) {
			if !b.Close.IsZero() {
				prevClose = b.Close
			}
			continue
		}
		adjPrev := prevClose
		for _, sp := range idx.byDate[b.Date.Int()].splits {
			adjPrev = adjustPrevCloseForSplit(adjPrev, sp)
		}
		b.PrevClose = adjPrev
		b.Flags = setBarFlag(b.Flags, timeline.FactFlagBarVerifiedRaw, false)
		outBars = append(outBars, b)
		if !b.Close.IsZero() {
			prevClose = b.Close
		}
	}
	return outBars, nil
}

func ReconcileSymbolTimeline(req reconcileRequest) ([]timeline.BarPayload, []reconciledCorpAction, error) {
	if err := opendart.ValidateKRXSymbol(req.symbol); err != nil {
		return nil, nil, err
	}
	if !isKRXBoard(req.board) {
		return nil, nil, fmt.Errorf("%w: %q", spec.ErrInvalidID, req.board)
	}
	if req.fromDate.IsZero() || req.toDate.IsZero() || req.fromDate.After(req.toDate) {
		return nil, nil, fmt.Errorf("reconcile %s: invalid date range %s..%s", req.symbol, req.fromDate.ISO(), req.toDate.ISO())
	}
	idx, err := indexCorpActions(req)
	if err != nil {
		return nil, nil, err
	}
	var outBars []timeline.BarPayload
	usedTier3FChart := false
	switch {
	case len(req.kisDualBars) > 0:
		outBars, err = reconcileKISDualBars(req, &idx)
	case len(req.krxRawBars) > 0:
		outBars, err = reconcileKRXRawBars(req, idx.byDate)
	case len(req.fchartBars) > 0:
		usedTier3FChart = true
		outBars, err = reconcileFChartBars(req, idx)
	}
	if err != nil {
		return nil, nil, err
	}
	if !usedTier3FChart {
		if err := rejectWrongMarketTickGrid(req, outBars); err != nil {
			return nil, nil, err
		}
	}
	corpRecs, err := buildCorpActionRecords(req, idx, outBars, usedTier3FChart)
	if err != nil {
		return nil, nil, err
	}
	return outBars, corpRecs, nil
}

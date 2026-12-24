package main

import (
	"errors"
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrSurvivorshipGap = errors.New("collect: missing verified raw bars for event symbol")

type DelistInfo struct {
	IsDelisted   bool
	DelistDate   timeline.Date
	CashPerShare fixed.Price
}

type reconcileRequest struct {
	symbol            string
	market            instrument.Market
	fromDate          timeline.Date
	toDate            timeline.Date
	kisDualBars       []kis.DualDailyBar
	krxRawBars        []pit.MarketBar
	fchartBars        []pit.MarketBar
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
	derived          []ledger.CorpAction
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

func reconcileKRXRawBars(req reconcileRequest, byDate map[int]dayCorpActions) ([]pit.MarketBar, error) {
	if req.market == instrument.MarketKRXETF {
		return nil, fmt.Errorf("%w: %s KRX raw CSV bars carry no KIS adjusted close, so ETF distributions cannot be derived from them; collect the symbol with --kis", ErrUnmappedKISAdjFactorJump, req.symbol)
	}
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
	if !isHalted && !barToOHLC(b).Valid() {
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

func reverseAdjustFChartBars(src []pit.MarketBar, req reconcileRequest, sortedActions []opendart.CorpActionEvent) error {
	activeSplits := splitsEffectiveThroughDesc(sortedActions, req.fchartCollectedOn)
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
		if !b.IsHalted && !barToOHLC(*b).Valid() {
			return fmt.Errorf("reconcile fchart %s %s: invalid reconstructed OHLC bounds", req.symbol, b.Date.ISO())
		}
	}
	return nil
}

func reconcileFChartBars(req reconcileRequest, idx corpActionIndex) ([]pit.MarketBar, error) {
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

func ReconcileSymbolTimeline(req reconcileRequest) ([]pit.MarketBar, []streamjsonl.Record, error) {
	if err := opendart.ValidateKRXSymbol(req.symbol); err != nil {
		return nil, nil, err
	}
	if !instrument.IsKRXExchangeMarket(req.market) {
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

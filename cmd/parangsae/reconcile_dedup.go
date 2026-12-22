package main

import (
	"fmt"
	"sort"

	"parangsae/internal/broker/kis"
	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func barToOHLC(b pit.MarketBar) barOHLC {
	return barOHLC{open: b.RawOpen, high: b.RawHigh, low: b.RawLow, close: b.RawClose}
}

func sameMarketBarOHLCV(a, b pit.MarketBar) bool {
	ah := a.IsHalted || a.RawOpen.IsZero() || a.Volume.IsZero()
	bh := b.IsHalted || b.RawOpen.IsZero() || b.Volume.IsZero()
	return a.RawOpen == b.RawOpen &&
		a.RawHigh == b.RawHigh &&
		a.RawLow == b.RawLow &&
		a.RawClose == b.RawClose &&
		a.Volume == b.Volume &&
		ah == bh
}

func dedupAndSortMarketBars(symbol string, in []pit.MarketBar) ([]pit.MarketBar, error) {
	byDate := make(map[int]pit.MarketBar, len(in))
	out := make([]pit.MarketBar, 0, len(in))
	for _, b := range in {
		if b.Date.IsZero() {
			return nil, fmt.Errorf("reconcile %s: bar has zero date", symbol)
		}
		k := b.Date.Int()
		if prev, exists := byDate[k]; exists {
			if !sameMarketBarOHLCV(prev, b) {
				return nil, fmt.Errorf("reconcile %s: conflicting duplicate bar on %s", symbol, b.Date.ISO())
			}
			continue
		}
		byDate[k] = b
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Date.Int() < out[j].Date.Int()
	})
	return out, nil
}

func dedupAndSortKISDualBars(symbol string, in []kis.DualDailyBar) ([]kis.DualDailyBar, error) {
	byDate := make(map[int]kis.DualDailyBar, len(in))
	out := make([]kis.DualDailyBar, 0, len(in))
	for _, db := range in {
		if db.Bar.Date.IsZero() {
			return nil, fmt.Errorf("reconcile %s: kis bar has zero date", symbol)
		}
		k := db.Bar.Date.Int()
		if prev, exists := byDate[k]; exists {
			if !sameMarketBarOHLCV(prev.Bar, db.Bar) || prev.AdjClose != db.AdjClose {
				return nil, fmt.Errorf("reconcile %s: conflicting duplicate kis bar on %s", symbol, db.Bar.Date.ISO())
			}
			continue
		}
		byDate[k] = db
		out = append(out, db)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Bar.Date.Int() < out[j].Bar.Date.Int()
	})
	return out, nil
}

func sortCorpActionEvents(evs []opendart.CorpActionEvent) {
	sort.SliceStable(evs, func(i, j int) bool {
		if evs[i].EffectiveDate.Int() != evs[j].EffectiveDate.Int() {
			return evs[i].EffectiveDate.Int() < evs[j].EffectiveDate.Int()
		}
		if evs[i].Kind != evs[j].Kind {
			return evs[i].Kind < evs[j].Kind
		}
		return evs[i].RceptNo < evs[j].RceptNo
	})
}

func registerCorpAction(idx *corpActionIndex, symbol string, toDate timeline.Date, ev *opendart.CorpActionEvent) error {
	dk := ev.EffectiveDate.Int()
	switch ev.Kind {
	case opendart.ActionSplit:
		if ev.Num <= 0 || ev.Den <= 0 {
			return fmt.Errorf("reconcile %s: invalid split ratio %d/%d on %s", symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
		}
		day := idx.byDate[dk]
		day.splits = append(day.splits, ev)
		idx.byDate[dk] = day
	case opendart.ActionRightsIssue:
		if ev.Num <= 0 || ev.Den <= 0 {
			return fmt.Errorf("reconcile %s: invalid rights ratio %d/%d on %s", symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
		}
		day := idx.byDate[dk]
		day.rights = ev
		idx.byDate[dk] = day
	case opendart.ActionDelist:
		if !ev.EffectiveDate.After(toDate) && !idx.delist.IsDelisted {
			idx.delist.IsDelisted, idx.delist.DelistDate = true, ev.EffectiveDate
			if idx.delist.CashPerShare.IsZero() {
				idx.delist.CashPerShare = ev.CashPerShare
			}
		}
	}
	return nil
}

func indexCorpActions(req reconcileRequest) (corpActionIndex, error) {
	sorted := make([]opendart.CorpActionEvent, len(req.dartActions))
	copy(sorted, req.dartActions)
	sortCorpActionEvents(sorted)
	idx := corpActionIndex{sorted: sorted, byDate: make(map[int]dayCorpActions), delist: req.delist}
	for i := range idx.sorted {
		if err := registerCorpAction(&idx, req.symbol, req.toDate, &idx.sorted[i]); err != nil {
			return corpActionIndex{}, err
		}
	}
	return idx, nil
}

func applyDelistFlags(bars []pit.MarketBar, delist DelistInfo) timeline.Date {
	if !delist.IsDelisted {
		return timeline.Date{}
	}
	if !delist.DelistDate.IsZero() {
		markDelistedFrom(bars, delist.DelistDate, false)
		return delist.DelistDate
	}
	var tLast timeline.Date
	for i := range bars {
		if !bars[i].IsDelisted && !bars[i].IsHalted {
			tLast = bars[i].Date
		}
	}
	markDelistedFrom(bars, tLast, true)
	if tLast.IsZero() {
		return timeline.Date{}
	}
	return instrument.AddKRXTradingDays(tLast, 1)
}

func markDelistedFrom(bars []pit.MarketBar, ref timeline.Date, strictlyAfter bool) {
	for i := range bars {
		match := ref.IsZero() || (!strictlyAfter && !bars[i].Date.Before(ref)) || (strictlyAfter && bars[i].Date.After(ref))
		if match {
			bars[i].IsDelisted, bars[i].VerifiedRaw = true, false
		}
	}
}

func firstActiveOpenAfter(bars []pit.MarketBar, dt timeline.Date) fixed.Price {
	for _, b := range bars {
		if !b.Date.Before(dt) && !b.IsDelisted && !b.RawOpen.IsZero() {
			return b.RawOpen
		}
	}
	return fixed.Price{}
}

func buildSingleCorpActionRecord(req reconcileRequest, ev opendart.CorpActionEvent, outBars []pit.MarketBar, usedTier3FChart bool) (StreamRecord, bool, error) {
	var act ledger.CorpAction
	switch ev.Kind {
	case opendart.ActionSplit:
		cilPx := ev.CashPerShare
		if cilPx.IsZero() {
			cilPx = firstActiveOpenAfter(outBars, ev.EffectiveDate)
		}
		act = ledger.CorpAction{Date: ev.EffectiveDate, Symbol: req.symbol, Kind: ledger.CorpSplit, Num: ev.Num, Den: ev.Den, CashPerShare: cilPx}
	case opendart.ActionRightsIssue:
		if ev.Num <= 0 || ev.Den <= 0 {
			return StreamRecord{}, false, fmt.Errorf("reconcile %s: invalid rights ratio %d/%d on %s", req.symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
		}
		if usedTier3FChart {
			return StreamRecord{}, false, nil
		}
		act = ledger.CorpAction{Date: ev.EffectiveDate, Symbol: req.symbol, Kind: ledger.CorpRightsEntitlement, Num: ev.Num, Den: ev.Den, CashPerShare: ev.CashPerShare, EntitlementSymbol: req.symbol + ".RT"}
	default:
		return StreamRecord{}, false, nil
	}
	rec, err := corpActionToStreamRecord(act, req.market)
	return rec, err == nil, err
}

func buildCorpActionRecords(req reconcileRequest, idx corpActionIndex, outBars []pit.MarketBar, usedTier3FChart bool) ([]StreamRecord, error) {
	effDelist := applyDelistFlags(outBars, idx.delist)
	var recs []StreamRecord
	for _, ev := range idx.sorted {
		if ev.EffectiveDate.Before(req.fromDate) || ev.EffectiveDate.After(req.toDate) || (!effDelist.IsZero() && !ev.EffectiveDate.Before(effDelist)) {
			continue
		}
		rec, ok, err := buildSingleCorpActionRecord(req, ev, outBars, usedTier3FChart)
		if err != nil {
			return nil, err
		}
		if ok {
			recs = append(recs, rec)
		}
	}
	if idx.delist.IsDelisted && !effDelist.IsZero() && !effDelist.Before(req.fromDate) && !effDelist.After(req.toDate) {
		rec, err := corpActionToStreamRecord(ledger.CorpAction{Date: effDelist, Symbol: req.symbol, Kind: ledger.CorpDelist, CashPerShare: idx.delist.CashPerShare}, req.market)
		if err != nil {
			return nil, err
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

package main

import (
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func isKRXBoard(b spec.Board) bool {
	return b == spec.BoardKOSPI || b == spec.BoardKOSDAQ || b == spec.BoardETF
}

func isBarHalted(b timeline.BarPayload) bool {
	return b.Flags&timeline.FactFlagBarHalted != 0 || b.Open.IsZero() || b.Volume.IsZero()
}

func isBarDelisted(b timeline.BarPayload) bool {
	return b.Flags&timeline.FactFlagBarDelisted != 0
}

func isBarVerifiedRaw(b timeline.BarPayload) bool {
	return b.Flags&timeline.FactFlagBarVerifiedRaw != 0
}

func setBarFlag(flags, mask uint16, on bool) uint16 {
	if on {
		return flags | mask
	}
	return flags &^ mask
}

func isBarOHLCValid(b timeline.BarPayload) bool {
	return b.Open.Sign() > 0 && b.High.Sign() > 0 && b.Low.Sign() > 0 && b.Close.Sign() > 0 &&
		b.Low.Cmp(b.Open) <= 0 && b.Low.Cmp(b.Close) <= 0 &&
		b.Open.Cmp(b.High) <= 0 && b.Close.Cmp(b.High) <= 0
}

func sameMarketBarOHLCV(a, b timeline.BarPayload) bool {
	return a.Open == b.Open &&
		a.High == b.High &&
		a.Low == b.Low &&
		a.Close == b.Close &&
		a.Volume == b.Volume &&
		isBarHalted(a) == isBarHalted(b)
}

func dedupAndSortMarketBars(symbol string, in []timeline.BarPayload) ([]timeline.BarPayload, error) {
	byDate := make(map[int]timeline.BarPayload, len(in))
	out := make([]timeline.BarPayload, 0, len(in))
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

func applyDelistFlags(bars []timeline.BarPayload, delist DelistInfo) timeline.Date {
	if !delist.IsDelisted {
		return timeline.Date{}
	}
	if !delist.DelistDate.IsZero() {
		markDelistedFrom(bars, delist.DelistDate, false)
		return delist.DelistDate
	}
	var tLast timeline.Date
	for i := range bars {
		if !isBarDelisted(bars[i]) && !isBarHalted(bars[i]) {
			tLast = bars[i].Date
		}
	}
	markDelistedFrom(bars, tLast, true)
	if tLast.IsZero() {
		return timeline.Date{}
	}
	cal, _ := spec.CalendarByName("KRX")
	return cal.AddTradingDays(tLast, 1)
}

func markDelistedFrom(bars []timeline.BarPayload, ref timeline.Date, strictlyAfter bool) {
	for i := range bars {
		match := ref.IsZero() || (!strictlyAfter && !bars[i].Date.Before(ref)) || (strictlyAfter && bars[i].Date.After(ref))
		if match {
			bars[i].Flags = setBarFlag(bars[i].Flags, timeline.FactFlagBarDelisted, true)
			bars[i].Flags = setBarFlag(bars[i].Flags, timeline.FactFlagBarVerifiedRaw, false)
		}
	}
}

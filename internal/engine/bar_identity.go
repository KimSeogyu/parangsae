package engine

import (
	"slices"

	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type barSlot struct {
	startUs timeline.UtcMicros
	series  int64
}

const barSeriesPerDay = 1 << 16

func slotOf(bar pit.MarketBar) barSlot {
	slot := barSlot{series: int64(bar.Date.Int())*barSeriesPerDay + int64(bar.Interval)<<8 + int64(bar.Session)}
	if bar.Interval != instrument.Interval1D {
		slot.startUs = BarOpenMicros(bar)
	}
	return slot
}

func compareBarSlots(a, b barSlot) int {
	return firstNonZero(cmpInt64(a.series, b.series), cmpInt64(int64(a.startUs), int64(b.startUs)))
}

type offeredBars map[string][]barSlot

func (o offeredBars) offer(bar pit.MarketBar) bool {
	slots := o[bar.Symbol]
	slot := slotOf(bar)
	if n := len(slots); n == 0 || compareBarSlots(slots[n-1], slot) < 0 {
		o[bar.Symbol] = append(slots, slot)
		return true
	}
	i, offered := slices.BinarySearchFunc(slots, slot, compareBarSlots)
	if offered {
		return false
	}
	o[bar.Symbol] = slices.Insert(slots, i, slot)
	return true
}

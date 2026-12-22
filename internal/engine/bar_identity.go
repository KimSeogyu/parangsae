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

func (o offeredBars) find(bar pit.MarketBar) (int, bool) {
	slots, slot := o[bar.Symbol], slotOf(bar)
	if n := len(slots); n == 0 || compareBarSlots(slots[n-1], slot) < 0 {
		return n, false
	}
	return slices.BinarySearchFunc(slots, slot, compareBarSlots)
}

func (rs *runState) offerBar(bar pit.MarketBar) bool {
	i, offered := rs.offeredBars.find(bar)
	if offered {
		return false
	}
	slots := rs.offeredBars[bar.Symbol]
	if len(slots) == cap(slots) {
		slots = slices.Grow(slots, rs.projectedGrowth(len(slots)))
	}
	rs.offeredBars[bar.Symbol] = slices.Insert(slots, i, slotOf(bar))
	return true
}

package engine

import (
	"slices"

	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type barSlot struct {
	startUs  timeline.UtcMicros
	date     int
	interval instrument.BarInterval
	session  instrument.Session
}

func slotOf(bar pit.MarketBar) barSlot {
	slot := barSlot{date: bar.Date.Int(), interval: bar.Interval, session: bar.Session}
	if bar.Interval != instrument.Interval1D {
		slot.startUs = BarOpenMicros(bar)
	}
	return slot
}

func compareBarSlots(a, b barSlot) int {
	return firstNonZero(
		a.date-b.date,
		cmpInt64(int64(a.startUs), int64(b.startUs)),
		int(a.interval)-int(b.interval),
		int(a.session)-int(b.session),
	)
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

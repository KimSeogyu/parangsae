package fchart

import (
	"parangsae/internal/fixed"
	"parangsae/internal/pit"
)

const maxAdjOHLCDriftBps int64 = 50

func withinAdjDrift(hi, lo fixed.Price) bool {
	if hi.Ticks() <= lo.Ticks() {
		return true
	}
	diff := hi.Ticks() - lo.Ticks()
	bps, err := fixed.MulDivCeil(diff, fixed.BpsDenom, hi.Ticks())
	return err == nil && bps <= maxAdjOHLCDriftBps
}

func normalizeAdjustedBar(bar *pit.MarketBar) bool {
	po, ph, pl, pc := bar.RawOpen, bar.RawHigh, bar.RawLow, bar.RawClose
	if po.IsZero() || ph.IsZero() || pl.IsZero() || pc.IsZero() || pl.Ticks() > ph.Ticks() {
		return false
	}
	maxOC := po
	if pc.Ticks() > maxOC.Ticks() {
		maxOC = pc
	}
	minOC := po
	if pc.Ticks() < minOC.Ticks() {
		minOC = pc
	}
	if ph.Ticks() < maxOC.Ticks() {
		if !withinAdjDrift(maxOC, ph) {
			return false
		}
		ph = maxOC
	}
	if pl.Ticks() > minOC.Ticks() {
		if !withinAdjDrift(pl, minOC) {
			return false
		}
		pl = minOC
	}
	bar.RawHigh = ph
	bar.RawLow = pl
	return true
}

package fchart

import (
	"fmt"

	"parangsae/internal/fixed"
	"parangsae/internal/pit"
)

const maxAdjOHLCDriftBps int64 = 50

func driftWithinLimit(diffTicks, baseTicks int64) bool {
	bps, err := fixed.MulDivCeil(diffTicks, fixed.BpsDenom, baseTicks)
	return err == nil && bps <= maxAdjOHLCDriftBps
}

func normalizeAdjustedOHLC(bar pit.MarketBar) (pit.MarketBar, bool) {
	po, ph, pl, pc := bar.RawOpen, bar.RawHigh, bar.RawLow, bar.RawClose
	if po.IsZero() || ph.IsZero() || pl.IsZero() || pc.IsZero() || pl.Ticks() > ph.Ticks() {
		return bar, false
	}
	maxOC, minOC := po, pc
	if pc.Ticks() > po.Ticks() {
		maxOC, minOC = pc, po
	}
	if ph.Ticks() < maxOC.Ticks() {
		if !driftWithinLimit(maxOC.Ticks()-ph.Ticks(), maxOC.Ticks()) {
			return bar, false
		}
		bar.RawHigh = maxOC
	}
	if pl.Ticks() > minOC.Ticks() {
		if !driftWithinLimit(pl.Ticks()-minOC.Ticks(), minOC.Ticks()) {
			return bar, false
		}
		bar.RawLow = minOC
	}
	return bar, true
}

func normalizeBarBounds(bar pit.MarketBar) (pit.MarketBar, error) {
	if bar.IsHalted && bar.RawOpen.IsZero() && bar.RawHigh.IsZero() && bar.RawLow.IsZero() {
		return bar, nil
	}
	if norm, ok := normalizeAdjustedOHLC(bar); ok {
		return norm, nil
	}
	if bar.IsHalted {
		return pit.MarketBar{}, fmt.Errorf("%w: invalid halted OHLC bounds on %s", ErrMalformedItem, bar.Date.ISO())
	}
	return pit.MarketBar{}, fmt.Errorf("%w: invalid OHLC bounds on %s", ErrMalformedItem, bar.Date.ISO())
}

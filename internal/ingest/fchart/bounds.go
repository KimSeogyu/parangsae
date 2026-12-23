package fchart

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const minAdjOHLCDriftWon int64 = 2

type NormalizedRow struct {
	Date  timeline.Date
	Field string
	From  fixed.Price
	To    fixed.Price
}

func krxTickWon(px fixed.Price, market instrument.Market, dt timeline.Date) int64 {
	return instrument.KRXTickSizeWon(px.Ticks()/fixed.Scale, market, dt)
}

func isProvablyUnadjustedRow(market instrument.Market, dt timeline.Date, prices ...fixed.Price) bool {
	for _, px := range prices {
		if krxTickWon(px, market, dt) <= 1 || !instrument.IsOnKRXTickGrid(px, market, dt) {
			return false
		}
	}
	return true
}

func adjustedDriftToleranceTicks(px fixed.Price, market instrument.Market, dt timeline.Date) int64 {
	return max(krxTickWon(px, market, dt), minAdjOHLCDriftWon) * fixed.Scale
}

func normalizeAdjustedOHLC(bar pit.MarketBar) (pit.MarketBar, []NormalizedRow, bool) {
	po, ph, pl, pc := bar.RawOpen, bar.RawHigh, bar.RawLow, bar.RawClose
	if po.IsZero() || ph.IsZero() || pl.IsZero() || pc.IsZero() || pl.Ticks() > ph.Ticks() {
		return bar, nil, false
	}
	maxOC, minOC := po, pc
	if pc.Ticks() > po.Ticks() {
		maxOC, minOC = pc, po
	}
	if ph.Ticks() >= maxOC.Ticks() && pl.Ticks() <= minOC.Ticks() {
		return bar, nil, true
	}
	if isProvablyUnadjustedRow(bar.Market, bar.Date, po, ph, pl, pc) {
		return bar, nil, false
	}
	var rows []NormalizedRow
	if ph.Ticks() < maxOC.Ticks() {
		if maxOC.Ticks()-ph.Ticks() > adjustedDriftToleranceTicks(maxOC, bar.Market, bar.Date) {
			return bar, nil, false
		}
		rows = append(rows, NormalizedRow{Date: bar.Date, Field: "high", From: ph, To: maxOC})
		bar.RawHigh = maxOC
	}
	if pl.Ticks() > minOC.Ticks() {
		if pl.Ticks()-minOC.Ticks() > adjustedDriftToleranceTicks(minOC, bar.Market, bar.Date) {
			return bar, nil, false
		}
		rows = append(rows, NormalizedRow{Date: bar.Date, Field: "low", From: pl, To: minOC})
		bar.RawLow = minOC
	}
	return bar, rows, true
}

func normalizeBarBounds(bar pit.MarketBar) (pit.MarketBar, []NormalizedRow, error) {
	if bar.IsHalted && bar.RawOpen.IsZero() && bar.RawHigh.IsZero() && bar.RawLow.IsZero() {
		return bar, nil, nil
	}
	if norm, rows, ok := normalizeAdjustedOHLC(bar); ok {
		return norm, rows, nil
	}
	if bar.IsHalted {
		return pit.MarketBar{}, nil, fmt.Errorf("%w: invalid halted OHLC bounds on %s", ErrMalformedItem, bar.Date.ISO())
	}
	return pit.MarketBar{}, nil, fmt.Errorf("%w: invalid OHLC bounds on %s", ErrMalformedItem, bar.Date.ISO())
}

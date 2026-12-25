package fchart

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const minAdjOHLCDriftWon int64 = 2

type NormalizedRow struct {
	Date  timeline.Date
	Field string
	From  fixed.Int128
	To    fixed.Int128
}

func isProvablyUnadjustedRow(board spec.Board, dt timeline.Date, prices ...fixed.Int128) bool {
	for _, px := range prices {
		if spec.KRXTickSize(px, board, dt).Cmp(fixed.ScaleInt128) <= 0 || !spec.IsOnKRXTickGrid(px, board, dt) {
			return false
		}
	}
	return true
}

func adjustedDriftTolerance(px fixed.Int128, board spec.Board, dt timeline.Date) fixed.Int128 {
	tick := spec.KRXTickSize(px, board, dt)
	minDrift, _ := fixed.Int128FromInt(minAdjOHLCDriftWon)
	if tick.Cmp(minDrift) > 0 {
		return tick
	}
	return minDrift
}

func clampHighDrift(bar *timeline.BarPayload, maxOC fixed.Int128, board spec.Board) (NormalizedRow, bool, bool) {
	if bar.High.Cmp(maxOC) >= 0 {
		return NormalizedRow{}, false, true
	}
	diff, err := maxOC.Sub(bar.High)
	if err != nil || diff.Cmp(adjustedDriftTolerance(maxOC, board, bar.Date)) > 0 {
		return NormalizedRow{}, false, false
	}
	row := NormalizedRow{Date: bar.Date, Field: "high", From: bar.High, To: maxOC}
	bar.High = maxOC
	return row, true, true
}

func clampLowDrift(bar *timeline.BarPayload, minOC fixed.Int128, board spec.Board) (NormalizedRow, bool, bool) {
	if bar.Low.Cmp(minOC) <= 0 {
		return NormalizedRow{}, false, true
	}
	diff, err := bar.Low.Sub(minOC)
	if err != nil || diff.Cmp(adjustedDriftTolerance(minOC, board, bar.Date)) > 0 {
		return NormalizedRow{}, false, false
	}
	row := NormalizedRow{Date: bar.Date, Field: "low", From: bar.Low, To: minOC}
	bar.Low = minOC
	return row, true, true
}

func normalizeAdjustedOHLC(bar timeline.BarPayload, board spec.Board) (timeline.BarPayload, []NormalizedRow, bool) {
	po, ph, pl, pc := bar.Open, bar.High, bar.Low, bar.Close
	if po.IsZero() || ph.IsZero() || pl.IsZero() || pc.IsZero() || pl.Cmp(ph) > 0 {
		return bar, nil, false
	}
	maxOC, minOC := po, pc
	if pc.Cmp(po) > 0 {
		maxOC, minOC = pc, po
	}
	if ph.Cmp(maxOC) >= 0 && pl.Cmp(minOC) <= 0 {
		return bar, nil, true
	}
	if isProvablyUnadjustedRow(board, bar.Date, po, ph, pl, pc) {
		return bar, nil, false
	}
	var rows []NormalizedRow
	if row, changed, ok := clampHighDrift(&bar, maxOC, board); !ok {
		return bar, nil, false
	} else if changed {
		rows = append(rows, row)
	}
	if row, changed, ok := clampLowDrift(&bar, minOC, board); !ok {
		return bar, nil, false
	} else if changed {
		rows = append(rows, row)
	}
	return bar, rows, true
}

func normalizeBarBounds(bar timeline.BarPayload, board spec.Board) (timeline.BarPayload, []NormalizedRow, error) {
	halted := bar.Flags&timeline.FactFlagBarHalted != 0
	if halted && bar.Open.IsZero() && bar.High.IsZero() && bar.Low.IsZero() {
		return bar, nil, nil
	}
	if norm, rows, ok := normalizeAdjustedOHLC(bar, board); ok {
		return norm, rows, nil
	}
	if halted {
		return timeline.BarPayload{}, nil, fmt.Errorf("%w: invalid halted OHLC bounds on %s", ErrMalformedItem, bar.Date.ISO())
	}
	return timeline.BarPayload{}, nil, fmt.Errorf("%w: invalid OHLC bounds on %s", ErrMalformedItem, bar.Date.ISO())
}

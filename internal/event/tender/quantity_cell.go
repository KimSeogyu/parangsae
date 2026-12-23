package tender

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type targetCell struct {
	qty    fixed.Qty
	pctBps fixed.Bps
	hasPct bool
}

func maximumQtySegment(cell string) (string, bool) {
	if m := reStatedMaximumQty.FindStringSubmatchIndex(cell); m != nil {
		return cell[m[2]:], true
	}
	if reLeadingMinimumLabel.MatchString(cell) {
		return "", false
	}
	if m := reQtyRangeUpper.FindStringSubmatchIndex(cell); m != nil {
		return cell[m[2]:], true
	}
	return cell, true
}

func parseTargetQtyCell(cell string) (fixed.Qty, bool) {
	target, ok := parseTargetCell(cell)
	return target.qty, ok
}

func parseTargetCell(cell string) (targetCell, bool) {
	segment, ok := maximumQtySegment(reSpacedThousands.ReplaceAllString(cell, "$1,$2"))
	if !ok {
		return targetCell{}, false
	}
	qty, ok := parseQtyCell(segment)
	if !ok {
		return targetCell{}, false
	}
	out := targetCell{qty: qty}
	if m := reCellPct.FindStringSubmatch(segment); m != nil {
		stated := m[1]
		if m[2] != "" {
			stated = m[2]
		}
		out.pctBps, out.hasPct = pctToBps(stated)
	}
	return out, true
}

func pctToBps(stated string) (fixed.Bps, bool) {
	ticks, err := fixed.ParseDecimal(truncateDecimal8(strings.ReplaceAll(stated, " ", "")))
	if err != nil {
		return fixed.Bps{}, false
	}
	bps, err := fixed.MulDivFloor(ticks, 100, fixed.Scale)
	if err != nil {
		return fixed.Bps{}, false
	}
	return fixed.NewBps(bps), true
}

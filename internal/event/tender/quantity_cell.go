package tender

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type targetCell struct {
	qty    fixed.Int128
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

func parseTargetQtyCell(cell string) (fixed.Int128, bool) {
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
		if sb, ok := pctToBps(stated); ok {
			if b, err := fixed.NewBps(sb.Int64()); err == nil {
				out.pctBps, out.hasPct = b, true
			}
		}
	}
	return out, true
}

func pctToBps(stated string) (fixed.SignedBps, bool) {
	val, err := fixed.ParseInt128(truncateDecimal8(strings.ReplaceAll(stated, " ", "")))
	if err != nil {
		return fixed.SignedBps{}, false
	}
	bpsVal, err := val.MulDivFloor(fixed.Int128FromRaw(100), fixed.ScaleInt128)
	if err != nil {
		return fixed.SignedBps{}, false
	}
	bps, err := bpsVal.RawToInt64()
	if err != nil {
		return fixed.SignedBps{}, false
	}
	return fixed.NewSignedBps(bps), true
}

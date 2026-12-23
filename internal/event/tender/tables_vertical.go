package tender

import (
	"strings"
	"unicode/utf8"
)

type verticalOfferCols struct {
	priceOff int
	qtyOff   int
	endOff   int
}

func nonEmptyTrimmedLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		if s := strings.TrimSpace(ln); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func isShortCell(cell string, maxRunes int) bool {
	return utf8.RuneCountInString(cell) <= maxRunes
}

func isClassHeaderCell(cell string) bool {
	return containsAnySubstring(cell, []string{"류", "구"}) && reClassColHdr.MatchString(cell)
}

func isOfferPriceHeaderCell(cell string) bool {
	if !strings.Contains(cell, "격") {
		return false
	}
	loc := reOfferPriceAnchor.FindStringIndex(cell)
	return loc != nil && !reOfferPriceSkipTail.MatchString(cell[loc[1]:])
}

func isTargetQtyHeaderCell(cell string) bool {
	return strings.Contains(cell, "예") && reTargetQtyAnchor.MatchString(cell) && !strings.Contains(cell, "최소")
}

func (cols *verticalOfferCols) absorbHeaderCell(off int, cell string) bool {
	if !isShortCell(cell, 24) {
		return false
	}
	switch {
	case cols.priceOff < 0 && isOfferPriceHeaderCell(cell):
		cols.priceOff = off
	case cols.qtyOff < 0 && isTargetQtyHeaderCell(cell):
		cols.qtyOff = off
	case !rePayCellAnchor.MatchString(cell):
		return false
	}
	cols.endOff = off
	return true
}

func findVerticalOfferCols(window []string) (verticalOfferCols, bool) {
	cols := verticalOfferCols{priceOff: -1, qtyOff: -1}
	for off := 1; off <= 4 && off < len(window); off++ {
		if !cols.absorbHeaderCell(off, window[off]) {
			break
		}
	}
	return cols, cols.priceOff >= 0 && cols.qtyOff >= 0
}

func verticalRowMatchesClass(label string, wantPreferred bool) bool {
	isCom := reCommonKeyword.MatchString(label)
	isPrf := rePrefKeyword.MatchString(label) || strings.Contains(label, "기타주")
	if wantPreferred {
		return !isCom || isPrf
	}
	return !isPrf || isCom
}

func readVerticalOfferRow(window []string, wantPreferred bool) multiColOffer {
	cols, ok := findVerticalOfferCols(window)
	if !ok {
		return multiColOffer{}
	}
	rowStart := cols.endOff + 1
	if rowStart+cols.endOff >= len(window) || !verticalRowMatchesClass(window[rowStart], wantPreferred) {
		return multiColOffer{}
	}
	var out multiColOffer
	if px, ok := parsePriceCell(window[rowStart+cols.priceOff]); ok && !px.IsZero() {
		out.price, out.hasPrice = px, true
	}
	if q, ok := parseTargetQtyCell(window[rowStart+cols.qtyOff]); ok && !q.IsZero() {
		out.qty, out.hasQty = q, true
	}
	return out
}

func extractVerticalOfferTable(lines []string, wantPreferred bool) multiColOffer {
	cells := nonEmptyTrimmedLines(lines)
	for i := 0; i+4 < len(cells); i++ {
		if !isShortCell(cells[i], 20) || !isClassHeaderCell(cells[i]) {
			continue
		}
		if out := readVerticalOfferRow(cells[i:], wantPreferred); out.hasPrice || out.hasQty {
			return out
		}
	}
	return multiColOffer{}
}

func isVerticalResultHeader(target, tendered, bought string) bool {
	if !isShortCell(target, 20) || !isShortCell(tendered, 20) || !isShortCell(bought, 20) {
		return false
	}
	return reTargetQtyAnchor.MatchString(target) &&
		reTenderedQtyAnchor.MatchString(tendered) &&
		reBoughtQtyAnchor.MatchString(reTargetQtyAnchor.ReplaceAllString(bought, " "))
}

func extractVerticalResultQtys(lines []string, wantPreferred bool) multiColResult {
	cells := nonEmptyTrimmedLines(lines)
	for i := 0; i+6 <= len(cells); i++ {
		if !isVerticalResultHeader(cells[i], cells[i+1], cells[i+2]) {
			continue
		}
		rows := collectVerticalResultRows(cells[i+3:])
		if chosen := selectClassSlice(rows, wantPreferred, false); chosen != nil {
			return readResultRowQtys(chosen, resultPipeCols{tCol: 0, eCol: 1, bCol: 2})
		}
	}
	return multiColResult{}
}

func collectVerticalResultRows(cells []string) classRows {
	var rows classRows
	for at := 0; at < len(cells); at += 3 {
		label := ""
		if !reShareCountCell.MatchString(cells[at]) {
			label = cells[at]
			at++
		}
		if at+3 > len(cells) || !areShareCountCells(cells[at:at+3]) {
			break
		}
		assignResultPipeRow(label, cells[at:at+3], &rows)
	}
	return rows
}

func areShareCountCells(cells []string) bool {
	for _, c := range cells {
		if !reShareCountCell.MatchString(c) {
			return false
		}
	}
	return true
}

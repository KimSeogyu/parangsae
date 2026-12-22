package tender

import (
	"strings"
	"unicode/utf8"

	"parangsae/internal/fixed"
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

func isOfferPriceHeaderCell(cell string) bool {
	loc := reOfferPriceAnchor.FindStringIndex(cell)
	return loc != nil && !reOfferPriceSkipTail.MatchString(cell[loc[1]:])
}

func isTargetQtyHeaderCell(cell string) bool {
	return reTargetQtyAnchor.MatchString(cell) && !strings.Contains(cell, "최소")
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
	qtyCell := strings.TrimSpace(strings.TrimPrefix(window[rowStart+cols.qtyOff], "최대"))
	if q, ok := parseQtyCell(qtyCell); ok && !q.IsZero() {
		out.qty, out.hasQty = q, true
	}
	return out
}

func extractVerticalOfferTable(lines []string, wantPreferred bool) multiColOffer {
	cells := nonEmptyTrimmedLines(lines)
	for i := 0; i+4 < len(cells); i++ {
		if !reClassColHdr.MatchString(cells[i]) || !isShortCell(cells[i], 20) {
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

func parseVerticalResultQtyCell(cell string) (fixed.Qty, bool) {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(cell, " "))
	if idx := strings.IndexByte(cleaned, '('); idx > 0 {
		cleaned = strings.TrimSpace(cleaned[:idx])
	}
	return parseQtyCell(cleaned)
}

func readVerticalResultQtys(values []string) multiColResult {
	tq, tok := parseVerticalResultQtyCell(values[0])
	eq, eok := parseVerticalResultQtyCell(values[1])
	bq, bok := parseVerticalResultQtyCell(values[2])
	if !tok || !eok || !bok {
		return multiColResult{}
	}
	return multiColResult{target: tq, tendered: eq, bought: bq, ok: true}
}

func extractVerticalResultQtys(lines []string) multiColResult {
	cells := nonEmptyTrimmedLines(lines)
	for i := 0; i+6 < len(cells); i++ {
		if !isVerticalResultHeader(cells[i], cells[i+1], cells[i+2]) {
			continue
		}
		valStart := i + 3
		if _, isQty := parseVerticalResultQtyCell(cells[valStart]); !isQty {
			valStart++
		}
		if out := readVerticalResultQtys(cells[valStart : valStart+3]); out.ok {
			return out
		}
	}
	return multiColResult{}
}

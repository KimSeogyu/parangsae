package tender

import (
	"strings"

	"parangsae/internal/fixed"
)

type multiColOffer struct {
	price    fixed.Price
	qty      fixed.Qty
	hasPrice bool
	hasQty   bool
}

type multiColResult struct {
	target   fixed.Qty
	tendered fixed.Qty
	bought   fixed.Qty
	ok       bool
}

type offerPipeCols struct {
	classCol int
	priceCol int
	qtyCol   int
}

type resultPipeCols struct {
	classCol int
	tCol     int
	eCol     int
	bCol     int
	matched  int
}

func rowHasPositivePriceOrQty(cells []string, cols offerPipeCols) bool {
	if cols.priceCol >= 0 && cols.priceCol < len(cells) {
		if px, ok := parsePriceCell(cells[cols.priceCol]); ok && !px.IsZero() {
			return true
		}
	}
	if cols.qtyCol >= 0 && cols.qtyCol < len(cells) {
		if q, ok := parseQtyCell(cells[cols.qtyCol]); ok && !q.IsZero() {
			return true
		}
	}
	return false
}

func hasPositiveNumberToken(row string) bool {
	for _, tok := range rePlainCommaOrInt.FindAllString(reFootnoteOrPerShare.ReplaceAllString(row, " "), -1) {
		if v, err := parseCommaInt(tok); err == nil && v > 0 {
			return true
		}
	}
	return false
}

func rankOfThree(target, other1, other2 int) int {
	rank := 0
	if target > other1 {
		rank++
	}
	if target > other2 {
		rank++
	}
	return rank
}

func extractMultiColOfferTable(txt string, wantPreferred bool) multiColOffer {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(txt, "\r\n", "\n"), "\r", "\n"), "\n")
	if out := extractVerticalOfferTable(lines, wantPreferred); out.hasPrice || out.hasQty {
		return out
	}
	for i := 0; i+1 < len(lines); i++ {
		hdr := strings.TrimSpace(lines[i])
		if hdr == "" {
			continue
		}
		var out multiColOffer
		if strings.Contains(hdr, "|") {
			out = extractPipeOfferTable(lines[i+1:], hdr, wantPreferred)
		} else {
			out = extractWSOfferTable(lines[i+1:], hdr, wantPreferred)
		}
		if out.hasPrice || out.hasQty {
			return out
		}
	}
	return multiColOffer{}
}

func extractPipeOfferTable(afterLines []string, hdr string, wantPreferred bool) multiColOffer {
	cols, ok := findOfferPipeCols(splitPipeRow(hdr))
	if !ok {
		return multiColOffer{}
	}
	chosen := pickOfferPipeRow(afterLines, cols, wantPreferred)
	if chosen == nil {
		return multiColOffer{}
	}
	var out multiColOffer
	if cols.priceCol >= 0 && cols.priceCol < len(chosen) {
		out.price, out.hasPrice = parsePriceCell(chosen[cols.priceCol])
	}
	if cols.qtyCol >= 0 && cols.qtyCol < len(chosen) {
		out.qty, out.hasQty = parseQtyCell(chosen[cols.qtyCol])
	}
	return out
}

func findOfferPipeCols(hdrCells []string) (offerPipeCols, bool) {
	if len(hdrCells) < 2 {
		return offerPipeCols{}, false
	}
	cols := offerPipeCols{classCol: -1, priceCol: -1, qtyCol: -1}
	for idx, c := range hdrCells {
		updateOfferPipeCol(&cols, idx, strings.TrimSpace(c))
	}
	if cols.qtyCol < 0 {
		cols.qtyCol = findAnyTargetQtyCol(hdrCells)
	}
	ok := (cols.priceCol >= 0 && cols.qtyCol >= 0 && cols.priceCol != cols.qtyCol) ||
		(cols.classCol >= 0 && (cols.priceCol >= 0 || cols.qtyCol >= 0))
	return cols, ok
}

func updateOfferPipeCol(cols *offerPipeCols, idx int, ct string) {
	if cols.classCol < 0 && reClassColHdr.MatchString(ct) {
		cols.classCol = idx
	}
	if cols.priceCol < 0 && isOfferPriceHeaderCell(ct) {
		cols.priceCol = idx
	}
	if cols.qtyCol < 0 && isTargetQtyHeaderCell(ct) {
		cols.qtyCol = idx
	}
}

func findAnyTargetQtyCol(hdrCells []string) int {
	for idx, c := range hdrCells {
		if reTargetQtyAnchor.MatchString(c) {
			return idx
		}
	}
	return -1
}

type classRows struct {
	common   []string
	pref     []string
	fallback []string
}

func pickOfferPipeRow(afterLines []string, cols offerPipeCols, wantPreferred bool) []string {
	var rows classRows
	limit := min(len(afterLines), 8)
	for j := 0; j < limit; j++ {
		rowStr := strings.TrimSpace(afterLines[j])
		if rowStr == "" || isPipeSeparatorRow(rowStr) {
			continue
		}
		if !strings.Contains(rowStr, "|") {
			break
		}
		cells := splitPipeRow(rowStr)
		labelCell := cells[0]
		if cols.classCol >= 0 && cols.classCol < len(cells) {
			labelCell = cells[cols.classCol]
		}
		if reTotalRowLabel.MatchString(strings.TrimSpace(labelCell)) {
			continue
		}
		assignOfferPipeRow(labelCell, cells, cols, &rows)
	}
	return selectClassSlice(rows, wantPreferred, true)
}

func assignOfferPipeRow(labelCell string, cells []string, cols offerPipeCols, rows *classRows) {
	isCom := reCommonKeyword.MatchString(labelCell)
	isPrf := rePrefKeyword.MatchString(labelCell) || strings.Contains(labelCell, "기타주")
	switch {
	case isCom && rows.common == nil:
		rows.common = cells
	case isPrf && rows.pref == nil:
		rows.pref = cells
	case !isCom && !isPrf && rows.fallback == nil && rowHasPositivePriceOrQty(cells, cols):
		rows.fallback = cells
	}
}

func selectClassSlice(rows classRows, wantPreferred, strictNoCross bool) []string {
	if wantPreferred {
		if rows.pref != nil {
			return rows.pref
		}
		if !strictNoCross || rows.common == nil {
			return rows.fallback
		}
		return nil
	}
	if rows.common != nil {
		return rows.common
	}
	if !strictNoCross || rows.pref == nil {
		return rows.fallback
	}
	return nil
}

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

func wsOfferColumnRanks(hdr string, priceLoc, qtyLoc []int) [2]int {
	targets := [2][]int{priceLoc, qtyLoc}
	var ranks [2]int
	skipped := reWsSkippedOfferColHdr.FindAllStringIndex(hdr, -1)
	for i, t := range targets {
		for _, sk := range skipped {
			if sk[0] < t[0] {
				ranks[i]++
			}
		}
		if targets[1-i][0] < t[0] {
			ranks[i]++
		}
	}
	return ranks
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
	if cols.priceCol < 0 {
		if loc := reOfferPriceAnchor.FindStringIndex(ct); loc != nil && !reOfferPriceSkipTail.MatchString(ct[loc[1]:]) {
			cols.priceCol = idx
		}
	}
	if cols.qtyCol < 0 && reTargetQtyAnchor.MatchString(ct) && !strings.Contains(ct, "최소") {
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

func extractWSOfferTable(afterLines []string, hdr string, wantPreferred bool) multiColOffer {
	lp, lq, ok := wsOfferHeaderLocs(hdr)
	if !ok {
		return multiColOffer{}
	}
	chosenLine := pickWSOfferLine(afterLines, wantPreferred)
	if chosenLine == "" {
		return multiColOffer{}
	}
	stripped := reFootnoteOrPerShare.ReplaceAllString(reLeadingShareClassPrefix.ReplaceAllString(chosenLine, ""), " ")
	toks := reWsOfferCellTok.FindAllString(stripped, -1)
	if len(toks) < 2 {
		return multiColOffer{}
	}
	ranks := wsOfferColumnRanks(hdr, lp, lq)
	if ranks[0] >= len(toks) || ranks[1] >= len(toks) {
		return multiColOffer{}
	}
	px, gotPx := parsePriceCell(toks[ranks[0]])
	qty, gotQty := parseQtyCell(toks[ranks[1]])
	return multiColOffer{price: px, qty: qty, hasPrice: gotPx, hasQty: gotQty}
}

func wsOfferHeaderLocs(hdr string) ([]int, []int, bool) {
	lp := reOfferPriceAnchor.FindStringIndex(hdr)
	lq := reTargetQtyAnchor.FindStringIndex(hdr)
	if lp == nil || lq == nil || reOfferPriceSkipTail.MatchString(hdr[lp[1]:]) {
		return nil, nil, false
	}
	midStart, midEnd := lp[1], lq[0]
	if lq[0] < lp[0] {
		midStart, midEnd = lq[1], lp[0]
	}
	if midEnd < midStart {
		return nil, nil, false
	}
	between := reFootnoteOrPerShare.ReplaceAllString(hdr[midStart:midEnd], " ")
	for k := 0; k < len(between); k++ {
		if between[k] >= '0' && between[k] <= '9' {
			return nil, nil, false
		}
	}
	return lp, lq, true
}

func pickWSOfferLine(afterLines []string, wantPreferred bool) string {
	var commonLine, prefLine, fallbackLine string
	limit := min(len(afterLines), 6)
	for j := 0; j < limit; j++ {
		rowStr := strings.TrimSpace(afterLines[j])
		if rowStr == "" {
			if commonLine != "" || prefLine != "" || fallbackLine != "" {
				break
			}
			continue
		}
		if reRomanSectionHdr.MatchString(rowStr) || rePeriodAnchor.MatchString(rowStr) || reSettleAnchor.MatchString(rowStr) {
			break
		}
		assignWSOfferLine(rowStr, &commonLine, &prefLine, &fallbackLine)
	}
	return selectWSOfferLine(commonLine, prefLine, fallbackLine, wantPreferred)
}

func assignWSOfferLine(rowStr string, com, pref, fb *string) {
	isCom := reCommonKeyword.MatchString(rowStr)
	isPrf := rePrefKeyword.MatchString(rowStr) || strings.Contains(rowStr, "기타주")
	switch {
	case isCom && *com == "":
		*com = rowStr
	case isPrf && *pref == "":
		*pref = rowStr
	case !isCom && !isPrf && *fb == "" && !strings.HasPrefix(rowStr, "합계") && !strings.HasPrefix(rowStr, "총계") && hasPositiveNumberToken(rowStr):
		*fb = rowStr
	}
}

func selectWSOfferLine(com, pref, fb string, wantPreferred bool) string {
	if wantPreferred {
		if pref != "" {
			return pref
		}
		if com == "" {
			return fb
		}
		return ""
	}
	if com != "" {
		return com
	}
	if pref == "" {
		return fb
	}
	return ""
}

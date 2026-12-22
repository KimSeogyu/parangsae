package tender

import (
	"strings"

	"parangsae/internal/fixed"
)

type verticalOfferHeader struct {
	priceOff int
	qtyOff   int
	endOff   int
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

func nonEmptyTrimmedLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		if s := strings.TrimSpace(ln); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func classifyVerticalOfferCell(cell string, hdr *verticalOfferHeader, off int) bool {
	if len([]rune(cell)) > 24 {
		return false
	}
	if hdr.priceOff < 0 {
		if loc := reOfferPriceAnchor.FindStringIndex(cell); loc != nil && !reOfferPriceSkipTail.MatchString(cell[loc[1]:]) {
			hdr.priceOff = off
			hdr.endOff = off
			return true
		}
	}
	if hdr.qtyOff < 0 && reTargetQtyAnchor.MatchString(cell) && !strings.Contains(cell, "최소") {
		hdr.qtyOff = off
		hdr.endOff = off
		return true
	}
	if rePayCellAnchor.MatchString(cell) {
		hdr.endOff = off
		return true
	}
	return false
}

func matchVerticalOfferHeader(nonEmpty []string, idx int) (verticalOfferHeader, bool) {
	if !reClassColHdr.MatchString(nonEmpty[idx]) || len([]rune(nonEmpty[idx])) > 20 {
		return verticalOfferHeader{}, false
	}
	hdr := verticalOfferHeader{priceOff: -1, qtyOff: -1}
	limit := min(4, len(nonEmpty)-idx-1)
	for off := 1; off <= limit; off++ {
		if !classifyVerticalOfferCell(nonEmpty[idx+off], &hdr, off) {
			break
		}
	}
	return hdr, hdr.priceOff >= 0 && hdr.qtyOff >= 0
}

func classMatchesWant(label string, wantPreferred bool) bool {
	isCom := reCommonKeyword.MatchString(label)
	isPrf := rePrefKeyword.MatchString(label) || strings.Contains(label, "기타주")
	if wantPreferred {
		return !isCom || isPrf
	}
	return !isPrf || isCom
}

func extractVerticalOfferRow(nonEmpty []string, rowStart int, hdr verticalOfferHeader) multiColOffer {
	var out multiColOffer
	if px, ok := parsePriceCell(nonEmpty[rowStart+hdr.priceOff]); ok && !px.IsZero() {
		out.price = px
		out.hasPrice = true
	}
	qtyStr := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(nonEmpty[rowStart+hdr.qtyOff]), "최대"))
	if q, ok := parseQtyCell(qtyStr); ok && !q.IsZero() {
		out.qty = q
		out.hasQty = true
	}
	return out
}

func extractVerticalOfferTable(lines []string, wantPreferred bool) multiColOffer {
	nonEmpty := nonEmptyTrimmedLines(lines)
	for i := 0; i+4 < len(nonEmpty); i++ {
		hdr, ok := matchVerticalOfferHeader(nonEmpty, i)
		if !ok {
			continue
		}
		rowStart := i + hdr.endOff + 1
		if rowStart+hdr.endOff >= len(nonEmpty) || !classMatchesWant(nonEmpty[rowStart], wantPreferred) {
			continue
		}
		if out := extractVerticalOfferRow(nonEmpty, rowStart, hdr); out.hasPrice || out.hasQty {
			return out
		}
	}
	return multiColOffer{}
}

func isVerticalResultHeader(nonEmpty []string, idx int) bool {
	if !reTargetQtyAnchor.MatchString(nonEmpty[idx]) || len([]rune(nonEmpty[idx])) > 20 {
		return false
	}
	if !reTenderedQtyAnchor.MatchString(nonEmpty[idx+1]) || len([]rune(nonEmpty[idx+1])) > 20 {
		return false
	}
	maskedNext := reTargetQtyAnchor.ReplaceAllString(nonEmpty[idx+2], " ")
	return reBoughtQtyAnchor.MatchString(maskedNext) && len([]rune(nonEmpty[idx+2])) <= 20
}

func extractVerticalResultQtys(lines []string) multiColResult {
	nonEmpty := nonEmptyTrimmedLines(lines)
	for i := 0; i+4 < len(nonEmpty); i++ {
		if !isVerticalResultHeader(nonEmpty, i) {
			continue
		}
		valStart := i + 3
		if valStart+3 >= len(nonEmpty) {
			break
		}
		if _, isQty := parseVerticalResultQtyCell(nonEmpty[valStart]); !isQty {
			valStart++
		}
		if valStart+2 >= len(nonEmpty) {
			continue
		}
		tq, tok := parseVerticalResultQtyCell(nonEmpty[valStart])
		eq, eok := parseVerticalResultQtyCell(nonEmpty[valStart+1])
		bq, bok := parseVerticalResultQtyCell(nonEmpty[valStart+2])
		if tok && eok && bok {
			return multiColResult{target: tq, tendered: eq, bought: bq, ok: true}
		}
	}
	return multiColResult{}
}

func parseVerticalResultQtyCell(cell string) (fixed.Qty, bool) {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(cell, " "))
	if idx := strings.IndexByte(cleaned, '('); idx > 0 {
		cleaned = strings.TrimSpace(cleaned[:idx])
	}
	return parseQtyCell(cleaned)
}

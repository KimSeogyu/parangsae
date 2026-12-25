package tender

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func parsePriceCell(cell string) (fixed.Int128, bool) {
	cleaned := strings.TrimSpace(reFootnoteOrPerShare.ReplaceAllString(cell, " "))
	if cleaned == "" {
		return fixed.Int128{}, false
	}
	if isEmptyPriceCell(cleaned) {
		return fixed.Int128{}, true
	}
	if idx := strings.Index(cleaned, "액면"); idx >= 0 {
		cleaned = cleaned[:idx]
	}
	for _, re := range []*event.Pattern{reOfferPriceWon, reOfferPriceWonParen, reHangulParenNum} {
		if px, ok := priceFromSubmatch(cleaned, re); ok {
			return px, true
		}
	}
	if m := rePlainCommaOrInt.FindStringSubmatchIndex(cleaned); len(m) >= 4 && !isDisallowedBarePriceSuffix(cleaned[m[1]:]) {
		if px, ok := positivePriceFromToken(cleaned[m[2]:m[3]]); ok {
			return px, true
		}
	}
	return fixed.Int128{}, false
}

func isEmptyPriceCell(cleaned string) bool {
	return cleaned == "-" || cleaned == "0" || cleaned == "0원" ||
		strings.Contains(cleaned, "해당사항 없음") || strings.Contains(cleaned, "해당 없음")
}

func priceFromSubmatch(s string, re *event.Pattern) (fixed.Int128, bool) {
	m := re.FindStringSubmatch(s)
	if len(m) != 2 {
		return fixed.Int128{}, false
	}
	return positivePriceFromToken(m[1])
}

func positivePriceFromToken(tok string) (fixed.Int128, bool) {
	v, err := parseCommaInt(tok)
	if err != nil || v <= 0 {
		return fixed.Int128{}, false
	}
	px, err := fixed.Int128FromInt(v)
	if err != nil {
		return fixed.Int128{}, false
	}
	return px, true
}

func extractOfferPriceForClass(txt string, wantPreferred bool) fixed.Int128 {
	targetClassRe, otherClassRe := classRegexPair(wantPreferred)
	for _, loc := range reOfferPriceAnchor.FindAllStringIndex(txt, -1) {
		tail := txt[loc[1]:]
		if reOfferPriceSkipTail.MatchString(tail) {
			continue
		}
		if sub, ok := extractClassSubWindow(tail, targetClassRe, otherClassRe); ok {
			if px, ok := parsePriceCell(sub); ok && !px.IsZero() {
				return px
			}
		}
	}
	return extractOfferPrice(txt)
}

func classRegexPair(wantPreferred bool) (*event.Pattern, *event.Pattern) {
	if wantPreferred {
		return rePrefKeyword, reCommonKeyword
	}
	return reCommonKeyword, rePrefKeyword
}

func extractClassSubWindow(tail string, targetClassRe, otherClassRe *event.Pattern) (string, bool) {
	win := sliceRunes(tail, 120)
	if nl := strings.IndexByte(win, '\n'); nl >= 0 {
		win = win[:nl]
	}
	if !targetClassRe.MatchString(win) || !otherClassRe.MatchString(win) {
		return "", false
	}
	tLoc := targetClassRe.FindStringIndex(win)
	sub := win[tLoc[1]:]
	if oLoc := otherClassRe.FindStringIndex(sub); oLoc != nil {
		sub = sub[:oLoc[0]]
	}
	return sub, true
}

func extractOfferPrice(txt string) fixed.Int128 {
	locs := reOfferPriceAnchor.FindAllStringIndex(txt, -1)
	for _, loc := range locs {
		if px, ok := extractOfferPriceTableTail(txt, loc); ok {
			return px
		}
	}
	for _, loc := range locs {
		if px, ok := extractOfferPriceWonWindow(txt, loc); ok {
			return px
		}
	}
	return fixed.Int128{}
}

func extractOfferPriceTableTail(txt string, loc []int) (fixed.Int128, bool) {
	if isMultiColumnAnchorLine(txt, loc[0], loc[1]) {
		return fixed.Int128{}, false
	}
	tail := txt[loc[1]:]
	if reOfferPriceSkipTail.MatchString(tail) {
		return fixed.Int128{}, false
	}
	m := reOfferPriceTableTail.FindStringSubmatchIndex(tail)
	if len(m) < 6 {
		return fixed.Int128{}, false
	}
	numStr := tail[m[2]:m[3]]
	if numStr == "-" {
		return fixed.Int128{}, false
	}
	hasWon := m[4] >= 0 && m[5] > m[4]
	if !hasWon && isDisallowedBarePriceSuffix(tail[m[1]:]) {
		return fixed.Int128{}, false
	}
	return positivePriceFromToken(numStr)
}

func extractOfferPriceWonWindow(txt string, loc []int) (fixed.Int128, bool) {
	if isMultiColumnAnchorLine(txt, loc[0], loc[1]) {
		return fixed.Int128{}, false
	}
	tail := txt[loc[1]:]
	if reOfferPriceSkipTail.MatchString(tail) {
		return fixed.Int128{}, false
	}
	win := sliceRunes(tail, 120)
	if idx := strings.Index(win, "액면"); idx >= 0 {
		win = win[:idx]
	}
	cleaned := reFootnoteOrPerShare.ReplaceAllString(win, " ")
	if px, ok := priceFromSubmatch(cleaned, reOfferPriceWon); ok {
		return px, true
	}
	return priceFromSubmatch(cleaned, reOfferPriceWonParen)
}

func isMultiColumnAnchorLine(txt string, start, end int) bool {
	lineStart := strings.LastIndexByte(txt[:start], '\n') + 1
	lineEnd := len(txt)
	if nl := strings.IndexByte(txt[end:], '\n'); nl >= 0 {
		lineEnd = end + nl
	}
	line := txt[lineStart:lineEnd]
	if !strings.Contains(line, "|") {
		return false
	}
	cells := splitPipeRow(line)
	if len(cells) < 2 {
		return false
	}
	for _, c := range cells {
		if isDataValuePipeCell(strings.TrimSpace(c)) {
			return false
		}
	}
	return true
}

func isDataValuePipeCell(ct string) bool {
	if ct == "" || isAnchorHeaderCell(ct) {
		return false
	}
	if _, ok := parsePriceCell(ct); ok {
		return true
	}
	_, ok := parseQtyCell(ct)
	return ok
}

func isAnchorHeaderCell(ct string) bool {
	for _, re := range []*event.Pattern{
		reOfferPriceAnchor, reTargetQtyAnchor, reTenderedQtyAnchor,
		reBoughtQtyAnchor, reClassColHdr, rePayCellAnchor,
		rePeriodAnchor, reSettleAnchor,
	} {
		if re.MatchString(ct) {
			return true
		}
	}
	return false
}

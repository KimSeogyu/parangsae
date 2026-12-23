package rights

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func extractIssuePrice(txt string, allowPreferredFallback bool) fixed.Price {
	sideConf, sidePlan := extractSideBySideIssuePrice(txt, allowPreferredFallback)
	if !sideConf.IsZero() {
		return sideConf
	}
	if px := extractPriceForHeader(txt, reConfirmedPriceHeader, reConfirmedPriceStop, allowPreferredFallback); !px.IsZero() {
		return px
	}
	for _, tier := range []*event.Pattern{reSecondPriceHeader, reFirstPriceHeader} {
		if px := extractPriceForHeader(txt, tier, reTieredPriceStop, allowPreferredFallback); !px.IsZero() {
			return px
		}
	}
	if !sidePlan.IsZero() {
		return sidePlan
	}
	if px := extractPriceForHeader(txt, rePlannedPriceHeader, rePlannedPriceStop, allowPreferredFallback); !px.IsZero() {
		return px
	}
	return extractPriceForHeader(txt, reGenericPriceHeader, rePlannedPriceStop, allowPreferredFallback)
}

func parseRightsPriceCell(cell string) fixed.Price {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(cell, " "))
	if cleaned == "" || cleaned == "-" || cleaned == "0" || cleaned == "0원" {
		return fixed.Price{}
	}
	m := rePriceCellTok.FindStringSubmatchIndex(cleaned)
	if len(m) < 4 {
		return fixed.Price{}
	}
	tok := cleaned[m[2]:m[3]]
	if tok == "-" {
		return fixed.Price{}
	}
	hasWon := strings.HasSuffix(strings.TrimSpace(cleaned[m[0]:m[1]]), "원")
	if !hasWon && isDisallowedBarePriceSuffix(cleaned[m[1]:]) {
		return fixed.Price{}
	}
	return priceFromToken(tok)
}

func priceFromToken(tok string) fixed.Price {
	v, err := parseCommaInt(tok)
	if err != nil || v <= 0 {
		return fixed.Price{}
	}
	px, err := fixed.PriceFromInt(v)
	if err != nil {
		return fixed.Price{}
	}
	return px
}

func extractPriceForHeader(txt string, headerRe, stopRe *event.Pattern, allowPreferredFallback bool) fixed.Price {
	for _, loc := range headerRe.FindAllStringIndex(txt, -1) {
		if isPriceMatchSideBySide(txt, loc[0], loc[1]) {
			continue
		}
		tail := txt[loc[1]:]
		if rePriceSkipTail.MatchString(tail) {
			continue
		}
		win := sliceRunes(tail, 160)
		if stop := stopRe.FindStringIndex(win); stop != nil {
			win = win[:stop[0]]
		}
		if px := extractPriceFromWindow(win, allowPreferredFallback); !px.IsZero() {
			return px
		}
	}
	return fixed.Price{}
}

func isPriceMatchSideBySide(txt string, start, end int) bool {
	lineStart := strings.LastIndexByte(txt[:start], '\n') + 1
	lineEnd := len(txt)
	if nl := strings.IndexByte(txt[end:], '\n'); nl >= 0 {
		lineEnd = end + nl
	}
	return isSideBySidePriceHeaderLine(txt[lineStart:lineEnd])
}

func extractPriceFromWindow(win string, allowPreferredFallback bool) fixed.Price {
	if m := reTwoColPriceBlock.FindStringSubmatch(win); len(m) == 3 {
		return parseTwoColPriceMatch(m[1], m[2], allowPreferredFallback)
	}
	if reCommonPriceRow.MatchString(win) {
		if px := matchPriceRow(win, reCommonPriceRow); !px.IsZero() {
			return px
		}
		if allowPreferredFallback {
			return matchPriceRow(win, reOtherPriceRow)
		}
		return fixed.Price{}
	}
	if allowPreferredFallback && reOtherPriceRow.MatchString(win) {
		return matchPriceRow(win, reOtherPriceRow)
	}
	return matchPriceRow(win, reInlinePriceTail)
}

func parseTwoColPriceMatch(commonTok, otherTok string, allowPreferredFallback bool) fixed.Price {
	if commonTok != "-" {
		if px := priceFromToken(commonTok); !px.IsZero() {
			return px
		}
	}
	if allowPreferredFallback && otherTok != "-" {
		return priceFromToken(otherTok)
	}
	return fixed.Price{}
}

func matchPriceRow(win string, re *event.Pattern) fixed.Price {
	m := re.FindStringSubmatchIndex(win)
	if len(m) < 6 {
		return fixed.Price{}
	}
	tok := win[m[2]:m[3]]
	if tok == "-" {
		return fixed.Price{}
	}
	hasWon := m[4] >= 0 && m[5] > m[4]
	if !hasWon && isDisallowedBarePriceSuffix(win[m[1]:]) {
		return fixed.Price{}
	}
	return priceFromToken(tok)
}

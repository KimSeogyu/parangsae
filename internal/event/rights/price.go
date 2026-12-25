package rights

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func extractIssuePrice(txt string, allowPreferredFallback bool) fixed.Int128 {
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

func parseRightsPriceCell(cell string) fixed.Int128 {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(cell, " "))
	if cleaned == "" || cleaned == "-" || cleaned == "0" || cleaned == "0원" {
		return fixed.Int128{}
	}
	m := rePriceCellTok.FindStringSubmatchIndex(cleaned)
	if len(m) < 4 {
		return fixed.Int128{}
	}
	tok := cleaned[m[2]:m[3]]
	if tok == "-" {
		return fixed.Int128{}
	}
	hasWon := strings.HasSuffix(strings.TrimSpace(cleaned[m[0]:m[1]]), "원")
	if !hasWon && isDisallowedBarePriceSuffix(cleaned[m[1]:]) {
		return fixed.Int128{}
	}
	return priceFromToken(tok)
}

func priceFromToken(tok string) fixed.Int128 {
	v, err := parseCommaInt(tok)
	if err != nil || v <= 0 {
		return fixed.Int128{}
	}
	px, err := fixed.Int128FromInt(v)
	if err != nil {
		return fixed.Int128{}
	}
	return px
}

func extractPriceForHeader(txt string, headerRe, stopRe *event.Pattern, allowPreferredFallback bool) fixed.Int128 {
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
	return fixed.Int128{}
}

func isPriceMatchSideBySide(txt string, start, end int) bool {
	lineStart := strings.LastIndexByte(txt[:start], '\n') + 1
	lineEnd := len(txt)
	if nl := strings.IndexByte(txt[end:], '\n'); nl >= 0 {
		lineEnd = end + nl
	}
	return isSideBySidePriceHeaderLine(txt[lineStart:lineEnd])
}

func extractPriceFromWindow(win string, allowPreferredFallback bool) fixed.Int128 {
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
		return fixed.Int128{}
	}
	if allowPreferredFallback && reOtherPriceRow.MatchString(win) {
		return matchPriceRow(win, reOtherPriceRow)
	}
	return matchPriceRow(win, reInlinePriceTail)
}

func parseTwoColPriceMatch(commonTok, otherTok string, allowPreferredFallback bool) fixed.Int128 {
	if commonTok != "-" {
		if px := priceFromToken(commonTok); !px.IsZero() {
			return px
		}
	}
	if allowPreferredFallback && otherTok != "-" {
		return priceFromToken(otherTok)
	}
	return fixed.Int128{}
}

func matchPriceRow(win string, re *event.Pattern) fixed.Int128 {
	m := re.FindStringSubmatchIndex(win)
	if len(m) < 6 {
		return fixed.Int128{}
	}
	tok := win[m[2]:m[3]]
	if tok == "-" {
		return fixed.Int128{}
	}
	hasWon := m[4] >= 0 && m[5] > m[4]
	if !hasWon && isDisallowedBarePriceSuffix(win[m[1]:]) {
		return fixed.Int128{}
	}
	return priceFromToken(tok)
}

package opendart

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var reLeadingDARTYMD = regexp.MustCompile(`^(\d{4})\s*(?:년|[-./])\s*(\d{1,2})\s*(?:월|[-./])\s*(\d{1,2})`)

func isLabelGap(r rune) bool {
	return r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\u00a0' || r == '\u3000'
}

func matchSpacedLabelRest(s string, j int, rest []rune) (int, bool) {
	for k := 0; k < len(rest); {
		if j >= len(s) {
			return 0, false
		}
		next, nw := utf8.DecodeRuneInString(s[j:])
		j += nw
		if isLabelGap(next) {
			continue
		}
		if next != rest[k] {
			return 0, false
		}
		k++
	}
	return j, true
}

func findSpacedLabel(s, label string, from int) (int, int, bool) {
	first, w := utf8.DecodeRuneInString(label)
	rest := []rune(label[w:])
	for i := from; i < len(s); i += w {
		idx := strings.IndexRune(s[i:], first)
		if idx < 0 {
			return 0, 0, false
		}
		i += idx
		if end, ok := matchSpacedLabelRest(s, i+w, rest); ok {
			return i, end, true
		}
	}
	return 0, 0, false
}

func leadingDARTDate(s string) (timeline.Date, bool) {
	trimmed := strings.TrimLeftFunc(s, func(r rune) bool {
		return isLabelGap(r) || r == ':' || r == '：' || r == '|'
	})
	m := reLeadingDARTYMD.FindString(trimmed)
	if m == "" {
		return timeline.Date{}, false
	}
	return parseOpenDARTDate(m)
}

func declaredOriginalFilingDate(plainText string) (timeline.Date, bool) {
	for from := 0; ; {
		start, end, ok := findSpacedLabel(plainText, "최초제출일", from)
		if !ok {
			return timeline.Date{}, false
		}
		from = end
		lineStart := strings.LastIndexByte(plainText[:start], '\n') + 1
		if strings.Contains(stripInlineSpaces(plainText[lineStart:start]), "정정대상") {
			return leadingDARTDate(plainText[end:])
		}
	}
}

func tenderOfferPeriodStart(plainText string) (timeline.Date, bool) {
	for from := 0; ; {
		_, end, ok := findSpacedLabel(plainText, "공개매수기간", from)
		if !ok {
			return timeline.Date{}, false
		}
		from = end
		if dt, ok := leadingDARTDate(plainText[end:]); ok {
			return dt, true
		}
	}
}

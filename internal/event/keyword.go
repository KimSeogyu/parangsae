package event

import "strings"

var keywordNegationCues = []string{
	"없음",
	"없습니다",
	"없다",
	"없이",
	"아니",
	"않",
	"안함",
	"안합",
	"해당없",
	"해당사항없",
	"미해당",
	"미발행",
	"미실시",
	"미발생",
	"제외",
	"불가",
	"금지",
	"여부",
	"될수",
	"할수",
	"가능",
	"경우",
}

func isClauseSeparator(text string, i int) bool {
	c := text[i]
	if c == '\n' || c == '\r' || c == ',' || c == ';' || c == '|' || c == ')' || c == ']' {
		return true
	}
	if c != '.' {
		return false
	}
	prevDigit := i > 0 && isASCIIDigit(text[i-1])
	nextDigit := i+1 < len(text) && isASCIIDigit(text[i+1])
	return !prevDigit || !nextDigit
}

func splitKeywordClauses(text string) []string {
	var clauses []string
	var cur strings.Builder
	for i := 0; i < len(text); i++ {
		if isClauseSeparator(text, i) {
			if cur.Len() > 0 {
				clauses = append(clauses, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(text[i])
	}
	if cur.Len() > 0 {
		clauses = append(clauses, cur.String())
	}
	return clauses
}

func isNegatedKeywordTail(tail string) bool {
	tailRunes := []rune(tail)
	if len(tailRunes) > 24 {
		tail = string(tailRunes[:24])
	}
	for _, neg := range keywordNegationCues {
		if strings.Contains(tail, neg) {
			return true
		}
	}
	return false
}

func clauseHasUnnegatedKeyword(compact, kwCompact string) bool {
	for searchFrom := 0; searchFrom < len(compact); {
		rel := strings.Index(compact[searchFrom:], kwCompact)
		if rel < 0 {
			return false
		}
		next := searchFrom + rel + len(kwCompact)
		if !isNegatedKeywordTail(compact[next:]) {
			return true
		}
		searchFrom = next
	}
	return false
}

func HasUnnegatedKeyword(text string, keywords []string) bool {
	if len(keywords) == 0 {
		return false
	}
	for _, clause := range splitKeywordClauses(text) {
		compact := StripInlineSpaces(clause)
		if compact == "" {
			continue
		}
		for _, kw := range keywords {
			kwCompact := StripInlineSpaces(kw)
			if kwCompact != "" && clauseHasUnnegatedKeyword(compact, kwCompact) {
				return true
			}
		}
	}
	return false
}

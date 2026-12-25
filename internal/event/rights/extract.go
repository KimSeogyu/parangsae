package rights

import (
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func hasRightsWithdrawalPhrase(txt string) bool {
	for _, phrase := range rightsWithdrawalPhrases {
		if hasUnnegatedWithdrawalPhrase(txt, phrase) {
			return true
		}
	}
	return false
}

func hasUnnegatedWithdrawalPhrase(txt, phrase string) bool {
	search := txt
	for {
		idx := strings.Index(search, phrase)
		if idx < 0 {
			return false
		}
		search = search[idx+len(phrase):]
		if !isIgnoredWithdrawalTail(search) {
			return true
		}
	}
}

func isIgnoredWithdrawalTail(clause string) bool {
	if stop := strings.IndexAny(clause, ".\n;,"); stop >= 0 {
		clause = clause[:stop]
	}
	tail := event.StripInlineSpaces(sliceRunes(clause, 20))
	for _, suffix := range rightsHypotheticalSuffixes {
		if strings.HasPrefix(tail, suffix) {
			return true
		}
	}
	for _, neg := range rightsNegatedSubstrings {
		if strings.Contains(tail, neg) {
			return true
		}
	}
	return false
}

func classifyMethod(txt string) MethodKind {
	for _, loc := range reMethodHeader.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 80)
		if m := earliestMethodIn(win); m != MethodUnknown {
			return m
		}
	}
	return earliestMethodIn(txt)
}

func earliestMethodIn(s string) MethodKind {
	bestKind := MethodUnknown
	bestPos := -1
	consider := func(re *event.Pattern, kind MethodKind) {
		loc := re.FindStringIndex(s)
		if loc == nil {
			return
		}
		if bestPos < 0 || loc[0] < bestPos {
			bestPos = loc[0]
			bestKind = kind
		}
	}
	consider(reMethodShareholder, MethodShareholderAllotment)
	consider(reMethodThirdParty, MethodThirdParty)
	consider(reMethodGeneralPublic, MethodGeneralPublic)
	return bestKind
}

func extractNewSharesAndPreferred(txt string, wantPreferred bool) (fixed.Int128, bool) {
	for _, loc := range reNewSharesHeader.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 300)
		if stop := reNewSharesStopBound.FindStringIndex(win); stop != nil {
			win = win[:stop[0]]
		}
		if reTwoColSharesBlock.MatchString(win) {
			if q, pref, ok := extractTwoColNewShares(win, wantPreferred); ok {
				return q, pref
			}
			continue
		}
		if q, pref, ok := extractRowNewShares(win, wantPreferred); ok {
			return q, pref
		}
	}
	return fixed.Int128{}, false
}

func parseShareCellToken(tok string) (int64, bool) {
	if tok == "-" {
		return 0, true
	}
	v, err := parseCommaInt(tok)
	if err != nil {
		return 0, false
	}
	return v, v == 0
}

type shareClassCounts struct {
	cVal        int64
	oVal        int64
	commonFound bool
	commonZero  bool
}

func extractTwoColNewShares(win string, wantPreferred bool) (fixed.Int128, bool, bool) {
	m := reTwoColSharesBlock.FindStringSubmatch(win)
	if len(m) != 3 {
		return fixed.Int128{}, false, false
	}
	cVal, cZero := parseShareCellToken(m[1])
	oVal, _ := parseShareCellToken(m[2])
	return pickShareClassQty(shareClassCounts{cVal: cVal, oVal: oVal, commonFound: true, commonZero: cZero}, wantPreferred)
}

func extractRowNewShares(win string, wantPreferred bool) (fixed.Int128, bool, bool) {
	counts := shareClassCounts{}
	if m := reCommonSharesRow.FindStringSubmatch(win); len(m) == 2 {
		counts.commonFound = true
		counts.cVal, counts.commonZero = parseShareCellToken(m[1])
	}
	counts.oVal = maxOtherSharesVal(win)
	if q, pref, ok := pickShareClassQty(counts, wantPreferred); ok {
		return q, pref, true
	}
	if counts.commonFound {
		return fixed.Int128{}, false, false
	}
	return extractInlineNewShares(win)
}

func maxOtherSharesVal(win string) int64 {
	var otherVal int64
	for _, m := range reOtherSharesRow.FindAllStringSubmatch(win, -1) {
		if len(m) == 2 && m[1] != "-" {
			if v, err := parseCommaInt(m[1]); err == nil && v > otherVal {
				otherVal = v
			}
		}
	}
	return otherVal
}

func pickShareClassQty(counts shareClassCounts, wantPreferred bool) (fixed.Int128, bool, bool) {
	if wantPreferred && counts.oVal > 0 {
		q, _ := fixed.Int128FromInt(counts.oVal)
		return q, true, true
	}
	if counts.cVal > 0 {
		q, _ := fixed.Int128FromInt(counts.cVal)
		return q, false, true
	}
	if counts.oVal > 0 && (!counts.commonFound || counts.commonZero) {
		q, _ := fixed.Int128FromInt(counts.oVal)
		return q, true, true
	}
	return fixed.Int128{}, false, false
}

func extractInlineNewShares(win string) (fixed.Int128, bool, bool) {
	m := reInlineNewShares.FindStringSubmatchIndex(win)
	if len(m) < 6 {
		return fixed.Int128{}, false, false
	}
	tok := win[m[2]:m[3]]
	if tok == "-" {
		return fixed.Int128{}, false, false
	}
	hadJu := m[4] >= 0 && m[5] > m[4]
	if isDisallowedBareQtySuffix(win[m[1]:], hadJu) {
		return fixed.Int128{}, false, false
	}
	v, err := parseCommaInt(tok)
	if err != nil || v <= 0 {
		return fixed.Int128{}, false, false
	}
	q, _ := fixed.Int128FromInt(v)
	return q, false, true
}

func isPreferredKRXCode(stockCode string) bool {
	if len(stockCode) != 6 {
		return false
	}
	for i := 0; i < 5; i++ {
		if stockCode[i] < '0' || stockCode[i] > '9' {
			return false
		}
	}
	last := stockCode[5]
	return (last >= '5' && last <= '9') || (last >= 'A' && last <= 'Z') || (last >= 'a' && last <= 'z')
}

func isDisallowedBarePriceSuffix(after string) bool {
	if len(after) > 0 && (after[0] >= '0' && after[0] <= '9' || after[0] == ',' || after[0] == '.') {
		return true
	}
	trimmed := strings.TrimLeft(after, " \t")
	for _, bad := range []string{"년", "월", "일", "주", "%", "개", "회", "차"} {
		if strings.HasPrefix(trimmed, bad) {
			return true
		}
	}
	return false
}

func isDisallowedBareQtySuffix(after string, hadJu bool) bool {
	if hadJu && strings.HasPrefix(after, "당") {
		return true
	}
	if len(after) > 0 && (after[0] >= '0' && after[0] <= '9' || after[0] == ',' || after[0] == '.') {
		return true
	}
	if hadJu {
		return false
	}
	trimmed := strings.TrimLeft(after, " \t")
	for _, bad := range []string{"원", "년", "월", "일", "%", "개", "회", "차"} {
		if strings.HasPrefix(trimmed, bad) {
			return true
		}
	}
	return false
}

func parseCommaInt(s string) (int64, error) {
	return strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 10, 64)
}

func parseStrictYMD(ys, ms, ds string) timeline.Date {
	y, err1 := strconv.Atoi(ys)
	m, err2 := strconv.Atoi(ms)
	d, err3 := strconv.Atoi(ds)
	if err1 != nil || err2 != nil || err3 != nil {
		return timeline.Date{}
	}
	if y < 1999 || y > 2099 || m < 1 || m > 12 || d < 1 || d > 31 {
		return timeline.Date{}
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != m || t.Day() != d {
		return timeline.Date{}
	}
	return timeline.MakeDate(y, time.Month(m), d)
}

func truncateDecimal12(s string) string {
	idx := strings.IndexByte(s, '.')
	if idx < 0 || len(s)-(idx+1) <= 12 {
		return s
	}
	return s[:idx+1+12]
}

func sliceRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

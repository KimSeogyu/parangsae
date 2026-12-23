package rights

import (
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
)

func isRightsMainPipeHeader(cells []string) bool {
	var hasConf, hasPlan, hasCom, hasOth bool
	for _, c := range cells {
		hasConf = hasConf || reConfirmedPriceHeader.MatchString(c)
		hasPlan = hasPlan || rePlannedPriceHeader.MatchString(c)
		hasCom = hasCom || reCommonClass.MatchString(c)
		hasOth = hasOth || reOtherClass.MatchString(c)
	}
	return (hasConf && hasPlan) || (hasCom && hasOth)
}

func canonicalRightsFieldKey(line string) string {
	m := reRightsCmpRowLabel.FindString(line)
	if m == "" {
		return ""
	}
	suffix := rightsClassSuffix(m)
	switch {
	case reNewSharesHeader.MatchString(m):
		return "new_shares" + suffix
	case reMethodHeader.MatchString(m):
		return "method" + suffix
	case reConfirmedPriceHeader.MatchString(m):
		return "confirmed_price" + suffix
	case rePlannedPriceHeader.MatchString(m):
		return "planned_price" + suffix
	case reGenericPriceHeader.MatchString(m):
		return "generic_price" + suffix
	case reRecordDateAnchor.MatchString(m):
		return "record_date" + suffix
	case reAllotRatioAnchor.MatchString(m):
		return "allot_ratio" + suffix
	case strings.Contains(m, "할인율"):
		return "discount" + suffix
	default:
		return ""
	}
}

func rightsClassSuffix(m string) string {
	if reCommonClass.MatchString(m) {
		return ":common"
	}
	if reOtherClass.MatchString(m) {
		return ":other"
	}
	return ""
}

func projectRightsSpaceComparisonRow(trimmed string, afterSecond bool) (string, bool) {
	if parts := reRightsTabOrSpace.Split(trimmed, -1); len(parts) >= 3 {
		return strings.TrimSpace(parts[0]) + " : " + pickAfterVal(strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2]), afterSecond), true
	}
	label, rest, ok := splitRightsCmpLabelRest(trimmed)
	if !ok {
		return "", false
	}
	if val, ok := pickRightsRecordDateVal(label, rest, afterSecond); ok {
		return label + " : " + val, true
	}
	if val, ok := pickRightsClassPrefixVal(rest, afterSecond); ok {
		return label + " : " + val, true
	}
	if val, ok := pickRightsTokenVal(rest, afterSecond); ok {
		return label + " : " + val, true
	}
	if val, ok := pickRightsMethodVal(label, rest, afterSecond); ok {
		return label + " : " + val, true
	}
	return "", false
}

func splitRightsCmpLabelRest(trimmed string) (string, string, bool) {
	loc := reRightsCmpRowLabel.FindStringIndex(trimmed)
	if loc == nil || loc[0] != 0 {
		return "", "", false
	}
	rawRest := strings.TrimSpace(trimmed[loc[1]:])
	if strings.HasPrefix(rawRest, ":") {
		return "", "", false
	}
	rest := strings.TrimLeft(rawRest, "| \t")
	if rest == "" {
		return "", "", false
	}
	return strings.TrimSpace(trimmed[:loc[1]]), rest, true
}

func pickAfterVal(first, second string, afterSecond bool) string {
	if afterSecond {
		return second
	}
	return first
}

func pickRightsRecordDateVal(label, rest string, afterSecond bool) (string, bool) {
	if !reRecordDateAnchor.MatchString(label) {
		return "", false
	}
	dates := reRightsSingleYMD.FindAllString(rest, -1)
	if len(dates) != 2 {
		return "", false
	}
	return pickAfterVal(dates[0], dates[1], afterSecond), true
}

func pickRightsClassPrefixVal(rest string, afterSecond bool) (string, bool) {
	for _, pref := range []string{"기명식 보통주식", "보통주식", "보통주", "기타주식", "종류주식", "우선주식"} {
		if !strings.HasPrefix(rest, pref) {
			continue
		}
		second := strings.Index(rest[len(pref):], pref)
		if second < 0 {
			continue
		}
		splitAt := len(pref) + second
		return pickAfterVal(strings.TrimSpace(rest[:splitAt]), strings.TrimSpace(rest[splitAt:]), afterSecond), true
	}
	return "", false
}

func pickRightsTokenVal(rest string, afterSecond bool) (string, bool) {
	cleanedRest := reFootnoteTag.ReplaceAllString(rest, " ")
	toks := reRightsCmpValueTok.FindAllString(cleanedRest, -1)
	if len(toks) < 2 {
		return "", false
	}
	return pickAfterVal(strings.TrimSpace(toks[0]), strings.TrimSpace(toks[len(toks)-1]), afterSecond), true
}

func pickRightsMethodVal(label, rest string, afterSecond bool) (string, bool) {
	if !reMethodHeader.MatchString(label) {
		return "", false
	}
	methods := findAllMethodSpans(rest)
	if len(methods) < 2 {
		return "", false
	}
	return pickAfterVal(methods[0], methods[len(methods)-1], afterSecond), true
}

func findAllMethodSpans(s string) []string {
	type span struct {
		pos int
		txt string
	}
	var spans []span
	for _, re := range []*event.Pattern{reMethodShareholder, reMethodThirdParty, reMethodGeneralPublic} {
		for _, loc := range re.FindAllStringIndex(s, -1) {
			spans = append(spans, span{pos: loc[0], txt: s[loc[0]:loc[1]]})
		}
	}
	for i := 0; i < len(spans); i++ {
		for j := i + 1; j < len(spans); j++ {
			if spans[j].pos < spans[i].pos {
				spans[i], spans[j] = spans[j], spans[i]
			}
		}
	}
	out := make([]string, 0, len(spans))
	lastEnd := -1
	for _, sp := range spans {
		if sp.pos < lastEnd {
			continue
		}
		out = append(out, sp.txt)
		lastEnd = sp.pos + len(sp.txt)
	}
	return out
}

func extractRightsItemNum(s string) int {
	m := reRightsItemNum.FindStringSubmatch(s)
	if len(m) != 2 {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

func splitRightsPipeRow(line string) []string {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") {
		trimmed = trimmed[1 : len(trimmed)-1]
	}
	raw := strings.Split(trimmed, "|")
	cells := make([]string, len(raw))
	for i, c := range raw {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

func isRightsPipeSeparatorRow(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || !strings.Contains(trimmed, "-") {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if ch != '-' && ch != '|' && ch != ':' && ch != ' ' && ch != '\t' {
			return false
		}
	}
	return true
}

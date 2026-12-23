package tender

import (
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
)

func canonicalTenderFieldKey(line string) string {
	m := reTenderCmpRowLabel.FindString(line)
	if m == "" {
		return ""
	}
	suffix := tenderClassSuffix(m)
	switch {
	case reOfferPriceAnchor.MatchString(m):
		return "price" + suffix
	case reTargetQtyAnchor.MatchString(m):
		return "target_qty" + suffix
	case reTenderedQtyAnchor.MatchString(m):
		return "tendered_qty" + suffix
	case reBoughtQtyAnchor.MatchString(m):
		return "bought_qty" + suffix
	case rePeriodAnchor.MatchString(m):
		return "period" + suffix
	case reSettleAnchor.MatchString(m):
		return "settle" + suffix
	case rePayCellAnchor.MatchString(m):
		return "pay" + suffix
	case reTenderCondAnchor.MatchString(m):
		return "cond" + suffix
	default:
		return ""
	}
}

func tenderClassSuffix(m string) string {
	if reCommonKeyword.MatchString(m) {
		return ":common"
	}
	if rePrefKeyword.MatchString(m) || strings.Contains(m, "기타주") {
		return ":other"
	}
	return ""
}

func isTenderMainPipeHeader(cells []string) bool {
	if len(cells) < 2 {
		return false
	}
	hasClass := reClassColHdr.MatchString(strings.TrimSpace(cells[0]))
	f := scanTenderPipeHeaderFlags(cells)
	return (f.price && f.target) || (f.tendered && f.bought) || (hasClass && (f.price || f.target || f.pay))
}

type tenderPipeHeaderFlags struct {
	price    bool
	target   bool
	tendered bool
	bought   bool
	pay      bool
}

func scanTenderPipeHeaderFlags(cells []string) tenderPipeHeaderFlags {
	var f tenderPipeHeaderFlags
	for _, c := range cells {
		f.price = f.price || reOfferPriceAnchor.MatchString(c)
		isTarget := reTargetQtyAnchor.MatchString(c)
		f.target = f.target || isTarget
		f.tendered = f.tendered || reTenderedQtyAnchor.MatchString(c)
		f.bought = f.bought || (!isTarget && reBoughtQtyAnchor.MatchString(c))
		f.pay = f.pay || rePayCellAnchor.MatchString(c)
	}
	return f
}

func projectSpaceComparisonRow(trimmed string, labelRe *event.Pattern, afterSecond bool) (string, bool) {
	if parts := reTabOrMultiSpace.Split(trimmed, -1); len(parts) >= 3 {
		return strings.TrimSpace(parts[0]) + " : " + pickAfterVal(strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2]), afterSecond), true
	}
	label, rest, ok := splitCmpLabelRest(trimmed, labelRe)
	if !ok {
		return "", false
	}
	if val, ok := pickCmpDateRangeOrSettle(label, rest, afterSecond); ok {
		return label + " : " + val, true
	}
	if val, ok := pickCmpClassPrefixVal(rest, afterSecond); ok {
		return label + " : " + val, true
	}
	if val, ok := pickCmpTokenOrClauseVal(rest, afterSecond); ok {
		return label + " : " + val, true
	}
	return "", false
}

func splitCmpLabelRest(trimmed string, labelRe *event.Pattern) (string, string, bool) {
	loc := labelRe.FindStringIndex(trimmed)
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

func pickCmpDateRangeOrSettle(label, rest string, afterSecond bool) (string, bool) {
	if ranges := reSimpleDateRange.FindAllString(rest, -1); len(ranges) >= 2 {
		return pickAfterVal(ranges[0], ranges[len(ranges)-1], afterSecond), true
	}
	if !reSettleAnchor.MatchString(label) {
		return "", false
	}
	if strings.Contains(rest, "~") || strings.Contains(rest, "∼") || strings.Contains(rest, "～") {
		return "", false
	}
	if dates := reSimpleSingleYMD.FindAllString(rest, -1); len(dates) == 2 {
		return pickAfterVal(dates[0], dates[1], afterSecond), true
	}
	return "", false
}

func pickCmpClassPrefixVal(rest string, afterSecond bool) (string, bool) {
	for _, pref := range []string{"기명식 보통주식", "보통주식", "보통주", "기명식 우선주식", "우선주식", "종류주식", "기타주식", "1주당 금", "1주당"} {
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

func pickCmpTokenOrClauseVal(rest string, afterSecond bool) (string, bool) {
	cleanedRest := reFootnoteTag.ReplaceAllString(rest, " ")
	if toks := reCmpValueTok.FindAllString(cleanedRest, -1); len(toks) >= 2 {
		return pickAfterVal(strings.TrimSpace(toks[0]), strings.TrimSpace(toks[len(toks)-1]), afterSecond), true
	}
	if first, second, ok := event.SplitTwoClauseCells(rest); ok {
		return pickAfterVal(first, second, afterSecond), true
	}
	return "", false
}

func extractLeadingItemNum(s string) int {
	m := reLeadingItemNum.FindStringSubmatch(s)
	if len(m) != 2 {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

func splitPipeRow(line string) []string {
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

func isPipeSeparatorRow(line string) bool {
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

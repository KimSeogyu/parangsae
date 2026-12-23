package tender

import (
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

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

func isCommonKRXCode(stockCode string) bool {
	if len(stockCode) != 6 || stockCode[5] != '0' {
		return false
	}
	for i := 0; i < 5; i++ {
		if stockCode[i] < '0' || stockCode[i] > '9' {
			return false
		}
	}
	return true
}

func hasPositiveClassShares(txt string, re *event.Pattern) bool {
	for _, loc := range re.FindAllStringSubmatchIndex(txt, -1) {
		if len(loc) < 4 {
			continue
		}
		tail := txt[loc[1]:]
		if strings.HasPrefix(tail, "당") || strings.HasPrefix(strings.TrimLeft(tail, " \t"), "원") {
			continue
		}
		if v, err := parseCommaInt(txt[loc[2]:loc[3]]); err == nil && v > 0 {
			return true
		}
	}
	return false
}

var negatedWindowCues = []string{
	"해당사항 없음", "해당사항없음", "해당 없음", "해당없음", "없음", "미발행",
	"아닙니다", "아님", "아니함", "아니합니다", "아니하며", "아니고",
	"않습니다", "않음", "않고", "제외",
}

func isNegatedOrEmptyWindow(before, after string) bool {
	if strings.Contains(before, "제외") || containsAnySubstring(after, negatedWindowCues) {
		return true
	}
	return reZeroShares.MatchString(after) || reDashCell.MatchString(after)
}

func isCapitalStructureClause(clause string, classPos int) bool {
	loc := reIssuedTotalHdr.FindStringIndex(clause)
	return loc != nil && loc[0] < classPos
}

type prefScanState struct {
	commonHasPositive bool
	prefHasPositive   bool
	sawNegatedPref    bool
	sawUnnegatedPref  bool
}

func detectIsPreferred(reportName, stockCode string, tables *offerTables) bool {
	if strings.Contains(reportName, "우선주") || strings.Contains(reportName, "종류주") || isPreferredKRXCode(stockCode) {
		return true
	}
	if !strings.Contains(tables.body, "우선주") && !strings.Contains(tables.body, "종류주식") {
		return false
	}
	st := prefScanState{commonHasPositive: tables.hasPositiveQty(false)}
	if st.commonHasPositive && isCommonKRXCode(stockCode) {
		return false
	}
	st.prefHasPositive = tables.hasPositiveQty(true)
	for _, clause := range splitClauses(tables.body) {
		st.scanClause(clause)
	}
	if isCommonKRXCode(stockCode) && st.commonHasPositive {
		return false
	}
	if st.commonHasPositive && st.sawNegatedPref && !st.prefHasPositive {
		return false
	}
	return st.sawUnnegatedPref
}

type offerTables struct {
	body      string
	common    *multiColOffer
	preferred *multiColOffer
}

func (o *offerTables) forClass(wantPreferred bool) multiColOffer {
	memo := &o.common
	if wantPreferred {
		memo = &o.preferred
	}
	if *memo == nil {
		tbl := extractMultiColOfferTable(o.body, wantPreferred)
		*memo = &tbl
	}
	return **memo
}

func (o *offerTables) hasPositiveQty(wantPreferred bool) bool {
	tbl := o.forClass(wantPreferred)
	return tbl.hasQty && !tbl.qty.IsZero()
}

func (st *prefScanState) scanClause(clause string) {
	cLoc := reCommonKeyword.FindStringIndex(clause)
	if cLoc != nil && !isCapitalStructureClause(clause, cLoc[0]) && hasPositiveClassShares(clause, reCommonPosShares) {
		st.commonHasPositive = true
	}
	locs := rePrefKeyword.FindAllStringIndex(clause, -1)
	if len(locs) == 0 || isCapitalStructureClause(clause, locs[0][0]) {
		return
	}
	hasCommonOnClause := cLoc != nil
	clauseHasPrefPos := hasPositiveClassShares(clause, rePrefPosShares)
	if clauseHasPrefPos {
		st.prefHasPositive = true
	}
	for _, loc := range locs {
		before := tailRunes(clause[:loc[0]], 16)
		after := sliceRunes(clause[loc[1]:], 40)
		if isNegatedOrEmptyWindow(before, after) {
			st.sawNegatedPref = true
			continue
		}
		if hasCommonOnClause && !clauseHasPrefPos {
			continue
		}
		st.sawUnnegatedPref = true
	}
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

func hasForbiddenPrefix(txt string, start int, prefixes []string) bool {
	if len(prefixes) == 0 || start <= 0 {
		return false
	}
	before := txt[:start]
	for _, p := range prefixes {
		if strings.HasSuffix(before, p) {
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

func truncateDecimal8(s string) string {
	idx := strings.IndexByte(s, '.')
	if idx < 0 || len(s)-(idx+1) <= 8 {
		return s
	}
	return s[:idx+1+8]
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

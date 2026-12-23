package opendart

import (
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type StockSplitDocRequest struct {
	RceptNo   string
	RceptDate timeline.Date
	CorpCode  string
	StockCode string
	ReportNm  string
	PlainText string
}

func extractStockSplitEffectiveDate(plainText string) (timeline.Date, bool) {
	if dt, ok := extractDateAfterLabels(plainText, []string{"신주권상장예정일", "신주의상장예정일", "변경상장예정일"}); ok {
		return dt, true
	}
	if dt, ok := extractDateAfterLabels(plainText, []string{"매매거래정지예정기간", "매매거래정지기간", "매매거래정지일"}); ok {
		return dt, true
	}
	return extractDateAfterLabels(plainText, []string{"신주권효력발생일", "효력발생일", "분할기준일", "병합기준일"})
}

func stripUnitPrefixes(s string) string {
	trimmed := strings.TrimLeft(s, " \t:：")
	for {
		if strings.HasPrefix(trimmed, "(주)") {
			trimmed = strings.TrimLeft(strings.TrimPrefix(trimmed, "(주)"), " \t:：")
			continue
		}
		if strings.HasPrefix(trimmed, "(원)") {
			trimmed = strings.TrimLeft(strings.TrimPrefix(trimmed, "(원)"), " \t:：")
			continue
		}
		return trimmed
	}
}

func isAllZeroToken(tok string) bool {
	for k := 0; k < len(tok); k++ {
		if tok[k] != '0' {
			return false
		}
	}
	return true
}

func scanDigitCommaToken(s string, start int) (string, int) {
	j := start
	for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == ',') {
		j++
	}
	return strings.ReplaceAll(s[start:j], ",", ""), j
}

func classifyDigitToken(tok string) (int64, bool, bool) {
	if tok == "" {
		return 0, false, false
	}
	if isAllZeroToken(tok) {
		return 0, true, true
	}
	v, err := strconv.ParseInt(tok, 10, 64)
	if err != nil || v <= 0 {
		return 0, false, false
	}
	return v, false, true
}

func parseNumberAfterLabelSlice(s string) (int64, bool, bool) {
	trimmed := stripUnitPrefixes(s)
	if trimmed == "" {
		return 0, false, false
	}
	if trimmed[0] == '-' && (len(trimmed) == 1 || trimmed[1] < '0' || trimmed[1] > '9') {
		return 0, true, true
	}
	if limitRunes := []rune(trimmed); len(limitRunes) > 40 {
		trimmed = string(limitRunes[:40])
	}
	trimmed = cutBeforeAnyCompact(trimmed, []string{"분할전", "분할후", "병합전", "병합후", "기타주식", "종류주식", "발행주식총수"})
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			continue
		}
		tok, end := scanDigitCommaToken(trimmed, i)
		i = end - 1
		if val, zero, ok := classifyDigitToken(tok); ok {
			return val, zero, true
		}
	}
	return 0, false, false
}

func parseTwoPositiveIntsOnFirstLine(s string) (int64, int64, bool) {
	line := s
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = line[:nl]
	}
	var nums [2]int64
	count := 0
	for i := 0; i < len(line) && count < 2; i++ {
		if line[i] < '0' || line[i] > '9' {
			continue
		}
		j := i
		for j < len(line) && ((line[j] >= '0' && line[j] <= '9') || line[j] == ',') {
			j++
		}
		tok := strings.ReplaceAll(line[i:j], ",", "")
		if v, err := strconv.ParseInt(tok, 10, 64); err == nil && v > 0 {
			nums[count] = v
			count++
		}
		i = j - 1
	}
	if count == 2 {
		return nums[0], nums[1], true
	}
	return 0, 0, false
}

func findLabeledSplitValue(section string, labels []string) (int64, bool, bool) {
	for _, label := range labels {
		if _, endPos, ok := findCompactSubstringBounds(section, label); ok {
			val, zero, found := parseNumberAfterLabelSlice(section[endPos:])
			if found {
				return val, zero, true
			}
		}
	}
	return 0, false, false
}

func extractBeforeAfterFromSection(section string, rowSubLabel string) (int64, int64, bool) {
	beforeVal, beforeZero, hasBefore := findLabeledSplitValue(section, []string{"분할전", "병합전"})
	afterVal, afterZero, hasAfter := findLabeledSplitValue(section, []string{"분할후", "병합후"})
	if hasBefore && hasAfter {
		if beforeZero || afterZero || beforeVal == afterVal {
			return 0, 0, true
		}
		return beforeVal, afterVal, false
	}
	rowSlice := section
	if rowSubLabel != "" {
		if _, endPos, ok := findCompactSubstringBounds(section, rowSubLabel); ok {
			rowSlice = section[endPos:]
		}
	}
	n1, n2, ok := parseTwoPositiveIntsOnFirstLine(rowSlice)
	if !ok {
		return 0, 0, false
	}
	if n1 == n2 {
		return 0, 0, true
	}
	return n1, n2, false
}

func hasBeforeLabelAt(s string, limit int) bool {
	for _, label := range []string{"분할전", "병합전"} {
		if start, _, ok := findCompactSubstringBounds(s, label); ok && start < limit {
			return true
		}
	}
	return false
}

func extractSplitShareCounts(plainText string) (int64, int64, bool) {
	_, endPos, ok := findCompactSubstringBounds(plainText, "발행주식총수")
	if !ok {
		return 0, 0, false
	}
	sub := plainText[endPos:]
	if len(sub) > 1200 {
		sub = string([]rune(sub)[:400])
	}
	sub = cutBeforeAnyCompact(sub, []string{"분할일정", "병합일정", "신주권상장", "매매거래정지"})
	if commonStart, commonEnd, hasCommon := findCompactSubstringBounds(sub, "보통주식"); hasCommon && !hasBeforeLabelAt(sub, commonStart) {
		sub = sub[commonEnd:]
	}
	sub = cutBeforeAnyCompact(sub, []string{"기타주식", "종류주식", "우선주식", "우선주"})
	return extractBeforeAfterFromSection(sub, "")
}

func extractSplitParValues(plainText string) (int64, int64, bool) {
	for _, label := range []string{"1주당가액", "1주당금액", "액면가액"} {
		_, endPos, ok := findCompactSubstringBounds(plainText, label)
		if !ok {
			continue
		}
		sub := plainText[endPos:]
		if len(sub) > 900 {
			sub = string([]rune(sub)[:300])
		}
		sub = cutBeforeAnyCompact(sub, []string{"발행주식총수", "기타주식", "종류주식", "분할일정", "병합일정"})
		return extractBeforeAfterFromSection(sub, "")
	}
	return 0, 0, false
}

func isSplitDirectionValid(isMerge bool, num, den int64) bool {
	if isMerge {
		return num < den
	}
	return num > den
}

func resolveRceptDateFallback(rceptNo string, rceptDate timeline.Date) timeline.Date {
	if !rceptDate.IsZero() {
		return rceptDate
	}
	if dt, err := parseRceptDate(rceptNo, ""); err == nil {
		return dt
	}
	return timeline.Date{}
}

func parseStockSplitCandidate(req StockSplitDocRequest) (dartCorpActionCandidate, bool) {
	if !MatchesStockSplitTitle(req.ReportNm) {
		return dartCorpActionCandidate{}, false
	}
	plainText := projectSplitAmendmentTable(req.PlainText)
	rceptNo := strings.TrimSpace(req.RceptNo)
	rceptDate := resolveRceptDateFallback(rceptNo, req.RceptDate)
	compactNm := stripInlineSpaces(req.ReportNm)
	isMerge := strings.Contains(compactNm, "주식병합결정")
	bddd, hasBddd := extractDateAfterLabels(plainText, []string{"이사회결의일"})
	effDate, hasEff := extractStockSplitEffectiveDate(plainText)
	beforeShares, afterShares, equalOrZeroShares := extractSplitShareCounts(plainText)
	beforePar, afterPar, equalOrZeroPar := extractSplitParValues(plainText)
	cand := dartCorpActionCandidate{
		source:    sourceSplitDoc,
		bddd:      bddd,
		hasBddd:   hasBddd,
		preShares: beforeShares,
		isAmend:   isAmendmentReportTitle(req.ReportNm),
		event: CorpActionEvent{
			RceptNo: rceptNo, RceptDate: rceptDate, CorpCode: req.CorpCode,
			StockCode: req.StockCode, Kind: ActionSplit, EffectiveDate: effDate,
		},
	}
	if strings.Contains(compactNm, "철회") || strings.Contains(compactNm, "취소") ||
		hasActualWithdrawalStatement(plainText) || equalOrZeroShares || (beforeShares == 0 && equalOrZeroPar) {
		cand.withdrawn = true
		return cand, true
	}
	num, den, ok := resolveSplitRatio(beforeShares, afterShares, beforePar, afterPar)
	if !ok || !isSplitDirectionValid(isMerge, num, den) || !hasEff || effDate.IsZero() {
		return dartCorpActionCandidate{}, false
	}
	cand.event.Num, cand.event.Den = num, den
	return cand, true
}

func resolveSplitRatio(beforeShares, afterShares, beforePar, afterPar int64) (int64, int64, bool) {
	if beforeShares > 0 && afterShares > 0 && beforeShares != afterShares {
		return afterShares, beforeShares, true
	}
	if beforePar > 0 && afterPar > 0 && beforePar != afterPar {
		return beforePar, afterPar, true
	}
	return 0, 0, false
}

func ParseStockSplitDoc(req StockSplitDocRequest) (CorpActionEvent, bool) {
	cand, ok := parseStockSplitCandidate(req)
	if !ok || cand.withdrawn {
		return CorpActionEvent{}, false
	}
	return cand.event, true
}

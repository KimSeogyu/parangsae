package opendart

import "strings"

func MatchesStockSplitTitle(reportNm string) bool {
	compact := stripInlineSpaces(reportNm)
	return strings.Contains(compact, "주식분할결정") || strings.Contains(compact, "주식병합결정")
}

func isAmendmentReportTitle(reportNm string) bool {
	compact := stripInlineSpaces(reportNm)
	return strings.Contains(compact, "기재정정") ||
		strings.Contains(compact, "정정신고서") ||
		strings.Contains(compact, "정정")
}

var (
	withdrawalHypotheticalPrefixes = []string{
		"될수", "할수", "가능", "시", "하는경우", "될경우", "할경우", "여부",
	}
	withdrawalNegatedSubstrings = []string{
		"하지않", "하지아니", "되지않", "되지아니",
		"계획없", "계획이없", "계획은없",
		"예정없", "예정이없",
		"사유없", "사유가없",
		"없이", "없음", "없습니다", "없다",
		"아니", "않", "안함", "안합",
		"불가", "금지", "해당없", "해당사항없", "미해당",
	}
)

func isIgnoredWithdrawalTail(tail string) bool {
	if stop := strings.IndexAny(tail, ".\n;"); stop >= 0 {
		tail = tail[:stop]
	}
	if tailRunes := []rune(tail); len(tailRunes) > 24 {
		tail = string(tailRunes[:24])
	}
	compactTail := stripInlineSpaces(tail)
	for _, hp := range withdrawalHypotheticalPrefixes {
		if strings.HasPrefix(compactTail, hp) {
			return true
		}
	}
	for _, neg := range withdrawalNegatedSubstrings {
		if strings.Contains(compactTail, neg) {
			return true
		}
	}
	return false
}

func hasActualWithdrawalStatement(plainText string) bool {
	searchFrom := 0
	for searchFrom < len(plainText) {
		rel := strings.Index(plainText[searchFrom:], "철회")
		if rel < 0 {
			return false
		}
		afterIdx := searchFrom + rel + len("철회")
		searchFrom = afterIdx
		if !isIgnoredWithdrawalTail(plainText[afterIdx:]) {
			return true
		}
	}
	return false
}

func splitPipeCells(line string) []string {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") {
		trimmed = trimmed[1 : len(trimmed)-1]
	}
	cells := strings.Split(trimmed, "|")
	for i, c := range cells {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

func projectSpaceAmendmentRow(line string, beforeFirst bool) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", false
	}
	var dateSpans [][2]int
	for _, match := range reDARTYMD.FindAllStringIndex(trimmed, -1) {
		dateSpans = append(dateSpans, [2]int{match[0], match[1]})
	}
	if len(dateSpans) == 0 {
		for _, match := range reDARTCompactYMD.FindAllStringSubmatchIndex(trimmed, -1) {
			if len(match) >= 4 && match[2] >= 0 {
				dateSpans = append(dateSpans, [2]int{match[2], match[3]})
			}
		}
	}
	if len(dateSpans) < 2 {
		return "", false
	}
	label := strings.TrimSpace(trimmed[:dateSpans[0][0]])
	afterSpan := dateSpans[1]
	if !beforeFirst {
		afterSpan = dateSpans[0]
	}
	if label == "" {
		return "", false
	}
	return label + " : " + strings.TrimSpace(trimmed[afterSpan[0]:afterSpan[1]]), true
}

func findPipeBeforeAfterCols(line string) (int, int, bool) {
	beforeCol, afterCol := -1, -1
	for idx, c := range splitPipeCells(line) {
		compact := stripInlineSpaces(c)
		if beforeCol < 0 && strings.Contains(compact, "정정전") {
			beforeCol = idx
		}
		if afterCol < 0 && strings.Contains(compact, "정정후") {
			afterCol = idx
		}
	}
	return beforeCol, afterCol, beforeCol >= 0 && afterCol >= 0
}

func projectPipeAmendmentTable(lines []string, hdrIdx int) (string, bool) {
	beforeCol, afterCol, ok := findPipeBeforeAfterCols(lines[hdrIdx])
	if !ok {
		return "", false
	}
	labelCols := beforeCol
	if afterCol < labelCols {
		labelCols = afterCol
	}
	out := append([]string(nil), lines[:hdrIdx]...)
	next := hdrIdx + 1
	for ; next < len(lines); next++ {
		if !strings.Contains(lines[next], "|") {
			break
		}
		row := splitPipeCells(lines[next])
		if len(row) <= afterCol {
			break
		}
		var label []string
		for _, c := range row[:labelCols] {
			if c != "" {
				label = append(label, c)
			}
		}
		out = append(out, strings.Join(label, " ")+" : "+row[afterCol])
	}
	return strings.Join(append(out, lines[next:]...), "\n"), true
}

func projectSpaceAmendmentTable(lines []string, hdrIdx int) (string, bool) {
	compactHdr := stripInlineSpaces(lines[hdrIdx])
	beforePos := strings.Index(compactHdr, "정정전")
	afterPos := strings.Index(compactHdr, "정정후")
	if beforePos < 0 || afterPos < 0 {
		return "", false
	}
	beforeFirst := beforePos < afterPos
	out := append([]string(nil), lines[:hdrIdx]...)
	projectedAny := false
	next := hdrIdx + 1
	scanEnd := next + 30
	if scanEnd > len(lines) {
		scanEnd = len(lines)
	}
	for ; next < scanEnd; next++ {
		if isSplitAmendmentTableStopLine(lines[next]) {
			break
		}
		if proj, ok := projectSpaceAmendmentRow(lines[next], beforeFirst); ok {
			out = append(out, proj)
			projectedAny = true
		}
	}
	if !projectedAny {
		return "", false
	}
	return strings.Join(append(out, lines[next:]...), "\n"), true
}

func projectSplitAmendmentTable(plainText string) string {
	lines := strings.Split(plainText, "\n")
	limit := len(lines)
	if limit > 80 {
		limit = 80
	}
	for hdrIdx := 0; hdrIdx < limit; hdrIdx++ {
		if strings.Contains(lines[hdrIdx], "|") {
			if res, ok := projectPipeAmendmentTable(lines, hdrIdx); ok {
				return res
			}
			continue
		}
		if res, ok := projectSpaceAmendmentTable(lines, hdrIdx); ok {
			return res
		}
	}
	return plainText
}

func isSplitAmendmentTableStopLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.Contains(trimmed, "|") {
		return true
	}
	if len(trimmed) >= 2 && trimmed[0] >= '0' && trimmed[0] <= '9' {
		if trimmed[1] == '.' {
			return true
		}
		if len(trimmed) >= 3 && trimmed[1] >= '0' && trimmed[1] <= '9' && trimmed[2] == '.' {
			return true
		}
	}
	for _, pfx := range []string{"I.", "II.", "III.", "IV.", "V.", "주식분할 내용", "주식병합 내용", "발행주식총수", "분할일정", "병합일정"} {
		if strings.HasPrefix(trimmed, pfx) {
			return true
		}
	}
	return false
}

package tender

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func parseQtyCell(cell string) (fixed.Int128, bool) {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(cell, " "))
	if cleaned == "" {
		return fixed.Int128{}, false
	}
	if isEmptyQtyCell(cleaned) {
		return fixed.Int128{}, true
	}
	if m := reShareProse.FindStringSubmatchIndex(cleaned); len(m) >= 4 && !strings.HasPrefix(cleaned[m[1]:], "당") {
		if q, ok := nonNegQtyFromToken(cleaned[m[2]:m[3]]); ok {
			return q, true
		}
	}
	if m := rePlainCommaOrInt.FindStringSubmatchIndex(cleaned); len(m) >= 4 && !isDisallowedBareQtySuffix(cleaned[m[1]:], false) {
		return nonNegQtyFromToken(cleaned[m[2]:m[3]])
	}
	return fixed.Int128{}, false
}

func isEmptyQtyCell(cleaned string) bool {
	return cleaned == "-" || cleaned == "0" || cleaned == "0주" ||
		cleaned == "없음" || strings.Contains(cleaned, "해당사항 없음") || strings.Contains(cleaned, "해당 없음")
}

func nonNegQtyFromToken(tok string) (fixed.Int128, bool) {
	if tok == "-" {
		return fixed.Int128{}, true
	}
	v, err := parseCommaInt(tok)
	if err != nil || v < 0 {
		return fixed.Int128{}, false
	}
	if v == 0 {
		return fixed.Int128{}, true
	}
	q, err := fixed.Int128FromInt(v)
	if err != nil {
		return fixed.Int128{}, false
	}
	return q, true
}

func extractTargetSharesForClass(txt string, wantPreferred bool) fixed.Int128 {
	targetClassRe, otherClassRe := classRegexPair(wantPreferred)
	for _, loc := range reTargetQtyAnchor.FindAllStringIndex(txt, -1) {
		if hasForbiddenPrefix(txt, loc[0], []string{"최소", "최소 "}) {
			continue
		}
		if sub, ok := extractClassSubWindow(txt[loc[1]:], targetClassRe, otherClassRe); ok {
			if q, ok := parseQtyCell(sub); ok && !q.IsZero() {
				return q
			}
		}
	}
	return extractShareMetric(txt, reTargetQtyAnchor, []string{"최소", "최소 "}, false)
}

func extractShareMetric(txt string, anchorRe *event.Pattern, forbidPrefix []string, strictForbid bool) fixed.Int128 {
	q, _ := extractShareMetricWithPresence(txt, anchorRe, forbidPrefix, strictForbid)
	return q
}

func extractShareMetricWithPresence(txt string, anchorRe *event.Pattern, forbidPrefix []string, strictForbid bool) (fixed.Int128, bool) {
	locs := anchorRe.FindAllStringIndex(txt, -1)
	passes := 1
	if len(forbidPrefix) > 0 && !strictForbid {
		passes = 2
	}
	for pass := 0; pass < passes; pass++ {
		if q, ok := scanShareTablePass(txt, locs, forbidPrefix, pass == 0); ok {
			return q, true
		}
		if q, ok := scanShareProsePass(txt, locs, forbidPrefix, pass == 0); ok {
			return q, true
		}
	}
	return fixed.Int128{}, false
}

func scanShareTablePass(txt string, locs [][]int, forbidPrefix []string, enforceForbid bool) (fixed.Int128, bool) {
	for _, loc := range locs {
		if enforceForbid && hasForbiddenPrefix(txt, loc[0], forbidPrefix) {
			continue
		}
		if isMultiColumnAnchorLine(txt, loc[0], loc[1]) {
			continue
		}
		if q, ok := extractShareFromTail(txt, loc); ok {
			return q, true
		}
	}
	return fixed.Int128{}, false
}

func extractShareFromTail(txt string, loc []int) (fixed.Int128, bool) {
	tail := txt[loc[1]:]
	if q, ok := matchShareTailRegex(tail, reShareTableSameLine); ok {
		return q, true
	}
	anchorLine := enclosingLine(txt, loc[0], loc[1])
	if strings.Contains(anchorLine, "|") || hasMultipleShareAnchors(anchorLine) {
		return fixed.Int128{}, false
	}
	m := reShareTableNextLine.FindStringSubmatchIndex(tail)
	if len(m) < 6 {
		return fixed.Int128{}, false
	}
	nextLine := tail[m[0]:]
	if nl := strings.IndexByte(nextLine, '\n'); nl >= 0 {
		nextLine = nextLine[:nl]
	}
	if strings.Contains(nextLine, "|") {
		return fixed.Int128{}, false
	}
	return shareFromMatch(tail, m)
}

func matchShareTailRegex(tail string, re *event.Pattern) (fixed.Int128, bool) {
	m := re.FindStringSubmatchIndex(tail)
	if len(m) < 6 {
		return fixed.Int128{}, false
	}
	return shareFromMatch(tail, m)
}

func shareFromMatch(tail string, m []int) (fixed.Int128, bool) {
	numStr := tail[m[2]:m[3]]
	if numStr == "-" {
		return fixed.Int128{}, true
	}
	hadJu := m[4] >= 0 && m[5] > m[4]
	if isDisallowedBareQtySuffix(tail[m[1]:], hadJu) {
		return fixed.Int128{}, false
	}
	return nonNegQtyFromToken(numStr)
}

func enclosingLine(txt string, start, end int) string {
	lineStart := strings.LastIndexByte(txt[:start], '\n') + 1
	lineEnd := len(txt)
	if nl := strings.IndexByte(txt[end:], '\n'); nl >= 0 {
		lineEnd = end + nl
	}
	return txt[lineStart:lineEnd]
}

func scanShareProsePass(txt string, locs [][]int, forbidPrefix []string, enforceForbid bool) (fixed.Int128, bool) {
	for _, loc := range locs {
		if enforceForbid && hasForbiddenPrefix(txt, loc[0], forbidPrefix) {
			continue
		}
		if isMultiColumnAnchorLine(txt, loc[0], loc[1]) {
			continue
		}
		if q, ok := extractShareProseAt(txt[loc[1]:]); ok {
			return q, true
		}
	}
	return fixed.Int128{}, false
}

func extractShareProseAt(tail string) (fixed.Int128, bool) {
	win := sliceRunes(tail, 80)
	if nl := strings.IndexByte(win, '\n'); nl >= 0 {
		win = win[:nl]
	}
	if strings.Contains(win, "|") {
		if pipes := strings.SplitN(win, "|", 3); len(pipes) >= 2 {
			win = pipes[0] + " " + pipes[1]
		}
	}
	cleaned := reFootnoteTag.ReplaceAllString(win, " ")
	m := reShareProse.FindStringSubmatchIndex(cleaned)
	if len(m) < 4 || strings.HasPrefix(cleaned[m[1]:], "당") {
		return fixed.Int128{}, false
	}
	return nonNegQtyFromToken(cleaned[m[2]:m[3]])
}

func hasMultipleShareAnchors(line string) bool {
	count := 0
	if reTargetQtyAnchor.MatchString(line) {
		count++
	}
	if reTenderedQtyAnchor.MatchString(line) {
		count++
	}
	if reBoughtQtyAnchor.MatchString(reTargetQtyAnchor.ReplaceAllString(line, " ")) {
		count++
	}
	return count >= 2
}

func extractTenderPeriod(txt string) (timeline.Date, timeline.Date) {
	for _, loc := range rePeriodAnchor.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 160)
		if sloc := reSettleAnchor.FindStringIndex(win); sloc != nil {
			win = win[:sloc[0]]
		}
		m := reAnchoredDateRange.FindStringSubmatch(win)
		if len(m) != 7 {
			continue
		}
		start := parseStrictYMD(m[1], m[2], m[3])
		end := parseStrictYMD(m[4], m[5], m[6])
		if start.IsZero() || end.IsZero() || end.Before(start) {
			continue
		}
		return start, end
	}
	return timeline.Date{}, timeline.Date{}
}

func extractSettleDate(txt string) timeline.Date {
	for _, loc := range reSettleAnchor.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 60)
		m := reSettleDateTail.FindStringSubmatch(win)
		if len(m) != 4 {
			continue
		}
		if dt := parseStrictYMD(m[1], m[2], m[3]); !dt.IsZero() {
			return dt
		}
	}
	return timeline.Date{}
}

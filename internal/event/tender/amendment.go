package tender

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
)

type amendHeader struct {
	hdrIdx      int
	isPipe      bool
	beforeCol   int
	afterCol    int
	afterSecond bool
}

type amendScanState struct {
	hdr         amendHeader
	afterRows   []string
	seenKeys    map[string]bool
	lastItemNum int
	sawDataRow  bool
	inReason    bool
}

func findAmendHeaderIdx(lines []string) int {
	for i, line := range lines {
		if reAmendBefore.MatchString(line) && reAmendAfter.MatchString(line) {
			return i
		}
	}
	return -1
}

func parseAmendHeader(hdrIdx int, hdrLine string) (amendHeader, bool) {
	if !strings.Contains(hdrLine, "|") {
		lb := reAmendBefore.FindStringIndex(hdrLine)
		la := reAmendAfter.FindStringIndex(hdrLine)
		if lb == nil || la == nil {
			return amendHeader{}, false
		}
		return amendHeader{hdrIdx: hdrIdx, beforeCol: -1, afterCol: -1, afterSecond: lb[0] < la[0]}, true
	}
	beforeCol, afterCol := -1, -1
	for idx, c := range splitPipeRow(hdrLine) {
		if beforeCol < 0 && reAmendBefore.MatchString(c) && !reAmendAfter.MatchString(c) {
			beforeCol = idx
		}
		if afterCol < 0 && reAmendAfter.MatchString(c) {
			afterCol = idx
		}
	}
	if beforeCol < 0 || afterCol < 0 {
		return amendHeader{}, false
	}
	return amendHeader{hdrIdx: hdrIdx, isPipe: true, beforeCol: beforeCol, afterCol: afterCol, afterSecond: beforeCol < afterCol}, true
}

func splitSideBySideAmend(lines []string, hdr amendHeader) (string, string) {
	st := &amendScanState{
		hdr:       hdr,
		afterRows: collectPreHeaderRows(lines[:hdr.hdrIdx]),
		seenKeys:  make(map[string]bool),
	}
	bodyStartIdx := -1
	for i := hdr.hdrIdx + 1; i < len(lines); i++ {
		nextIdx, done := st.stepAmendLine(lines, i)
		if done {
			bodyStartIdx = i
			break
		}
		i = nextIdx
	}
	afterJoined := strings.Join(st.afterRows, "\n")
	if bodyStartIdx >= 0 && bodyStartIdx < len(lines) {
		mainBody := strings.TrimSpace(strings.Join(lines[bodyStartIdx:], "\n"))
		if mainBody != "" {
			return mainBody, afterJoined
		}
	}
	return afterJoined, ""
}

func collectPreHeaderRows(lines []string) []string {
	var rows []string
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t != "" && !reAmendBefore.MatchString(t) {
			rows = append(rows, t)
		}
	}
	return rows
}

func (st *amendScanState) stepAmendLine(lines []string, i int) (int, bool) {
	trimmed := strings.TrimSpace(lines[i])
	if trimmed == "" || isPipeSeparatorRow(trimmed) {
		return i, false
	}
	if event.IsAmendmentReasonHeading(trimmed) {
		st.inReason = true
		return i, false
	}
	isBodyMarker := isTenderBodyMarker(trimmed)
	if st.inReason {
		if isBodyMarker || reNumberedBodyStart.MatchString(trimmed) ||
			(strings.Contains(trimmed, "|") && isTenderMainPipeHeader(splitPipeRow(trimmed))) {
			return i, true
		}
		return i, false
	}
	if isBodyMarker {
		return i, true
	}
	if st.hdr.isPipe {
		return i, st.stepPipeAmendLine(trimmed)
	}
	return st.stepSpaceAmendLine(lines, i, trimmed)
}

func isTenderBodyMarker(trimmed string) bool {
	return reBracketSectionHdr.MatchString(trimmed) ||
		(!strings.Contains(trimmed, "|") && reRomanSectionHdr.MatchString(trimmed)) ||
		(!strings.Contains(trimmed, "|") && reStandaloneDocTitle.MatchString(trimmed))
}

func (st *amendScanState) checkItemNumReset(s string) bool {
	n := extractLeadingItemNum(s)
	if n <= 0 {
		return false
	}
	if st.lastItemNum > 0 && n < st.lastItemNum {
		return true
	}
	st.lastItemNum = n
	return false
}

func (st *amendScanState) stepPipeAmendLine(trimmed string) bool {
	if !strings.Contains(trimmed, "|") {
		return true
	}
	cells := splitPipeRow(trimmed)
	if isTenderMainPipeHeader(cells) || len(cells) <= st.hdr.afterCol {
		return true
	}
	if st.checkItemNumReset(cells[0]) {
		return true
	}
	var labelParts []string
	for cIdx := 0; cIdx < st.hdr.beforeCol && cIdx < len(cells); cIdx++ {
		if part := strings.TrimSpace(cells[cIdx]); part != "" {
			labelParts = append(labelParts, part)
		}
	}
	afterVal := strings.TrimSpace(cells[st.hdr.afterCol])
	if len(labelParts) > 0 {
		st.afterRows = append(st.afterRows, strings.Join(labelParts, " ")+" : "+afterVal)
	} else {
		st.afterRows = append(st.afterRows, afterVal)
	}
	st.sawDataRow = true
	return false
}

func (st *amendScanState) stepSpaceAmendLine(lines []string, i int, trimmed string) (int, bool) {
	if st.sawDataRow && reNumberedBodyStart.MatchString(trimmed) {
		return i, true
	}
	if st.checkItemNumReset(trimmed) {
		return i, true
	}
	key := canonicalTenderFieldKey(trimmed)
	if key != "" && st.seenKeys[key] {
		return i, true
	}
	projected, nextIdx, ok := projectOrFoldTenderRow(lines, i, trimmed, st.hdr.afterSecond)
	if !ok {
		return i, st.handleUnprojectedSpaceLine(trimmed, key)
	}
	if key != "" {
		st.seenKeys[key] = true
	}
	st.afterRows = append(st.afterRows, projected)
	st.sawDataRow = true
	return nextIdx, false
}

func projectOrFoldTenderRow(lines []string, i int, trimmed string, afterSecond bool) (string, int, bool) {
	if projected, ok := projectSpaceComparisonRow(trimmed, reTenderCmpRowLabel, afterSecond); ok {
		return projected, i, true
	}
	next := event.NextAmendmentValueLine(lines, i)
	if next < 0 {
		return "", i, false
	}
	folded, ok := projectSpaceComparisonRow(trimmed+" "+strings.TrimSpace(lines[next]), reTenderCmpRowLabel, afterSecond)
	if !ok {
		return "", i, false
	}
	return folded, next, true
}

func (st *amendScanState) handleUnprojectedSpaceLine(trimmed, key string) bool {
	if key != "" && !strings.Contains(trimmed, ":") {
		st.seenKeys[key] = true
		st.sawDataRow = true
		return false
	}
	if st.sawDataRow && strings.Contains(trimmed, ":") {
		return true
	}
	st.afterRows = append(st.afterRows, trimmed)
	return false
}

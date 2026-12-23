package rights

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

func splitRightsAmendmentSections(plainText string) (string, string) {
	if body := event.RestatedBody(plainText); len(body) < len(plainText) {
		return body, ""
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(plainText, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(norm, "\n")
	scanLimit := min(len(lines), 80)

	if hdrIdx := findRightsAmendHeaderIdx(lines[:scanLimit]); hdrIdx >= 0 {
		hdr, ok := parseRightsAmendHeader(hdrIdx, lines[hdrIdx])
		if !ok {
			return plainText, ""
		}
		return splitRightsSideBySideAmend(lines, hdr)
	}
	if vert, ok := splitRightsVerticalAmend(lines, scanLimit); ok {
		return vert, ""
	}
	return plainText, ""
}

func findRightsAmendHeaderIdx(lines []string) int {
	for i, line := range lines {
		if reRightsAmendBefore.MatchString(line) && reRightsAmendAfter.MatchString(line) {
			return i
		}
	}
	return -1
}

func parseRightsAmendHeader(hdrIdx int, hdrLine string) (amendHeader, bool) {
	if !strings.Contains(hdrLine, "|") {
		lb := reRightsAmendBefore.FindStringIndex(hdrLine)
		la := reRightsAmendAfter.FindStringIndex(hdrLine)
		if lb == nil || la == nil {
			return amendHeader{}, false
		}
		return amendHeader{hdrIdx: hdrIdx, beforeCol: -1, afterCol: -1, afterSecond: lb[0] < la[0]}, true
	}
	beforeCol, afterCol := -1, -1
	for idx, c := range splitRightsPipeRow(hdrLine) {
		if beforeCol < 0 && reRightsAmendBefore.MatchString(c) && !reRightsAmendAfter.MatchString(c) {
			beforeCol = idx
		}
		if afterCol < 0 && reRightsAmendAfter.MatchString(c) {
			afterCol = idx
		}
	}
	if beforeCol < 0 || afterCol < 0 {
		return amendHeader{}, false
	}
	return amendHeader{hdrIdx: hdrIdx, isPipe: true, beforeCol: beforeCol, afterCol: afterCol, afterSecond: beforeCol < afterCol}, true
}

func splitRightsSideBySideAmend(lines []string, hdr amendHeader) (string, string) {
	st := &amendScanState{
		hdr:       hdr,
		afterRows: collectRightsPreHeaderRows(lines[:hdr.hdrIdx]),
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

func collectRightsPreHeaderRows(lines []string) []string {
	var rows []string
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t != "" && !reRightsAmendBefore.MatchString(t) {
			rows = append(rows, t)
		}
	}
	return rows
}

func (st *amendScanState) stepAmendLine(lines []string, i int) (int, bool) {
	trimmed := strings.TrimSpace(lines[i])
	if trimmed == "" || isRightsPipeSeparatorRow(trimmed) {
		return i, false
	}
	if event.IsAmendmentReasonHeading(trimmed) {
		st.inReason = true
		return i, false
	}
	isBodyMarker := isRightsBodyMarker(trimmed)
	if st.inReason {
		if isBodyMarker || reRightsBodyItem1.MatchString(trimmed) ||
			(strings.Contains(trimmed, "|") && isRightsMainPipeHeader(splitRightsPipeRow(trimmed))) {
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

func isRightsBodyMarker(trimmed string) bool {
	return reRightsBracketHdr.MatchString(trimmed) ||
		(!strings.Contains(trimmed, "|") && reRightsRomanHdr.MatchString(trimmed)) ||
		(!strings.Contains(trimmed, "|") && reRightsStandalone.MatchString(trimmed))
}

func (st *amendScanState) checkItemNumReset(s string) bool {
	n := extractRightsItemNum(s)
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
	cells := splitRightsPipeRow(trimmed)
	if isRightsMainPipeHeader(cells) || len(cells) <= st.hdr.afterCol {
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
	if st.sawDataRow && reRightsBodyItem1.MatchString(trimmed) {
		return i, true
	}
	if st.checkItemNumReset(trimmed) {
		return i, true
	}
	key := canonicalRightsFieldKey(trimmed)
	if key != "" && st.seenKeys[key] {
		return i, true
	}
	projected, nextIdx, ok := projectOrFoldRightsRow(lines, i, trimmed, st.hdr.afterSecond)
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

func projectOrFoldRightsRow(lines []string, i int, trimmed string, afterSecond bool) (string, int, bool) {
	if projected, ok := projectRightsSpaceComparisonRow(trimmed, afterSecond); ok {
		return projected, i, true
	}
	next := event.NextAmendmentValueLine(lines, i)
	if next < 0 {
		return "", i, false
	}
	folded, ok := projectRightsSpaceComparisonRow(trimmed+" "+strings.TrimSpace(lines[next]), afterSecond)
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

func splitRightsVerticalAmend(lines []string, scanLimit int) (string, bool) {
	vertBeforeIdx, vertAfterIdx := findRightsVertBounds(lines, scanLimit)
	if vertBeforeIdx < 0 || vertAfterIdx <= vertBeforeIdx {
		return "", false
	}
	var filtered []string
	inBefore := false
	for i, raw := range lines {
		t := strings.TrimSpace(raw)
		if i >= vertBeforeIdx && reRightsVertBefore.MatchString(t) {
			inBefore = true
			continue
		}
		if inBefore && reRightsVertAfter.MatchString(t) {
			inBefore = false
			if rest := strings.TrimSpace(reRightsVertAfter.ReplaceAllString(t, "")); rest != "" {
				filtered = append(filtered, rest)
			}
			continue
		}
		if !inBefore {
			filtered = append(filtered, raw)
		}
	}
	return strings.Join(filtered, "\n"), true
}

func findRightsVertBounds(lines []string, scanLimit int) (int, int) {
	vertBeforeIdx, vertAfterIdx := -1, -1
	for i := 0; i < scanLimit; i++ {
		t := strings.TrimSpace(lines[i])
		if vertBeforeIdx < 0 && reRightsVertBefore.MatchString(t) {
			vertBeforeIdx = i
			continue
		}
		if vertBeforeIdx >= 0 && reRightsVertAfter.MatchString(t) {
			vertAfterIdx = i
			break
		}
	}
	return vertBeforeIdx, vertAfterIdx
}

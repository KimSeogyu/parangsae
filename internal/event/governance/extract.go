package governance

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
)

var (
	parenNegCues   = []string{"없음", "없습니다", "없다", "해당없", "해당사항없", "아니", "아님", "않"}
	opinionNegCues = []string{"없음", "없습니다", "없다", "해당없", "아니", "아님", "않"}
)

func isPreferredKRXCode(stockCode string) bool {
	s := strings.TrimSpace(stockCode)
	return len(s) == 6 && s[5] != '0'
}

func splitPipeRow(line string) []string {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") {
		trimmed = trimmed[1 : len(trimmed)-1]
	}
	return strings.Split(trimmed, "|")
}

func findDPSColumns(cells []string) (int, int) {
	commonCol, prefCol := -1, -1
	for ci, c := range cells {
		if commonCol < 0 && reCommonLabel.MatchString(c) {
			commonCol = ci
		}
		if prefCol < 0 && rePreferredLabel.MatchString(c) {
			prefCol = ci
		}
	}
	return commonCol, prefCol
}

func lookupColumnDPS(lines []string, headerIdx, targetCol int) (int64, bool) {
	for next := headerIdx + 1; next < len(lines); next++ {
		if !strings.Contains(lines[next], "|") {
			return 0, false
		}
		rc := splitPipeRow(lines[next])
		if targetCol >= len(rc) {
			continue
		}
		if v, ok := event.ParseWonKRW(rc[targetCol], "원"); ok && v >= 0 {
			return v, true
		}
	}
	return 0, false
}

func extractTableDPS(section string, wantPref bool) (int64, bool) {
	if !strings.Contains(section, "|") {
		return 0, false
	}
	lines := strings.Split(section, "\n")
	for idx, line := range lines {
		if !strings.Contains(line, "|") {
			continue
		}
		commonCol, prefCol := findDPSColumns(splitPipeRow(line))
		if commonCol < 0 && prefCol < 0 {
			continue
		}
		targetCol := commonCol
		if wantPref {
			targetCol = prefCol
		}
		if targetCol < 0 {
			continue
		}
		if v, ok := lookupColumnDPS(lines, idx, targetCol); ok {
			return v, true
		}
	}
	return 0, false
}

func trimInlineDPSDelim(sub string) string {
	for i := 0; i < len(sub); i++ {
		c := sub[i]
		if c == '/' || c == '\n' || c == ';' {
			return sub[:i]
		}
		if c == ',' {
			prevDigit := i > 0 && sub[i-1] >= '0' && sub[i-1] <= '9'
			nextDigit := i+1 < len(sub) && sub[i+1] >= '0' && sub[i+1] <= '9'
			if !prevDigit || !nextDigit {
				return sub[:i]
			}
		}
	}
	return sub
}

func extractInlineDPS(section string, wantPref bool, commonLoc, prefLoc []int) int64 {
	targetLoc, otherLoc := commonLoc, prefLoc
	if wantPref {
		targetLoc, otherLoc = prefLoc, commonLoc
	}
	if targetLoc == nil {
		return 0
	}
	sub := section[targetLoc[1]:]
	if otherLoc != nil && otherLoc[0] > targetLoc[1] {
		sub = section[targetLoc[1]:otherLoc[0]]
	}
	if first := trimInlineDPSDelim(sub); strings.Trim(first, " \t\r:|：-") != "" {
		sub = first
	}
	if v, ok := event.ParseWonKRW(sub, "원"); ok && v >= 0 {
		return v
	}
	return 0
}

func extractUnlabeledDPS(section string) int64 {
	if nl := strings.IndexByte(section, '\n'); nl >= 0 {
		first := section[:nl]
		if strings.Trim(first, " \t\r:|：-") != "" {
			section = first
		}
	}
	if v, ok := event.ParseWonKRW(section, "원"); ok && v >= 0 {
		return v
	}
	return 0
}

func extractDPSForStock(plainText, stockCode string) int64 {
	loc := reDPSAnchor.FindStringIndex(plainText)
	if loc == nil {
		return 0
	}
	end := loc[1] + 200
	if end > len(plainText) {
		end = len(plainText)
	}
	section := plainText[loc[1]:end]
	if stop := reDPSStop.FindStringIndex(section); stop != nil {
		section = section[:stop[0]]
	}
	commonLoc := reCommonLabel.FindStringIndex(section)
	prefLoc := rePreferredLabel.FindStringIndex(section)
	if commonLoc == nil && prefLoc == nil {
		return extractUnlabeledDPS(section)
	}
	wantPref := isPreferredKRXCode(stockCode)
	if v, ok := extractTableDPS(section, wantPref); ok {
		return v
	}
	return extractInlineDPS(section, wantPref, commonLoc, prefLoc)
}

func stripNegatedParens(tail string) string {
	return reParenBlock.ReplaceAllStringFunc(tail, func(block string) string {
		c := event.StripInlineSpaces(block)
		for _, neg := range parenNegCues {
			if strings.Contains(c, neg) {
				return " "
			}
		}
		return block
	})
}

func isOpinionNegated(after string) bool {
	afterRunes := []rune(after)
	if len(afterRunes) > 12 {
		after = string(afterRunes[:12])
	}
	for _, neg := range opinionNegCues {
		if strings.Contains(after, neg) {
			return true
		}
	}
	return false
}

func firstUnnegatedOpinionPos(ct, kw string) (int, bool) {
	for searchFrom := 0; searchFrom < len(ct); {
		rel := strings.Index(ct[searchFrom:], kw)
		if rel < 0 {
			return 0, false
		}
		pos := searchFrom + rel
		searchFrom = pos + len(kw)
		if kw == "적정" && pos >= len("부") && ct[pos-len("부"):pos] == "부" {
			continue
		}
		if !isOpinionNegated(ct[searchFrom:]) {
			return pos, true
		}
	}
	return 0, false
}

func extractAuditOpinion(plainText string) string {
	tail := event.AnchorTail(plainText, reAuditAnchor, 128)
	if tail == "" {
		return ""
	}
	ct := event.StripInlineSpaces(stripNegatedParens(tail))
	candidates := []struct {
		kw      string
		opinion string
	}{
		{"의견거절", "disclaimer"},
		{"부적정", "adverse"},
		{"한정", "qualified"},
		{"적정", "unqualified"},
	}
	bestPos := -1
	bestOpinion := ""
	for _, cand := range candidates {
		pos, ok := firstUnnegatedOpinionPos(ct, cand.kw)
		if ok && (bestPos < 0 || pos < bestPos) {
			bestPos = pos
			bestOpinion = cand.opinion
		}
	}
	return bestOpinion
}

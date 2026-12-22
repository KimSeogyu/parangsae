package event

import (
	"regexp"
	"strings"
)

var (
	reAmendmentReasonHeading = regexp.MustCompile(`^\s*(?:(?:[0-9]{1,2}|[가-하]|I|II|III|IV|V|Ⅰ|Ⅱ|Ⅲ|Ⅳ|Ⅴ)\s*[.\)]\s*)?정\s*정\s*(?:사\s*유|이\s*유|목\s*적)`)
	reAmendmentValueOnly     = regexp.MustCompile(`^\s*(?:미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-|[0-9][0-9,.]*\s*(?:원|주|%)?|20[0-9]{2}\s*(?:년|\.|/|-)\s*[0-9]{1,2}\s*(?:월|\.|/|-)\s*[0-9]{1,2}\s*(?:일)?)\s*$`)
	reAmendmentClauseEnd     = regexp.MustCompile(`([함음임다])\s+`)
	parentAnchorCues         = []string{
		"최초",
		"접수번호",
		"기제출",
		"정정대상",
		"원신고서",
		"원공시",
		"직전",
		"관련공시",
		"차정정",
	}
	rivalAnchorCues = []string{
		"대항",
		"경쟁",
		"상대방",
	}
	timeAnchorCues = []string{
		"일시",
		"시각",
		"시간",
	}
)

func IsAmendmentReasonHeading(line string) bool {
	return reAmendmentReasonHeading.MatchString(line)
}

func NextAmendmentValueLine(lines []string, i int) int {
	for j := i + 1; j < len(lines); j++ {
		t := strings.TrimSpace(lines[j])
		if t == "" {
			continue
		}
		if reAmendmentValueOnly.MatchString(t) {
			return j
		}
		return -1
	}
	return -1
}

func SplitTwoClauseCells(rest string) (string, string, bool) {
	ms := reAmendmentClauseEnd.FindAllStringSubmatchIndex(rest, -1)
	if len(ms) != 1 {
		return "", "", false
	}
	first := strings.TrimSpace(rest[:ms[0][3]])
	second := strings.TrimSpace(rest[ms[0][1]:])
	if first == "" || second == "" {
		return "", "", false
	}
	return first, second, true
}

func stripInlineSpaces(s string) string {
	return StripInlineSpaces(s)
}

func lastRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[len(r)-maxRunes:])
	}
	return s
}

func hasParentAnchorCue(s string) bool {
	compact := stripInlineSpaces(s)
	for _, cue := range parentAnchorCues {
		if strings.Contains(compact, cue) {
			return true
		}
	}
	return false
}

func hasRivalCue(s string) bool {
	compact := stripInlineSpaces(s)
	for _, cue := range rivalAnchorCues {
		if strings.Contains(compact, cue) {
			return true
		}
	}
	return false
}

func isTimestampContext(seg string) bool {
	lines := strings.Split(lastRunes(seg, 80), "\n")
	tail := strings.TrimRight(stripInlineSpaces(lastRunes(lines[len(lines)-1], 24)), ":：()[]-")
	if strings.HasSuffix(tail, "접수번호") {
		return false
	}
	for _, cue := range timeAnchorCues {
		if strings.Contains(tail, cue) {
			return true
		}
	}
	return false
}

func isAllowedValueCellRune(r rune, allowAnd bool) bool {
	if r >= '0' && r <= '9' {
		return true
	}
	if strings.ContainsRune(" \t\r\u00a0\u3000:-./()[],~년월일제호", r) {
		return true
	}
	return allowAnd && r == '및'
}

func isValueCellPrefix(s string) bool {
	runes := []rune(s)
	if len(runes) > 24 {
		return false
	}
	for _, r := range runes {
		if !isAllowedValueCellRune(r, false) {
			return false
		}
	}
	return true
}

func isAnchoredParentContext(seg string) bool {
	window := lastRunes(seg, 80)
	lines := strings.Split(window, "\n")
	curLine := lines[len(lines)-1]
	if hasParentAnchorCue(curLine) {
		return !hasRivalCue(curLine)
	}
	if len(lines) >= 2 && isValueCellPrefix(curLine) && hasParentAnchorCue(lines[len(lines)-2]) {
		combined := lines[len(lines)-2] + "\n" + curLine
		return !hasRivalCue(combined)
	}
	return false
}

func isSameLineListContinuation(seg string) bool {
	if strings.ContainsRune(seg, '\n') {
		return false
	}
	runes := []rune(seg)
	if len(runes) > 24 {
		return false
	}
	for _, r := range runes {
		if !isAllowedValueCellRune(r, true) {
			return false
		}
	}
	return !hasRivalCue(seg)
}

func is14ASCIIDigits(s string) bool {
	if len(s) != 14 {
		return false
	}
	for i := 0; i < 14; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

type rceptToken struct {
	start int
	end   int
	text  string
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func nextRceptToken(plainText string, from int) (rceptToken, bool) {
	for i := from; i+14 <= len(plainText); i++ {
		if !isASCIIDigit(plainText[i]) {
			continue
		}
		if i > 0 && isASCIIDigit(plainText[i-1]) {
			continue
		}
		if i+14 < len(plainText) && isASCIIDigit(plainText[i+14]) {
			for i+1 < len(plainText) && isASCIIDigit(plainText[i+1]) {
				i++
			}
			continue
		}
		return rceptToken{start: i, end: i + 14, text: plainText[i : i+14]}, true
	}
	return rceptToken{}, false
}

func ExtractParentRceptNo(plainText, selfRceptNo string) string {
	selfValid := is14ASCIIDigits(selfRceptNo)
	best := ""
	prevTokenEnd := 0
	prevWasAnchored := false
	for cursor := 0; cursor+14 <= len(plainText); {
		tok, ok := nextRceptToken(plainText, cursor)
		if !ok {
			break
		}
		cursor = tok.end
		if !IsValidRceptNoDigits(tok.text) {
			continue
		}
		seg := plainText[prevTokenEnd:tok.start]
		prevTokenEnd = tok.end
		if isTimestampContext(seg) {
			prevWasAnchored = false
			continue
		}
		anchored := isAnchoredParentContext(seg) || (prevWasAnchored && isSameLineListContinuation(seg))
		prevWasAnchored = anchored
		if !anchored || tok.text == selfRceptNo || (selfValid && tok.text >= selfRceptNo) {
			continue
		}
		if tok.text > best {
			best = tok.text
		}
	}
	return best
}

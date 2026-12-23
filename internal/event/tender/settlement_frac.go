package tender

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
)

func isFractionalCashAt(runes []rune, startRune, endRune int) bool {
	bStart, insideParen, lineBreakIdx := scanFracCashBack(runes, startRune)
	afterClause := scanFracCashForward(runes, endRune, insideParen)
	beforeClause := string(runes[bStart:startRune])
	if lineBreakIdx > 0 && len([]rune(strings.TrimSpace(beforeClause))) <= 6 {
		prevStart := lineBreakIdx
		for prevStart > 0 && lineBreakIdx-prevStart < 160 && runes[prevStart-1] != '\n' && runes[prevStart-1] != '\r' {
			prevStart--
		}
		beforeClause = string(runes[prevStart:lineBreakIdx]) + " " + beforeClause
	}
	combined := beforeClause + afterClause
	return containsAnySubstring(combined, []string{"단수주", "1주 미만", "1주미만", "단주"})
}

type backScanner struct {
	runes        []rune
	startRune    int
	parenDepth   int
	bStart       int
	insideParen  bool
	lineBreakIdx int
	done         bool
}

func (bs *backScanner) step(i int) {
	r := bs.runes[i]
	switch {
	case r == '\n' || r == '\r' || r == ';':
		if r != ';' {
			bs.lineBreakIdx = i
		}
		bs.bStart = i + 1
		bs.done = true
	case r == ')':
		bs.parenDepth++
		bs.bStart = i
	case r == '(':
		bs.stepOpenParen(i)
	case r == '.' && i+1 < bs.startRune && (bs.runes[i+1] == ' ' || bs.runes[i+1] == '\t'):
		bs.bStart = i + 1
		bs.done = true
	default:
		bs.bStart = i
	}
}

func (bs *backScanner) stepOpenParen(i int) {
	if bs.parenDepth == 0 {
		bs.insideParen = true
		bs.bStart = i
		bs.done = true
		return
	}
	bs.parenDepth--
	bs.bStart = i
}

func scanFracCashBack(runes []rune, startRune int) (int, bool, int) {
	bs := backScanner{
		runes:        runes,
		startRune:    startRune,
		bStart:       startRune,
		lineBreakIdx: -1,
	}
	limitBack := max(startRune-160, 0)
	for i := startRune - 1; i >= limitBack && !bs.done; i-- {
		bs.step(i)
	}
	return bs.bStart, bs.insideParen, bs.lineBreakIdx
}

func scanFracCashForward(runes []rune, endRune int, insideParen bool) string {
	sc := &fwdScanner{
		runes:       runes,
		limit:       min(endRune+160, len(runes)),
		insideParen: insideParen,
	}
	for i := endRune; i < sc.limit; i++ {
		if !sc.step(i) {
			break
		}
	}
	return sc.buf.String()
}

type fwdScanner struct {
	runes       []rune
	limit       int
	insideParen bool
	depth       int
	buf         strings.Builder
}

func (sc *fwdScanner) step(i int) bool {
	r := sc.runes[i]
	if r == '\n' || r == '\r' || r == ';' {
		return false
	}
	if sc.insideParen {
		return sc.stepInsideParen(r)
	}
	return sc.stepOutsideParen(r, i)
}

func (sc *fwdScanner) stepInsideParen(r rune) bool {
	switch r {
	case '(':
		sc.depth++
	case ')':
		if sc.depth == 0 {
			return false
		}
		sc.depth--
	}
	sc.buf.WriteRune(r)
	return true
}

func (sc *fwdScanner) stepOutsideParen(r rune, i int) bool {
	if r == '(' {
		sc.depth++
		return true
	}
	if r == ')' {
		if sc.depth > 0 {
			sc.depth--
		}
		return true
	}
	if sc.depth != 0 {
		return true
	}
	if r == '.' && i+1 < sc.limit && (sc.runes[i+1] == ' ' || sc.runes[i+1] == '\t') {
		return false
	}
	sc.buf.WriteRune(r)
	return true
}

const fractionalCashContextRunes = 330

func hasNonFractionalCashCue(s string, cues []string) bool {
	for _, cue := range cues {
		if hasNonFractionalCueWithin(s, cue, 0, len(s)) {
			return true
		}
	}
	return false
}

func hasNonFractionalCueWithin(s, cue string, from, to int) bool {
	for at := strings.Index(s[from:to], cue); at >= 0; at = strings.Index(s[from:to], cue) {
		start := from + at
		end := start + len(cue)
		if !isNegatedSwapCueAfter(s[end:]) && !isFractionalCashCue(s, start, end) {
			return true
		}
		from = end
	}
	return false
}

func isFractionalCashCue(s string, start, end int) bool {
	before := []rune(tailRunes(s[:start], fractionalCashContextRunes))
	cue := []rune(s[start:end])
	context := append(append(before, cue...), []rune(sliceRunes(s[end:], fractionalCashContextRunes))...)
	return isFractionalCashAt(context, len(before), len(before)+len(cue))
}

func hasAnchoredNonFractionalCash(cleaned string, anchorRe *event.Pattern, winRunes int) bool {
	for _, loc := range anchorRe.FindAllStringIndex(cleaned, -1) {
		window := sliceRunes(cleaned[loc[1]:], winRunes)
		if hasNonFractionalCueWithin(cleaned, "현금", loc[1], loc[1]+len(window)) {
			return true
		}
	}
	return false
}

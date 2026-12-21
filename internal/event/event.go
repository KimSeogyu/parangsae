package event

import (
	"regexp"
	"strings"

	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type Family string

const (
	FamilyTender     Family = "tender"
	FamilyRights     Family = "rights"
	FamilyBuyback    Family = "buyback"
	FamilyContract   Family = "contract"
	FamilyOwnership  Family = "ownership"
	FamilyMezzanine  Family = "mezzanine"
	FamilyGovernance Family = "governance"
	FamilyAdmin      Family = "admin"
)

type ParsedDisclosure struct {
	Family      Family
	RceptNo     string
	Supersedes  string
	StockCode   string
	ReportName  string
	EventDate   timeline.Date
	AvailableTs timeline.AvailableTs
	Detail      any
}

func (d ParsedDisclosure) Clone() any {
	d.Detail = timeline.ClonePayload(d.Detail)
	return d
}

func (d *ParsedDisclosure) ClonePtr() any {
	if d == nil {
		return (*ParsedDisclosure)(nil)
	}
	cp := *d
	cp.Detail = timeline.ClonePayload(cp.Detail)
	return &cp
}

type Parser interface {
	Family() Family
	Matches(reportName string) bool
	Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (ParsedDisclosure, error)
}

func ToDisclosureFact(d ParsedDisclosure, seq uint64) timeline.Fact {
	evTs := timeline.NewEventTs(d.EventDate.KSTMarketCloseMicros())
	avTs := d.AvailableTs
	if avTs.Micros() == 0 {
		avTs = timeline.NewAvailableTs(d.EventDate.KSTMarketCloseMicros())
	}
	return timeline.Fact{
		TS: timeline.Timestamps{
			Event:     evTs,
			Available: avTs,
			Received:  timeline.NewReceivedTs(avTs.Micros()),
		},
		Seq:    seq,
		Symbol: d.StockCode,
		Kind:   timeline.FactDisclosure,
		Payload: pit.DisclosureRecord{
			RceptNo:     d.RceptNo,
			Supersedes:  d.Supersedes,
			StockCode:   d.StockCode,
			ReportName:  d.ReportName,
			EventTs:     evTs,
			AvailableTs: avTs,
			Payload:     d.Detail,
		},
	}
}

func IsValidRceptNoDigits(cand string) bool {
	if len(cand) != 14 {
		return false
	}
	for i := 0; i < 14; i++ {
		if cand[i] < '0' || cand[i] > '9' {
			return false
		}
	}
	dt, err := timeline.ParseDate(cand[:8])
	if err != nil {
		return false
	}
	return dt.Year() >= 1990 && dt.Year() <= 2100
}

func IsAmendmentTitle(reportName string) bool {
	return strings.Contains(reportName, "정정") ||
		strings.Contains(reportName, "발행조건확정")
}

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

func IsAmendmentValueOnlyLine(line string) bool {
	return reAmendmentValueOnly.MatchString(line)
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

func isValueCellPrefix(s string) bool {
	runes := []rune(s)
	if len(runes) > 24 {
		return false
	}
	for _, r := range runes {
		switch {
		case r == ' ' || r == '\t' || r == '\r' || r == '\u00a0' || r == '\u3000':
		case r >= '0' && r <= '9':
		case r == ':' || r == '-' || r == '.' || r == '/' || r == '(' || r == ')' || r == '[' || r == ']' || r == ',' || r == '~':
		case r == '년' || r == '월' || r == '일' || r == '제' || r == '호':
		default:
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
		switch {
		case r == ' ' || r == '\t' || r == '\r' || r == '\u00a0' || r == '\u3000':
		case r >= '0' && r <= '9':
		case r == ':' || r == '-' || r == '.' || r == '/' || r == '(' || r == ')' || r == '[' || r == ']' || r == ',' || r == '~':
		case r == '년' || r == '월' || r == '일' || r == '제' || r == '호' || r == '및':
		default:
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

func ExtractParentRceptNo(plainText, selfRceptNo string) string {
	selfValid := is14ASCIIDigits(selfRceptNo)
	best := ""
	prevTokenEnd := 0
	prevWasAnchored := false
	for i := 0; i+14 <= len(plainText); i++ {
		if plainText[i] < '0' || plainText[i] > '9' {
			continue
		}
		if i > 0 && plainText[i-1] >= '0' && plainText[i-1] <= '9' {
			continue
		}
		if i+14 < len(plainText) && plainText[i+14] >= '0' && plainText[i+14] <= '9' {
			for i+1 < len(plainText) && plainText[i+1] >= '0' && plainText[i+1] <= '9' {
				i++
			}
			continue
		}
		tokenStart := i
		cand := plainText[tokenStart : tokenStart+14]
		i += 13
		if !IsValidRceptNoDigits(cand) {
			continue
		}
		seg := plainText[prevTokenEnd:tokenStart]
		prevTokenEnd = tokenStart + 14
		if isTimestampContext(seg) {
			prevWasAnchored = false
			continue
		}
		anchored := isAnchoredParentContext(seg) || (prevWasAnchored && isSameLineListContinuation(seg))
		prevWasAnchored = anchored
		if cand == selfRceptNo {
			continue
		}
		if selfValid && cand >= selfRceptNo {
			continue
		}
		if !anchored {
			continue
		}
		if cand > best {
			best = cand
		}
	}
	return best
}

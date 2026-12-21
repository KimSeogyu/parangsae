package opendart

import (
	"fmt"
	"sort"
	"strings"

	"parangsae/internal/event"
	"parangsae/internal/timeline"
)

const (
	TimeSourceEstimatedEOD1800KST = "estimated_eod_1800_kst"
	TimeSourceObservedLive        = "observed_live"
)

type RawDisclosure struct {
	Item        ListItem
	PlainText   string
	Supersedes  string
	AvailableTs timeline.AvailableTs
	EventTs     timeline.EventTs
	TimeSource  string
}

func isValid14DigitRceptToken(cand string) bool {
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

var (
	parentAnchorCues = []string{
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
	corpAffixes = []string{
		"주식회사",
		"(주)",
		"（주）",
		"㈜",
	}
)

func stripInlineSpaces(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\u00a0' || r == '\u3000' {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

func normalizeFilerName(raw string) string {
	s := strings.ToLower(stripInlineSpaces(raw))
	for s != "" {
		changed := false
		for _, affix := range corpAffixes {
			if strings.HasPrefix(s, affix) {
				s = strings.TrimPrefix(s, affix)
				changed = true
			}
			if strings.HasSuffix(s, affix) {
				s = strings.TrimSuffix(s, affix)
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return s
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
		return !hasRivalCue(lastRunes(curLine, 30))
	}
	if len(lines) >= 2 && isValueCellPrefix(curLine) && hasParentAnchorCue(lines[len(lines)-2]) {
		combined := lines[len(lines)-2] + "\n" + curLine
		return !hasRivalCue(lastRunes(combined, 30))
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

func ExtractParentRceptNo(plainText, selfRceptNo string) string {
	selfValid := ValidateRceptNo(selfRceptNo) == nil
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
		if !isValid14DigitRceptToken(cand) {
			continue
		}
		seg := plainText[prevTokenEnd:tokenStart]
		prevTokenEnd = tokenStart + 14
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

type filingRole uint8

const (
	roleInitial filingRole = iota + 1
	roleAmendment
	roleTerminal
	roleTerminalAmendment
)

func classifyDisclosureFamilyAndRole(reportName, plainText string) (event.Family, filingRole) {
	nm := strings.TrimSpace(reportName)
	isAmend := strings.Contains(nm, "기재정정") ||
		strings.Contains(nm, "첨부정정") ||
		strings.Contains(nm, "정정신고서") ||
		strings.Contains(nm, "발행조건확정")

	if strings.Contains(nm, "공개매수신고서") ||
		strings.Contains(nm, "공개매수정정신고서") ||
		strings.Contains(nm, "공개매수결과보고서") ||
		strings.Contains(nm, "공개매수철회신고서") ||
		strings.Contains(nm, "공개매수") {
		isTerm := strings.Contains(nm, "공개매수결과보고서") ||
			strings.Contains(nm, "공개매수철회신고서") ||
			strings.Contains(nm, "철회")
		switch {
		case isTerm && isAmend:
			return event.FamilyTender, roleTerminalAmendment
		case isTerm:
			return event.FamilyTender, roleTerminal
		case isAmend:
			return event.FamilyTender, roleAmendment
		default:
			return event.FamilyTender, roleInitial
		}
	}

	if strings.Contains(nm, "유상증자결정") {
		isWithdraw := strings.Contains(nm, "철회") ||
			(isAmend && (strings.Contains(plainText, "유상증자 철회") ||
				strings.Contains(plainText, "유상증자결정을 철회") ||
				strings.Contains(plainText, "유상증자를 철회")))
		switch {
		case isWithdraw && isAmend:
			return event.FamilyRights, roleTerminalAmendment
		case isWithdraw:
			return event.FamilyRights, roleTerminal
		case isAmend:
			return event.FamilyRights, roleAmendment
		default:
			return event.FamilyRights, roleInitial
		}
	}

	return "", 0
}

type chainGroupKey struct {
	corp   string
	family event.Family
	filer  string
}

func makeChainGroupKey(item ListItem, fam event.Family) chainGroupKey {
	corp := strings.TrimSpace(item.CorpCode)
	if corp == "" {
		corp = strings.TrimSpace(item.StockCode)
	}
	var filer string
	if fam == event.FamilyTender {
		filer = normalizeFilerName(item.FlrNm)
	}
	return chainGroupKey{
		corp:   corp,
		family: fam,
		filer:  filer,
	}
}

type chainHead struct {
	rceptNo    string
	rceptDate  timeline.Date
	isTerminal bool
}

func LinkAmendmentChains(items []RawDisclosure) ([]RawDisclosure, error) {
	type indexedItem struct {
		disc      RawDisclosure
		rceptDate timeline.Date
	}
	work := make([]indexedItem, len(items))
	for i, d := range items {
		rceptNo := strings.TrimSpace(d.Item.RceptNo)
		if err := ValidateRceptNo(rceptNo); err != nil {
			return nil, err
		}
		d.Item.RceptNo = rceptNo
		dt, err := parseRceptDate(rceptNo, d.Item.RceptDt)
		if err != nil {
			return nil, fmt.Errorf("opendart amend %s: %w", rceptNo, err)
		}
		if d.Item.RceptDt == "" {
			d.Item.RceptDt = dt.Compact()
		}
		work[i] = indexedItem{disc: d, rceptDate: dt}
	}

	sort.Slice(work, func(i, j int) bool {
		if work[i].rceptDate.Int() != work[j].rceptDate.Int() {
			return work[i].rceptDate.Int() < work[j].rceptDate.Int()
		}
		return work[i].disc.Item.RceptNo < work[j].disc.Item.RceptNo
	})

	ownerGroup := make(map[string]chainGroupKey, len(work))
	for i := range work {
		rceptNo := work[i].disc.Item.RceptNo
		if i > 0 && work[i-1].disc.Item.RceptNo == rceptNo {
			return nil, fmt.Errorf("opendart amend: duplicate rcept_no %s", rceptNo)
		}
		fam, _ := classifyDisclosureFamilyAndRole(work[i].disc.Item.ReportNm, work[i].disc.PlainText)
		ownerGroup[rceptNo] = makeChainGroupKey(work[i].disc.Item, fam)
	}

	heads := make(map[chainGroupKey]chainHead)
	out := make([]RawDisclosure, len(work))

	for i, w := range work {
		d := w.disc
		dt := w.rceptDate

		if d.AvailableTs.Micros() <= 0 {
			eod := dt.KSTMarketOpenMicros() + 9*3600*1_000_000
			d.AvailableTs = timeline.NewAvailableTs(eod)
			if d.EventTs.Micros() <= 0 || d.EventTs.Micros() > d.AvailableTs.Micros() {
				d.EventTs = timeline.NewEventTs(eod)
			}
			if d.TimeSource == "" {
				d.TimeSource = TimeSourceEstimatedEOD1800KST
			}
		} else {
			if d.EventTs.Micros() <= 0 {
				ev := d.AvailableTs.Micros()
				closeUs := dt.KSTMarketCloseMicros()
				if closeUs < ev {
					ev = closeUs
				}
				d.EventTs = timeline.NewEventTs(ev)
			}
			if d.EventTs.Micros() > d.AvailableTs.Micros() {
				return nil, fmt.Errorf("opendart amend %s: %w", d.Item.RceptNo, timeline.ErrAcausalTimestamp)
			}
			if d.TimeSource == "" {
				d.TimeSource = TimeSourceObservedLive
			}
		}

		fam, role := classifyDisclosureFamilyAndRole(d.Item.ReportNm, d.PlainText)
		gk := makeChainGroupKey(d.Item, fam)
		corp := gk.corp

		if d.Supersedes != "" {
			if err := ValidateRceptNo(d.Supersedes); err != nil {
				return nil, err
			}
			if d.Supersedes >= d.Item.RceptNo {
				return nil, fmt.Errorf("opendart amend %s: supersedes %s must precede self", d.Item.RceptNo, d.Supersedes)
			}
		} else if fam != "" && corp != "" {
			parent := ExtractParentRceptNo(d.PlainText, d.Item.RceptNo)
			parentGrp, parentInItems := ownerGroup[parent]
			head, hasHead := heads[gk]
			within365 := hasHead && dt.DaysSince(head.rceptDate) <= 365 && head.rceptNo < d.Item.RceptNo

			switch role {
			case roleInitial:
				d.Supersedes = ""
				heads[gk] = chainHead{rceptNo: d.Item.RceptNo, rceptDate: dt, isTerminal: false}
			case roleAmendment:
				if parent != "" && parentInItems && parentGrp == gk && parent < d.Item.RceptNo {
					d.Supersedes = parent
				} else if within365 && !head.isTerminal {
					d.Supersedes = head.rceptNo
				} else if parent != "" && !parentInItems && parent < d.Item.RceptNo {
					d.Supersedes = parent
				}
				heads[gk] = chainHead{rceptNo: d.Item.RceptNo, rceptDate: dt, isTerminal: false}
			case roleTerminal:
				if parent != "" && parentInItems && parentGrp == gk && parent < d.Item.RceptNo {
					d.Supersedes = parent
				} else if within365 && !head.isTerminal {
					d.Supersedes = head.rceptNo
				} else if parent != "" && !parentInItems && parent < d.Item.RceptNo {
					d.Supersedes = parent
				}
				heads[gk] = chainHead{rceptNo: d.Item.RceptNo, rceptDate: dt, isTerminal: true}
			case roleTerminalAmendment:
				if parent != "" && parentInItems && parentGrp == gk && parent < d.Item.RceptNo {
					d.Supersedes = parent
				} else if within365 {
					d.Supersedes = head.rceptNo
				} else if parent != "" && !parentInItems && parent < d.Item.RceptNo {
					d.Supersedes = parent
				}
				heads[gk] = chainHead{rceptNo: d.Item.RceptNo, rceptDate: dt, isTerminal: true}
			}
		}

		if d.Supersedes != "" && d.Supersedes >= d.Item.RceptNo {
			return nil, fmt.Errorf("opendart amend %s: invalid supersedes %s", d.Item.RceptNo, d.Supersedes)
		}
		out[i] = d
	}

	return out, nil
}

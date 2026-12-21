package opendart

import (
	"fmt"
	"regexp"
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

var (
	reJointFilerSuffix = regexp.MustCompile(`(?:외\d+(?:인|명|개사)|등)$`)
	corpAffixes        = []string{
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

func isJointFilerName(raw string) bool {
	return reJointFilerSuffix.MatchString(strings.ToLower(stripInlineSpaces(raw)))
}

func normalizeFilerName(raw string) string {
	s := reJointFilerSuffix.ReplaceAllString(strings.ToLower(stripInlineSpaces(raw)), "")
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

func ExtractParentRceptNo(plainText, selfRceptNo string) string {
	return event.ExtractParentRceptNo(plainText, selfRceptNo)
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

type chainOwner struct {
	key         chainGroupKey
	joint       bool
	compactText string
}

func hasRivalTenderCue(plainText string) bool {
	c := stripInlineSpaces(plainText)
	return strings.Contains(c, "대항") || strings.Contains(c, "경쟁") || strings.Contains(c, "상대방")
}

func filersCompatibleForSupersede(fam event.Family, parentOwner chainOwner, childKey chainGroupKey, childJoint bool, childText string) bool {
	if fam != event.FamilyTender {
		return true
	}
	if parentOwner.key.filer == childKey.filer {
		return true
	}
	if parentOwner.key.filer == "" || childKey.filer == "" {
		return false
	}
	if hasRivalTenderCue(childText) {
		return false
	}
	if childJoint && !parentOwner.joint {
		return true
	}
	if childJoint && parentOwner.joint {
		return strings.Contains(parentOwner.compactText, childKey.filer) ||
			strings.Contains(stripInlineSpaces(childText), parentOwner.key.filer)
	}
	return false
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

	owners := make(map[string]chainOwner, len(work))
	for i := range work {
		rceptNo := work[i].disc.Item.RceptNo
		if i > 0 && work[i-1].disc.Item.RceptNo == rceptNo {
			return nil, fmt.Errorf("opendart amend: duplicate rcept_no %s", rceptNo)
		}
		fam, _ := classifyDisclosureFamilyAndRole(work[i].disc.Item.ReportNm, work[i].disc.PlainText)
		owners[rceptNo] = chainOwner{
			key:         makeChainGroupKey(work[i].disc.Item, fam),
			joint:       isJointFilerName(work[i].disc.Item.FlrNm),
			compactText: stripInlineSpaces(work[i].disc.PlainText),
		}
	}

	heads := make(map[chainGroupKey]chainHead)
	out := make([]RawDisclosure, len(work))

	for i, w := range work {
		d := w.disc
		dt := w.rceptDate

		if d.AvailableTs.Micros() <= 0 {
			if d.EventTs.Micros() > 0 && d.EventTs.Micros() < dt.KSTDayStartMicros() {
				return nil, fmt.Errorf("opendart amend %s: event_ts precedes filing date %s: %w", d.Item.RceptNo, dt.ISO(), timeline.ErrAcausalTimestamp)
			}
			eod := dt.KSTMarketOpenMicros() + 9*3600*1_000_000
			d.AvailableTs = timeline.NewAvailableTs(eod)
			if d.EventTs.Micros() <= 0 || d.EventTs.Micros() > d.AvailableTs.Micros() {
				d.EventTs = timeline.NewEventTs(eod)
			}
			if d.TimeSource == "" {
				d.TimeSource = TimeSourceEstimatedEOD1800KST
			}
		} else {
			if d.AvailableTs.Micros() < dt.KSTDayStartMicros() {
				return nil, fmt.Errorf("opendart amend %s: available_ts precedes filing date %s: %w", d.Item.RceptNo, dt.ISO(), timeline.ErrAcausalTimestamp)
			}
			if d.EventTs.Micros() <= 0 {
				ev := d.AvailableTs.Micros()
				closeUs := dt.KSTMarketCloseMicros()
				if closeUs < ev {
					ev = closeUs
				}
				d.EventTs = timeline.NewEventTs(ev)
			} else if d.EventTs.Micros() < dt.KSTDayStartMicros() {
				return nil, fmt.Errorf("opendart amend %s: event_ts precedes filing date %s: %w", d.Item.RceptNo, dt.ISO(), timeline.ErrAcausalTimestamp)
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
		childJoint := isJointFilerName(d.Item.FlrNm)

		if d.Supersedes != "" {
			if err := ValidateRceptNo(d.Supersedes); err != nil {
				return nil, err
			}
			if d.Supersedes >= d.Item.RceptNo {
				return nil, fmt.Errorf("opendart amend %s: supersedes %s must precede self", d.Item.RceptNo, d.Supersedes)
			}
			parentOwner, parentInItems := owners[d.Supersedes]
			if !parentInItems {
				return nil, fmt.Errorf("opendart amend %s: orphan supersedes %s not present in batch", d.Item.RceptNo, d.Supersedes)
			}
			if gk.corp == "" || parentOwner.key.corp != gk.corp {
				return nil, fmt.Errorf("opendart amend %s: cross-corp supersedes %s (%s vs %s)", d.Item.RceptNo, d.Supersedes, gk.corp, parentOwner.key.corp)
			}
			if parentOwner.key.family != gk.family {
				return nil, fmt.Errorf("opendart amend %s: cross-family supersedes %s (%s vs %s)", d.Item.RceptNo, d.Supersedes, gk.family, parentOwner.key.family)
			}
			if !filersCompatibleForSupersede(fam, parentOwner, gk, childJoint, d.PlainText) {
				return nil, fmt.Errorf("opendart amend %s: cross-filer supersedes %s (%s vs %s)", d.Item.RceptNo, d.Supersedes, gk.filer, parentOwner.key.filer)
			}
		} else if fam != "" && corp != "" {
			parent := ExtractParentRceptNo(d.PlainText, d.Item.RceptNo)
			parentOwner, parentInItems := owners[parent]
			explicitParent := parent != "" && parentInItems &&
				parentOwner.key.corp == gk.corp &&
				parentOwner.key.family == gk.family &&
				filersCompatibleForSupersede(fam, parentOwner, gk, childJoint, d.PlainText) &&
				parent < d.Item.RceptNo
			head, hasHead := heads[gk]
			within365 := hasHead && dt.DaysSince(head.rceptDate) <= 365 && head.rceptNo < d.Item.RceptNo

			switch role {
			case roleInitial:
				d.Supersedes = ""
				heads[gk] = chainHead{rceptNo: d.Item.RceptNo, rceptDate: dt, isTerminal: false}
			case roleAmendment:
				if explicitParent {
					d.Supersedes = parent
				} else if within365 && !head.isTerminal {
					d.Supersedes = head.rceptNo
				}
				heads[gk] = chainHead{rceptNo: d.Item.RceptNo, rceptDate: dt, isTerminal: false}
			case roleTerminal:
				if explicitParent {
					d.Supersedes = parent
				} else if within365 && !head.isTerminal {
					d.Supersedes = head.rceptNo
				}
				heads[gk] = chainHead{rceptNo: d.Item.RceptNo, rceptDate: dt, isTerminal: true}
			case roleTerminalAmendment:
				if explicitParent {
					d.Supersedes = parent
				} else if within365 {
					d.Supersedes = head.rceptNo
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

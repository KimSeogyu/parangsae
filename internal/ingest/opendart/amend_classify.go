package opendart

import (
	"regexp"
	"strings"

	"parangsae/internal/event"
)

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

func isAmendmentReportNm(nm string) bool {
	return strings.Contains(nm, "기재정정") ||
		strings.Contains(nm, "첨부정정") ||
		strings.Contains(nm, "정정신고서") ||
		strings.Contains(nm, "발행조건확정")
}

func roleFromFlags(isTerm, isAmend bool) filingRole {
	switch {
	case isTerm && isAmend:
		return roleTerminalAmendment
	case isTerm:
		return roleTerminal
	case isAmend:
		return roleAmendment
	default:
		return roleInitial
	}
}

func isTenderReportNm(nm string) bool {
	return strings.Contains(nm, "공개매수")
}

func isRightsWithdrawal(nm, plainText string, isAmend bool) bool {
	if strings.Contains(nm, "철회") {
		return true
	}
	if !isAmend {
		return false
	}
	return strings.Contains(plainText, "유상증자 철회") ||
		strings.Contains(plainText, "유상증자결정을 철회") ||
		strings.Contains(plainText, "유상증자를 철회")
}

func classifyDisclosureFamilyAndRole(reportName, plainText string) (event.Family, filingRole) {
	nm := strings.TrimSpace(reportName)
	isAmend := isAmendmentReportNm(nm)
	if isTenderReportNm(nm) {
		isTerm := strings.Contains(nm, "공개매수결과보고서") ||
			strings.Contains(nm, "공개매수철회신고서") ||
			strings.Contains(nm, "철회")
		return event.FamilyTender, roleFromFlags(isTerm, isAmend)
	}
	if strings.Contains(nm, "유상증자결정") {
		return event.FamilyRights, roleFromFlags(isRightsWithdrawal(nm, plainText, isAmend), isAmend)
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

type filerCompatCheck struct {
	fam         event.Family
	parentOwner chainOwner
	childKey    chainGroupKey
	childJoint  bool
	childText   string
}

func hasRivalTenderCue(plainText string) bool {
	c := stripInlineSpaces(plainText)
	return strings.Contains(c, "대항") || strings.Contains(c, "경쟁") || strings.Contains(c, "상대방")
}

func filersCompatibleForSupersede(chk filerCompatCheck) bool {
	if chk.fam != event.FamilyTender {
		return true
	}
	if chk.parentOwner.key.filer == chk.childKey.filer {
		return true
	}
	if chk.parentOwner.key.filer == "" || chk.childKey.filer == "" {
		return false
	}
	if hasRivalTenderCue(chk.childText) {
		return false
	}
	if chk.childJoint && !chk.parentOwner.joint {
		return true
	}
	if chk.childJoint && chk.parentOwner.joint {
		return strings.Contains(chk.parentOwner.compactText, chk.childKey.filer) ||
			strings.Contains(stripInlineSpaces(chk.childText), chk.parentOwner.key.filer)
	}
	return false
}

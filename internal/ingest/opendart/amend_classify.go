package opendart

import (
	"regexp"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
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
	if _, amended, ok := splitReportTitleTags(nm); ok {
		return "", roleFromFlags(false, amended)
	}
	return "", 0
}

func splitReportTitleTags(reportName string) (string, bool, bool) {
	s := stripInlineSpaces(reportName)
	amended := false
	for strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			break
		}
		tag := s[1:end]
		if strings.Contains(tag, "정정") || strings.Contains(tag, "발행조건확정") || strings.Contains(tag, "연장결정") {
			amended = true
		}
		s = s[end+1:]
	}
	return s, amended, s != ""
}

type chainGroupKey struct {
	corp       string
	family     event.Family
	filer      string
	reportType string
}

func makeChainGroupKey(item ListItem, fam event.Family) chainGroupKey {
	corp := strings.TrimSpace(item.CorpCode)
	if corp == "" {
		corp = strings.TrimSpace(item.StockCode)
	}
	key := chainGroupKey{corp: corp, family: fam}
	switch fam {
	case event.FamilyTender:
		key.filer = normalizeFilerName(item.FlrNm)
	case "":
		key.filer = normalizeFilerName(item.FlrNm)
		key.reportType, _, _ = splitReportTitleTags(item.ReportNm)
	}
	return key
}

func titleChainGroup(item ListItem) chainGroupKey {
	fam, _ := classifyDisclosureFamilyAndRole(item.ReportNm, "")
	return makeChainGroupKey(item, fam)
}

func MaySucceed(later, earlier ListItem) bool {
	l, e := titleChainGroup(later), titleChainGroup(earlier)
	if l.filer == "" || e.filer == "" {
		l.filer = e.filer
	}
	return later.RceptNo > earlier.RceptNo && l == e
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

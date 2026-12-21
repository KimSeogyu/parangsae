package rights

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

type MethodKind string

const (
	MethodShareholderAllotment MethodKind = "SHAREHOLDER_ALLOTMENT"
	MethodThirdParty           MethodKind = "THIRD_PARTY"
	MethodGeneralPublic        MethodKind = "GENERAL_PUBLIC"
	MethodUnknown              MethodKind = "UNKNOWN"
)

type RightsOfferingDoc struct {
	RceptNo         string
	RceptDate       timeline.Date
	StockCode       string
	CorpName        string
	ReportName      string
	Method          MethodKind
	NewShares       fixed.Qty
	IssuePrice      fixed.Price
	RecordDate      timeline.Date
	ExRightsDate    timeline.Date
	AllotRatioTicks int64
	DiscountBps     fixed.Bps
	IsPreferred     bool
	IsAmendment     bool
	IsWithdrawn     bool
}

var (
	reMethodHeader        = regexp.MustCompile(`증\s*자\s*방\s*식`)
	reMethodShareholder   = regexp.MustCompile(`주\s*주\s*배\s*정\s*후\s*실\s*권\s*주\s*일\s*반\s*공\s*모|주\s*주\s*배\s*정(?:\s*증\s*자)?|주\s*주\s*우\s*선\s*공\s*모`)
	reMethodThirdParty    = regexp.MustCompile(`제\s*3\s*자\s*배\s*정(?:\s*증\s*자)?`)
	reMethodGeneralPublic = regexp.MustCompile(`일\s*반\s*공\s*모(?:\s*증\s*자)?`)

	reNewSharesHeader    = regexp.MustCompile(`신\s*주\s*의\s*(?:종\s*류\s*와\s*)?수`)
	reNewSharesStopBound = regexp.MustCompile(`액\s*면\s*가\s*액|증\s*자\s*전|자\s*금\s*조\s*달|증\s*자\s*방\s*식|(?:신\s*주\s*|예\s*정\s*|확\s*정\s*)?발\s*행\s*가\s*액|신\s*주\s*배\s*정\s*기\s*준\s*일`)
	reTwoColSharesBlock  = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])+(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*\r?\n[^\n0-9\-]{0,24}(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?[ \t|]+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reCommonSharesRow    = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reOtherSharesRow     = regexp.MustCompile(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reInlineNewShares    = regexp.MustCompile(`^(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(\s*주)?`)

	reConfirmedPriceHeader = regexp.MustCompile(`확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액`)
	rePlannedPriceHeader   = regexp.MustCompile(`(?:예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액|신\s*주\s*예\s*정\s*발\s*행\s*가\s*액)`)
	reGenericPriceHeader   = regexp.MustCompile(`(?:신\s*주\s*발\s*행\s*가\s*액|1\s*주\s*당\s*발\s*행\s*가\s*액)`)
	rePriceSkipTail        = regexp.MustCompile(`^\s*(?:산\s*정|결\s*정|에\s*관\s*한)`)
	reConfirmedPriceStop   = regexp.MustCompile(`예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액|확\s*정\s*예\s*정\s*일|기\s*준\s*주\s*가|액\s*면\s*가\s*액|신\s*주\s*배\s*정|산\s*정\s*방\s*법|청\s*약\s*기\s*일|납\s*입\s*기\s*일`)
	rePlannedPriceStop     = regexp.MustCompile(`확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액|확\s*정\s*예\s*정\s*일|기\s*준\s*주\s*가|액\s*면\s*가\s*액|신\s*주\s*배\s*정|산\s*정\s*방\s*법|청\s*약\s*기\s*일|납\s*입\s*기\s*일`)
	reTwoColPriceBlock     = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))+(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))*\r?\n[^\n0-9\-]{0,24}(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*원?[ \t|]+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*원?`)
	reCommonPriceRow       = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\]|\s*\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)
	reOtherPriceRow        = regexp.MustCompile(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\]|\s*\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)
	reInlinePriceTail      = regexp.MustCompile(`^(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\)|1\s*주\s*당|주\s*당|금)*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)

	reRecordDateAnchor = regexp.MustCompile(`신\s*주\s*배\s*정\s*기\s*준\s*일`)
	reRecordDateTail   = regexp.MustCompile(`^(?:[^0-9]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,30}?(20[0-9]{2})\s*(?:년|\.|/|-)\s*([0-9]{1,2})\s*(?:월|\.|/|-)\s*([0-9]{1,2})`)
	reAllotRatio       = regexp.MustCompile(`1\s*주\s*당\s*신\s*주\s*배\s*정\s*주\s*식\s*수(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|기\s*명\s*식|보\s*통\s*주(?:식)?)*([0-9]+(?:\.[0-9]+)?)`)
	reDiscount         = regexp.MustCompile(`할\s*인\s*율(?:\s*\(\s*주\s*[0-9]*\s*\)|\s*\([^)]{0,20}\))*\s*[:|]?\s*([0-9]+(?:\.[0-9]+)?)\s*%`)
)

type Parser struct{}

func (Parser) Family() event.Family { return event.FamilyRights }

func (Parser) Matches(reportName string) bool {
	if strings.Contains(reportName, "[첨부정정]") {
		return false
	}
	return strings.Contains(reportName, "유상증자결정")
}

func (Parser) Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error) {
	doc, err := ParseRightsDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyRights,
		RceptNo:    rceptNo,
		Supersedes: extractParentRceptNo(plainText, rceptNo),
		StockCode:  stockCode,
		ReportName: reportName,
		EventDate:  doc.RceptDate,
		Detail:     doc,
	}, nil
}

func ComputeKRXExRightsDate(recordDate timeline.Date) timeline.Date {
	return instrument.KRXExRightsDate(recordDate)
}

func ParseRightsDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (RightsOfferingDoc, error) {
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return RightsOfferingDoc{}, err
	}
	isAmend := strings.Contains(reportName, "기재정정") ||
		strings.Contains(reportName, "발행조건확정") ||
		strings.Contains(reportName, "첨부정정")
	isWithdrawn := strings.Contains(reportName, "철회") ||
		(isAmend && (strings.Contains(plainText, "유상증자 철회") ||
			strings.Contains(plainText, "유상증자철회") ||
			strings.Contains(plainText, "유상증자결정을 철회") ||
			strings.Contains(plainText, "유상증자 결정을 철회") ||
			strings.Contains(plainText, "유상증자를 철회")))

	doc := RightsOfferingDoc{
		RceptNo:     rceptNo,
		RceptDate:   dt,
		StockCode:   stockCode,
		CorpName:    corpName,
		ReportName:  reportName,
		Method:      classifyMethod(plainText),
		IsPreferred: isPreferredKRXCode(stockCode) || strings.Contains(reportName, "우선주") || strings.Contains(reportName, "종류주"),
		IsAmendment: isAmend,
		IsWithdrawn: isWithdrawn,
	}

	newShares, tablePref := extractNewSharesAndPreferred(plainText)
	doc.NewShares = newShares
	if tablePref {
		doc.IsPreferred = true
	}

	doc.IssuePrice = extractIssuePrice(plainText, doc.IsPreferred)

	for _, loc := range reRecordDateAnchor.FindAllStringIndex(plainText, -1) {
		win := sliceRunes(plainText[loc[1]:], 60)
		if m := reRecordDateTail.FindStringSubmatch(win); len(m) == 4 {
			if recDt := parseStrictYMD(m[1], m[2], m[3]); !recDt.IsZero() {
				doc.RecordDate = recDt
				doc.ExRightsDate = ComputeKRXExRightsDate(recDt)
				break
			}
		}
	}

	if m := reAllotRatio.FindStringSubmatch(plainText); len(m) == 2 {
		if ticks, err := fixed.ParseDecimal(truncateDecimal8(m[1])); err == nil && ticks > 0 {
			doc.AllotRatioTicks = ticks
		}
	}
	if m := reDiscount.FindStringSubmatch(plainText); len(m) == 2 {
		if ticks, err := fixed.ParseDecimal(truncateDecimal8(m[1])); err == nil {
			if bps, err := fixed.MulDivFloor(ticks, 100, fixed.Scale); err == nil {
				doc.DiscountBps = fixed.NewBps(bps)
			}
		}
	}
	return doc, nil
}

func classifyMethod(txt string) MethodKind {
	for _, loc := range reMethodHeader.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 80)
		if m := earliestMethodIn(win); m != MethodUnknown {
			return m
		}
	}
	return earliestMethodIn(txt)
}

func earliestMethodIn(s string) MethodKind {
	bestKind := MethodUnknown
	bestPos := -1
	consider := func(re *regexp.Regexp, kind MethodKind) {
		loc := re.FindStringIndex(s)
		if loc == nil {
			return
		}
		if bestPos < 0 || loc[0] < bestPos {
			bestPos = loc[0]
			bestKind = kind
		}
	}
	consider(reMethodShareholder, MethodShareholderAllotment)
	consider(reMethodThirdParty, MethodThirdParty)
	consider(reMethodGeneralPublic, MethodGeneralPublic)
	return bestKind
}

func extractNewSharesAndPreferred(txt string) (fixed.Qty, bool) {
	for _, loc := range reNewSharesHeader.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 300)
		if stop := reNewSharesStopBound.FindStringIndex(win); stop != nil {
			win = win[:stop[0]]
		}

		if m := reTwoColSharesBlock.FindStringSubmatch(win); len(m) == 3 {
			var cVal, oVal int64
			cZero := m[1] == "-"
			if !cZero {
				if v, err := parseCommaInt(m[1]); err == nil {
					if v == 0 {
						cZero = true
					} else {
						cVal = v
					}
				}
			}
			if m[2] != "-" {
				if v, err := parseCommaInt(m[2]); err == nil && v > 0 {
					oVal = v
				}
			}
			if cVal > 0 {
				q, _ := fixed.QtyFromInt(cVal)
				return q, false
			}
			if cZero && oVal > 0 {
				q, _ := fixed.QtyFromInt(oVal)
				return q, true
			}
			continue
		}

		var commonFound bool
		var commonZero bool
		var commonVal int64
		if m := reCommonSharesRow.FindStringSubmatch(win); len(m) == 2 {
			commonFound = true
			if m[1] == "-" {
				commonZero = true
			} else if v, err := parseCommaInt(m[1]); err == nil {
				if v == 0 {
					commonZero = true
				} else if v > 0 {
					commonVal = v
				}
			}
		}

		var otherVal int64
		for _, m := range reOtherSharesRow.FindAllStringSubmatch(win, -1) {
			if len(m) == 2 && m[1] != "-" {
				if v, err := parseCommaInt(m[1]); err == nil && v > otherVal {
					otherVal = v
				}
			}
		}

		if commonVal > 0 {
			q, _ := fixed.QtyFromInt(commonVal)
			return q, false
		}
		if otherVal > 0 && (!commonFound || commonZero) {
			q, _ := fixed.QtyFromInt(otherVal)
			return q, true
		}
		if !commonFound {
			if m := reInlineNewShares.FindStringSubmatchIndex(win); len(m) >= 6 {
				tok := win[m[2]:m[3]]
				if tok != "-" {
					hadJu := m[4] >= 0 && m[5] > m[4]
					after := win[m[1]:]
					if !isDisallowedBareQtySuffix(after, hadJu) {
						if v, err := parseCommaInt(tok); err == nil && v > 0 {
							q, _ := fixed.QtyFromInt(v)
							return q, false
						}
					}
				}
			}
		}
	}
	return fixed.Qty{}, false
}

func extractIssuePrice(txt string, allowPreferredFallback bool) fixed.Price {
	if px := extractPriceForHeader(txt, reConfirmedPriceHeader, reConfirmedPriceStop, allowPreferredFallback); !px.IsZero() {
		return px
	}
	if px := extractPriceForHeader(txt, rePlannedPriceHeader, rePlannedPriceStop, allowPreferredFallback); !px.IsZero() {
		return px
	}
	return extractPriceForHeader(txt, reGenericPriceHeader, rePlannedPriceStop, allowPreferredFallback)
}

func extractPriceForHeader(txt string, headerRe, stopRe *regexp.Regexp, allowPreferredFallback bool) fixed.Price {
	for _, loc := range headerRe.FindAllStringIndex(txt, -1) {
		tail := txt[loc[1]:]
		if rePriceSkipTail.MatchString(tail) {
			continue
		}
		win := sliceRunes(tail, 160)
		if stop := stopRe.FindStringIndex(win); stop != nil {
			win = win[:stop[0]]
		}

		if m := reTwoColPriceBlock.FindStringSubmatch(win); len(m) == 3 {
			if m[1] != "-" {
				if v, err := parseCommaInt(m[1]); err == nil && v > 0 {
					if px, err := fixed.PriceFromInt(v); err == nil {
						return px
					}
				}
			}
			if allowPreferredFallback && m[2] != "-" {
				if v, err := parseCommaInt(m[2]); err == nil && v > 0 {
					if px, err := fixed.PriceFromInt(v); err == nil {
						return px
					}
				}
			}
			continue
		}

		if m := reCommonPriceRow.FindStringSubmatchIndex(win); len(m) >= 6 {
			tok := win[m[2]:m[3]]
			if tok != "-" {
				hasWon := m[4] >= 0 && m[5] > m[4]
				if hasWon || !isDisallowedBarePriceSuffix(win[m[1]:]) {
					if v, err := parseCommaInt(tok); err == nil && v > 0 {
						if px, err := fixed.PriceFromInt(v); err == nil {
							return px
						}
					}
				}
			}
			if allowPreferredFallback {
				if pm := reOtherPriceRow.FindStringSubmatchIndex(win); len(pm) >= 6 {
					ptok := win[pm[2]:pm[3]]
					if ptok != "-" {
						hasWon := pm[4] >= 0 && pm[5] > pm[4]
						if hasWon || !isDisallowedBarePriceSuffix(win[pm[1]:]) {
							if v, err := parseCommaInt(ptok); err == nil && v > 0 {
								if px, err := fixed.PriceFromInt(v); err == nil {
									return px
								}
							}
						}
					}
				}
			}
			continue
		}

		if allowPreferredFallback {
			if pm := reOtherPriceRow.FindStringSubmatchIndex(win); len(pm) >= 6 {
				ptok := win[pm[2]:pm[3]]
				if ptok != "-" {
					hasWon := pm[4] >= 0 && pm[5] > pm[4]
					if hasWon || !isDisallowedBarePriceSuffix(win[pm[1]:]) {
						if v, err := parseCommaInt(ptok); err == nil && v > 0 {
							if px, err := fixed.PriceFromInt(v); err == nil {
								return px
							}
						}
					}
				}
				continue
			}
		}

		if m := reInlinePriceTail.FindStringSubmatchIndex(win); len(m) >= 6 {
			tok := win[m[2]:m[3]]
			if tok == "-" {
				continue
			}
			hasWon := m[4] >= 0 && m[5] > m[4]
			if !hasWon && isDisallowedBarePriceSuffix(win[m[1]:]) {
				continue
			}
			if v, err := parseCommaInt(tok); err == nil && v > 0 {
				if px, err := fixed.PriceFromInt(v); err == nil {
					return px
				}
			}
		}
	}
	return fixed.Price{}
}

func isPreferredKRXCode(stockCode string) bool {
	if len(stockCode) != 6 {
		return false
	}
	for i := 0; i < 5; i++ {
		if stockCode[i] < '0' || stockCode[i] > '9' {
			return false
		}
	}
	last := stockCode[5]
	return (last >= '5' && last <= '9') || (last >= 'A' && last <= 'Z') || (last >= 'a' && last <= 'z')
}

func isDisallowedBarePriceSuffix(after string) bool {
	if len(after) > 0 && (after[0] >= '0' && after[0] <= '9' || after[0] == ',' || after[0] == '.') {
		return true
	}
	trimmed := strings.TrimLeft(after, " \t")
	for _, bad := range []string{"년", "월", "일", "주", "%", "개", "회", "차"} {
		if strings.HasPrefix(trimmed, bad) {
			return true
		}
	}
	return false
}

func isDisallowedBareQtySuffix(after string, hadJu bool) bool {
	if hadJu && strings.HasPrefix(after, "당") {
		return true
	}
	if len(after) > 0 && (after[0] >= '0' && after[0] <= '9' || after[0] == ',' || after[0] == '.') {
		return true
	}
	if hadJu {
		return false
	}
	trimmed := strings.TrimLeft(after, " \t")
	for _, bad := range []string{"원", "년", "월", "일", "%", "개", "회", "차"} {
		if strings.HasPrefix(trimmed, bad) {
			return true
		}
	}
	return false
}

func extractParentRceptNo(plainText, selfRceptNo string) string {
	if selfRceptNo == "" {
		return ""
	}
	var bestAnchored string
	var bestAny string
	for i := 0; i < len(plainText); {
		if plainText[i] < '0' || plainText[i] > '9' {
			i++
			continue
		}
		j := i
		for j < len(plainText) && plainText[j] >= '0' && plainText[j] <= '9' {
			j++
		}
		if j-i == 14 {
			cand := plainText[i:j]
			if isValidRceptNo(cand) && cand < selfRceptNo {
				if cand > bestAny {
					bestAny = cand
				}
				start := i - 96
				if start < 0 {
					start = 0
				}
				if hasParentCitationCue(plainText[start:i]) && cand > bestAnchored {
					bestAnchored = cand
				}
			}
		}
		i = j
	}
	if bestAnchored != "" {
		return bestAnchored
	}
	return bestAny
}

func isValidRceptNo(s string) bool {
	if len(s) != 14 || s[8:] == "000000" {
		return false
	}
	for i := 0; i < 14; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return !parseStrictYMD(s[:4], s[4:6], s[6:8]).IsZero()
}

func hasParentCitationCue(before string) bool {
	for _, cue := range []string{"접수번호", "접수", "신고서", "보고서", "정정", "철회", "최초", "원안", "당초", "이전", "rcept"} {
		if strings.Contains(before, cue) {
			return true
		}
	}
	return false
}

func parseCommaInt(s string) (int64, error) {
	return strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 10, 64)
}

func parseStrictYMD(ys, ms, ds string) timeline.Date {
	y, err1 := strconv.Atoi(ys)
	m, err2 := strconv.Atoi(ms)
	d, err3 := strconv.Atoi(ds)
	if err1 != nil || err2 != nil || err3 != nil {
		return timeline.Date{}
	}
	if y < 1999 || y > 2099 || m < 1 || m > 12 || d < 1 || d > 31 {
		return timeline.Date{}
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Year() != y || int(t.Month()) != m || t.Day() != d {
		return timeline.Date{}
	}
	return timeline.MakeDate(y, time.Month(m), d)
}

func truncateDecimal8(s string) string {
	idx := strings.IndexByte(s, '.')
	if idx < 0 {
		return s
	}
	if len(s)-(idx+1) > 8 {
		return s[:idx+1+8]
	}
	return s
}

func sliceRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func TheoreticalExRightsPrice(cumPrice, issuePrice fixed.Price, allotRatioTicks int64) (fixed.Price, error) {
	if cumPrice.IsZero() || allotRatioTicks <= 0 {
		return fixed.Price{}, fmt.Errorf("rights: invalid inputs for theoretical ex-rights price")
	}
	issuePart, err := fixed.MulDivFloor(issuePrice.Ticks(), allotRatioTicks, fixed.Scale)
	if err != nil {
		return fixed.Price{}, err
	}
	num, err := fixed.CheckedAdd(cumPrice.Ticks(), issuePart)
	if err != nil {
		return fixed.Price{}, err
	}
	den, err := fixed.CheckedAdd(fixed.Scale, allotRatioTicks)
	if err != nil {
		return fixed.Price{}, err
	}
	resTicks, err := fixed.MulDivFloor(num, fixed.Scale, den)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.NewPrice(resTicks)
}

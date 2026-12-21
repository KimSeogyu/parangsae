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

const rightsYmdPat = `(20[0-9]{2})\s*(?:년|\.|/|-)\s*([0-9]{1,2})\s*(?:월|\.|/|-)\s*([0-9]{1,2})\s*(?:일|\.)?`

var (
	reMethodHeader        = regexp.MustCompile(`증\s*자\s*방\s*식`)
	reMethodShareholder   = regexp.MustCompile(`주\s*주\s*배\s*정\s*후\s*실\s*권\s*주\s*일\s*반\s*공\s*모|주\s*주\s*배\s*정(?:\s*증\s*자)?|주\s*주\s*우\s*선\s*공\s*모`)
	reMethodThirdParty    = regexp.MustCompile(`제\s*3\s*자\s*배\s*정(?:\s*증\s*자)?`)
	reMethodGeneralPublic = regexp.MustCompile(`일\s*반\s*공\s*모(?:\s*증\s*자)?`)

	reNewSharesHeader    = regexp.MustCompile(`신\s*주\s*의\s*(?:종\s*류\s*와\s*)?수`)
	reNewSharesStopBound = regexp.MustCompile(`액\s*면\s*가\s*액|증\s*자\s*전|자\s*금\s*조\s*달|증\s*자\s*방\s*식|(?:신\s*주\s*|예\s*정\s*|확\s*정\s*)?발\s*행\s*가\s*액|신\s*주\s*배\s*정\s*기\s*준\s*일`)
	reTwoColSharesBlock  = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])+(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*\r?\n(?:[-|: \t]+\r?\n)?(?:[^\n0-9\-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,28}(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?[ \t|]+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reCommonSharesRow    = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reOtherSharesRow     = regexp.MustCompile(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reInlineNewShares    = regexp.MustCompile(`^(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(\s*주)?`)

	reConfirmedPriceHeader = regexp.MustCompile(`확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액`)
	rePlannedPriceHeader   = regexp.MustCompile(`(?:예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액|신\s*주\s*예\s*정\s*발\s*행\s*가\s*액)`)
	reGenericPriceHeader   = regexp.MustCompile(`(?:신\s*주\s*발\s*행\s*가\s*액|1\s*주\s*당\s*발\s*행\s*가\s*액)`)
	rePriceSkipTail        = regexp.MustCompile(`^\s*(?:산\s*정|결\s*정|에\s*관\s*한)`)
	reConfirmedPriceStop   = regexp.MustCompile(`예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액|확\s*정\s*예\s*정\s*일|기\s*준\s*주\s*가|액\s*면\s*가\s*액|신\s*주\s*배\s*정|산\s*정\s*방\s*법|청\s*약\s*기\s*일|납\s*입\s*기\s*일`)
	rePlannedPriceStop     = regexp.MustCompile(`확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액|확\s*정\s*예\s*정\s*일|기\s*준\s*주\s*가|액\s*면\s*가\s*액|신\s*주\s*배\s*정|산\s*정\s*방\s*법|청\s*약\s*기\s*일|납\s*입\s*기\s*일`)
	reTwoColPriceBlock     = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))+(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))*\r?\n(?:[-|: \t]+\r?\n)?(?:[^\n0-9\-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,28}(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*원?[ \t|]+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*원?`)
	reCommonPriceRow       = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\]|\s*\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)
	reOtherPriceRow        = regexp.MustCompile(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\]|\s*\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)
	reInlinePriceTail      = regexp.MustCompile(`^(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\)|1\s*주\s*당|주\s*당|금)*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)
	rePriceCellTok         = regexp.MustCompile(`(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*원?`)

	reCommonClass = regexp.MustCompile(`보\s*통\s*주(?:식)?`)
	reOtherClass  = regexp.MustCompile(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?`)
	reFootnoteTag = regexp.MustCompile(`\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]`)

	reRecordDateAnchor   = regexp.MustCompile(`신\s*주\s*배\s*정\s*기\s*준\s*일`)
	reRecordDateTail     = regexp.MustCompile(`^(?:[^0-9]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,30}?(20[0-9]{2})\s*(?:년|\.|/|-)\s*([0-9]{1,2})\s*(?:월|\.|/|-)\s*([0-9]{1,2})`)
	reAllotRatioAnchor   = regexp.MustCompile(`1\s*주\s*당\s*신\s*주\s*배\s*정\s*주\s*식\s*수`)
	reAllotRatioStop     = regexp.MustCompile(`청\s*약|납\s*입|신\s*주\s*배\s*정\s*기\s*준\s*일|상\s*장\s*예\s*정|할\s*인\s*율|신\s*주\s*권|기\s*타\s*투\s*자`)
	reAllotInline        = regexp.MustCompile(`^(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*단\s*위\s*[:\s]\s*주\s*\)|기\s*명\s*식|보\s*통\s*주(?:식)?)*([0-9]+(?:\.[0-9]+)?)`)
	reAllotRowCommon     = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]+(?:\.[0-9]+)?)`)
	reAllotRowOther      = regexp.MustCompile(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]+(?:\.[0-9]+)?)`)
	reAllotRowLabelStrip = regexp.MustCompile(`^(?:[\s:|·•-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|1\s*주\s*당\s*신\s*주\s*배\s*정\s*주\s*식\s*수|1\s*주\s*당\s*배\s*정\s*주\s*식\s*수|신\s*주\s*배\s*정\s*주\s*식\s*수|배\s*정\s*주\s*식\s*수|배\s*정\s*비\s*율)+`)
	reAllotCellTok       = regexp.MustCompile(`(-|[0-9]+(?:\.[0-9]+)?)\s*주?`)
	reDiscount           = regexp.MustCompile(`할\s*인\s*율(?:\s*\(\s*주\s*[0-9]*\s*\)|\s*\([^)]{0,20}\))*\s*[:|]?\s*([0-9]+(?:\.[0-9]+)?)\s*%`)

	reRightsAmendBefore    = regexp.MustCompile(`정\s*정\s*전`)
	reRightsAmendAfter     = regexp.MustCompile(`정\s*정\s*후`)
	reRightsVertBefore     = regexp.MustCompile(`^[\s\-•·\[({\x{3010}]*정\s*정\s*전(?:[\])}\x{3011}\s:|]|$)`)
	reRightsVertAfter      = regexp.MustCompile(`^([\s\-•·\[({\x{3010}]*정\s*정\s*후[\])}\x{3011}\s:|]*)`)
	reRightsRomanHdr       = regexp.MustCompile(`^\s*(?:I|II|III|IV|V|Ⅰ|Ⅱ|Ⅲ|Ⅳ|Ⅴ)\s*[.\)]\s*\S`)
	reRightsBracketHdr     = regexp.MustCompile(`^\s*(?:【|\[\s*본\s*문\s*\])`)
	reRightsStandalone     = regexp.MustCompile(`^\s*주\s*요\s*사\s*항\s*보\s*고\s*서(?:\s*\([^)]*\))?\s*$`)
	reRightsBodyItem1      = regexp.MustCompile(`^\s*1\s*[.\)]\s*신\s*주\s*의\s*(?:종\s*류\s*와\s*)?수\s*$`)
	reRightsItemNum        = regexp.MustCompile(`^\s*([0-9]{1,2})\s*[.\)]`)
	reSecondPriceHeader    = regexp.MustCompile(`2\s*차\s*발\s*행\s*가\s*액`)
	reFirstPriceHeader     = regexp.MustCompile(`1\s*차\s*발\s*행\s*가\s*액`)
	reTieredPriceStop      = regexp.MustCompile(`[12]\s*차\s*발\s*행\s*가\s*액|` + rePlannedPriceStop.String())
	reWsSkippedPriceColHdr = regexp.MustCompile(`액\s*면\s*가(?:\s*액)?|[12]\s*차\s*발\s*행\s*가\s*액`)
	reRightsTabOrSpace     = regexp.MustCompile(`(?:\t+|\s{2,})`)
	reRightsCmpRowLabel    = regexp.MustCompile(`^(?:[0-9]{1,2}\s*[.\)]\s*|[가-하]\s*[.\)]\s*)?(?:신\s*주\s*의\s*(?:종\s*류\s*와\s*)?수|증\s*자\s*방\s*식|확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액|예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가\s*액|신\s*주\s*예\s*정\s*발\s*행\s*가\s*액|신\s*주\s*발\s*행\s*가\s*액|1\s*주\s*당\s*발\s*행\s*가\s*액|신\s*주\s*배\s*정\s*기\s*준\s*일|1\s*주\s*당\s*신\s*주\s*배\s*정\s*주\s*식\s*수|할\s*인\s*율)(?:\s*\([^)]{0,20}\))*`)
	reRightsSingleYMD      = regexp.MustCompile(`(?:` + rightsYmdPat + `|미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-)`)
	reRightsCmpValueTok    = regexp.MustCompile(`(?:미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]+(?:\.[0-9]+)?)\s*\)?\s*(?:원|주|%)?`)
	reLeadingPriceClass    = regexp.MustCompile(`^(?:[\s:|·•-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\)|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?)+`)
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
	var supersedes string
	if doc.IsAmendment || doc.IsWithdrawn || event.IsAmendmentTitle(reportName) {
		supersedes = event.ExtractParentRceptNo(plainText, rceptNo)
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyRights,
		RceptNo:    rceptNo,
		Supersedes: supersedes,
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

	mainBody, fallbackAfter := splitRightsAmendmentSections(plainText)
	withdrawCheckText := mainBody
	if fallbackAfter != "" {
		withdrawCheckText = mainBody + "\n" + fallbackAfter
	}
	isWithdrawn := strings.Contains(reportName, "철회") ||
		(isAmend && hasRightsWithdrawalPhrase(withdrawCheckText)) ||
		(isAmend && fallbackAfter == "" && hasRightsWithdrawalPhrase(plainText))

	doc := parseRightsFields(rceptNo, dt, stockCode, corpName, reportName, isAmend, isWithdrawn, mainBody)
	if fallbackAfter != "" {
		fb := parseRightsFields(rceptNo, dt, stockCode, corpName, reportName, isAmend, isWithdrawn, fallbackAfter)
		if doc.Method == MethodUnknown {
			doc.Method = fb.Method
		}
		if doc.NewShares.IsZero() && !fb.NewShares.IsZero() {
			doc.NewShares = fb.NewShares
			if fb.IsPreferred {
				doc.IsPreferred = true
			}
		}
		if doc.IssuePrice.IsZero() {
			doc.IssuePrice = fb.IssuePrice
		}
		if doc.RecordDate.IsZero() && !fb.RecordDate.IsZero() {
			doc.RecordDate = fb.RecordDate
			doc.ExRightsDate = fb.ExRightsDate
		}
		if doc.AllotRatioTicks == 0 {
			doc.AllotRatioTicks = fb.AllotRatioTicks
		}
		if doc.DiscountBps.Int64() == 0 {
			doc.DiscountBps = fb.DiscountBps
		}
	}
	return doc, nil
}

var (
	rightsWithdrawalPhrases = []string{
		"유상증자 철회",
		"유상증자철회",
		"유상증자결정을 철회",
		"유상증자 결정을 철회",
		"유상증자를 철회",
	}
	rightsHypotheticalSuffixes = []string{"할수", "될수", "가능", "경우", "여부", "시에는"}
	rightsNegatedSubstrings    = []string{
		"계획없", "계획이없", "계획은없",
		"예정없", "예정이없",
		"사유없", "사유가없",
		"하지않", "하지아니", "되지않", "되지아니",
		"않", "없음", "없습니다", "없다", "없이", "아니",
		"해당없", "해당사항없", "미해당", "불가", "금지",
	}
)

func hasRightsWithdrawalPhrase(txt string) bool {
	for _, phrase := range rightsWithdrawalPhrases {
		search := txt
		for {
			idx := strings.Index(search, phrase)
			if idx < 0 {
				break
			}
			search = search[idx+len(phrase):]
			clause := search
			if stop := strings.IndexAny(clause, ".\n;,"); stop >= 0 {
				clause = clause[:stop]
			}
			tail := stripInlineSpaces(sliceRunes(clause, 20))
			ignored := false
			for _, suffix := range rightsHypotheticalSuffixes {
				if strings.HasPrefix(tail, suffix) {
					ignored = true
					break
				}
			}
			if !ignored {
				for _, neg := range rightsNegatedSubstrings {
					if strings.Contains(tail, neg) {
						ignored = true
						break
					}
				}
			}
			if !ignored {
				return true
			}
		}
	}
	return false
}

func stripInlineSpaces(s string) string {
	var sb strings.Builder
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\u00a0' || r == '\u3000' {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

func parseRightsFields(rceptNo string, dt timeline.Date, stockCode, corpName, reportName string, isAmend, isWithdrawn bool, body string) RightsOfferingDoc {
	doc := RightsOfferingDoc{
		RceptNo:     rceptNo,
		RceptDate:   dt,
		StockCode:   stockCode,
		CorpName:    corpName,
		ReportName:  reportName,
		Method:      classifyMethod(body),
		IsPreferred: isPreferredKRXCode(stockCode) || strings.Contains(reportName, "우선주") || strings.Contains(reportName, "종류주"),
		IsAmendment: isAmend,
		IsWithdrawn: isWithdrawn,
	}

	newShares, tablePref := extractNewSharesAndPreferred(body, doc.IsPreferred)
	doc.NewShares = newShares
	if tablePref {
		doc.IsPreferred = true
	}

	doc.IssuePrice = extractIssuePrice(body, doc.IsPreferred)

	for _, loc := range reRecordDateAnchor.FindAllStringIndex(body, -1) {
		win := sliceRunes(body[loc[1]:], 60)
		if m := reRecordDateTail.FindStringSubmatch(win); len(m) == 4 {
			if recDt := parseStrictYMD(m[1], m[2], m[3]); !recDt.IsZero() {
				doc.RecordDate = recDt
				doc.ExRightsDate = ComputeKRXExRightsDate(recDt)
				break
			}
		}
	}

	doc.AllotRatioTicks = extractAllotRatioTicks(body, doc.IsPreferred)

	if m := reDiscount.FindStringSubmatch(body); len(m) == 2 {
		if ticks, err := fixed.ParseDecimal(truncateDecimal8(m[1])); err == nil {
			if bps, err := fixed.MulDivFloor(ticks, 100, fixed.Scale); err == nil {
				doc.DiscountBps = fixed.NewBps(bps)
			}
		}
	}
	return doc
}

func splitRightsAmendmentSections(plainText string) (string, string) {
	norm := strings.ReplaceAll(strings.ReplaceAll(plainText, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(norm, "\n")
	scanLimit := len(lines)
	if scanLimit > 80 {
		scanLimit = 80
	}

	hdrIdx := -1
	for i := 0; i < scanLimit; i++ {
		if reRightsAmendBefore.MatchString(lines[i]) && reRightsAmendAfter.MatchString(lines[i]) {
			hdrIdx = i
			break
		}
	}

	if hdrIdx >= 0 {
		hdrLine := lines[hdrIdx]
		isPipe := strings.Contains(hdrLine, "|")
		beforeCol := -1
		afterCol := -1
		afterSecond := true
		if isPipe {
			cells := splitRightsPipeRow(hdrLine)
			for idx, c := range cells {
				if beforeCol < 0 && reRightsAmendBefore.MatchString(c) && !reRightsAmendAfter.MatchString(c) {
					beforeCol = idx
				}
				if afterCol < 0 && reRightsAmendAfter.MatchString(c) {
					afterCol = idx
				}
			}
			if beforeCol < 0 || afterCol < 0 {
				return plainText, ""
			}
			afterSecond = beforeCol < afterCol
		} else {
			lb := reRightsAmendBefore.FindStringIndex(hdrLine)
			la := reRightsAmendAfter.FindStringIndex(hdrLine)
			if lb == nil || la == nil {
				return plainText, ""
			}
			afterSecond = lb[0] < la[0]
		}

		var afterRows []string
		for k := 0; k < hdrIdx; k++ {
			t := strings.TrimSpace(lines[k])
			if t != "" && !reRightsAmendBefore.MatchString(t) {
				afterRows = append(afterRows, t)
			}
		}

		seenKeys := make(map[string]bool)
		lastItemNum := 0
		sawDataRow := false
		inReason := false
		bodyStartIdx := -1

		for i := hdrIdx + 1; i < len(lines); i++ {
			trimmed := strings.TrimSpace(lines[i])
			if trimmed == "" || isRightsPipeSeparatorRow(trimmed) {
				continue
			}
			if event.IsAmendmentReasonHeading(trimmed) {
				inReason = true
				continue
			}
			isBodyMarker := reRightsBracketHdr.MatchString(trimmed) ||
				(!strings.Contains(trimmed, "|") && reRightsRomanHdr.MatchString(trimmed)) ||
				(!strings.Contains(trimmed, "|") && reRightsStandalone.MatchString(trimmed))
			if inReason {
				if isBodyMarker || reRightsBodyItem1.MatchString(trimmed) ||
					(strings.Contains(trimmed, "|") && isRightsMainPipeHeader(splitRightsPipeRow(trimmed))) {
					bodyStartIdx = i
					break
				}
				continue
			}
			if isBodyMarker {
				bodyStartIdx = i
				break
			}

			if isPipe {
				if !strings.Contains(trimmed, "|") {
					bodyStartIdx = i
					break
				}
				cells := splitRightsPipeRow(trimmed)
				if isRightsMainPipeHeader(cells) || len(cells) <= afterCol {
					bodyStartIdx = i
					break
				}
				if n := extractRightsItemNum(cells[0]); n > 0 {
					if lastItemNum > 0 && n < lastItemNum {
						bodyStartIdx = i
						break
					}
					lastItemNum = n
				}
				var labelParts []string
				for cIdx := 0; cIdx < beforeCol && cIdx < len(cells); cIdx++ {
					if strings.TrimSpace(cells[cIdx]) != "" {
						labelParts = append(labelParts, strings.TrimSpace(cells[cIdx]))
					}
				}
				afterVal := strings.TrimSpace(cells[afterCol])
				if len(labelParts) > 0 {
					afterRows = append(afterRows, strings.Join(labelParts, " ")+" : "+afterVal)
				} else {
					afterRows = append(afterRows, afterVal)
				}
				sawDataRow = true
				continue
			}

			if sawDataRow && reRightsBodyItem1.MatchString(trimmed) {
				bodyStartIdx = i
				break
			}
			if n := extractRightsItemNum(trimmed); n > 0 {
				if lastItemNum > 0 && n < lastItemNum {
					bodyStartIdx = i
					break
				}
				lastItemNum = n
			}
			key := canonicalRightsFieldKey(trimmed)
			if key != "" && seenKeys[key] {
				bodyStartIdx = i
				break
			}
			projected, ok := projectRightsSpaceComparisonRow(trimmed, afterSecond)
			if !ok {
				if next := event.NextAmendmentValueLine(lines, i); next >= 0 {
					if folded, foldedOK := projectRightsSpaceComparisonRow(trimmed+" "+strings.TrimSpace(lines[next]), afterSecond); foldedOK {
						projected, ok = folded, true
						i = next
					}
				}
			}
			if !ok {
				if key != "" && !strings.Contains(trimmed, ":") {
					seenKeys[key] = true
					sawDataRow = true
					continue
				}
				if sawDataRow && strings.Contains(trimmed, ":") {
					bodyStartIdx = i
					break
				}
				afterRows = append(afterRows, trimmed)
				continue
			}
			if key != "" {
				seenKeys[key] = true
			}
			afterRows = append(afterRows, projected)
			sawDataRow = true
		}

		afterJoined := strings.Join(afterRows, "\n")
		if bodyStartIdx >= 0 && bodyStartIdx < len(lines) {
			mainBody := strings.TrimSpace(strings.Join(lines[bodyStartIdx:], "\n"))
			if mainBody != "" {
				return mainBody, afterJoined
			}
		}
		return afterJoined, ""
	}

	vertBeforeIdx := -1
	vertAfterIdx := -1
	for i := 0; i < scanLimit; i++ {
		t := strings.TrimSpace(lines[i])
		if vertBeforeIdx < 0 && reRightsVertBefore.MatchString(t) {
			vertBeforeIdx = i
		} else if vertBeforeIdx >= 0 && vertAfterIdx < 0 && reRightsVertAfter.MatchString(t) {
			vertAfterIdx = i
			break
		}
	}
	if vertBeforeIdx >= 0 && vertAfterIdx > vertBeforeIdx {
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
				rest := strings.TrimSpace(reRightsVertAfter.ReplaceAllString(t, ""))
				if rest != "" {
					filtered = append(filtered, rest)
				}
				continue
			}
			if !inBefore {
				filtered = append(filtered, raw)
			}
		}
		return strings.Join(filtered, "\n"), ""
	}

	return plainText, ""
}

func isRightsMainPipeHeader(cells []string) bool {
	hasConf := false
	hasPlan := false
	hasCom := false
	hasOth := false
	for _, c := range cells {
		if reConfirmedPriceHeader.MatchString(c) {
			hasConf = true
		}
		if rePlannedPriceHeader.MatchString(c) {
			hasPlan = true
		}
		if reCommonClass.MatchString(c) {
			hasCom = true
		}
		if reOtherClass.MatchString(c) {
			hasOth = true
		}
	}
	return (hasConf && hasPlan) || (hasCom && hasOth)
}

func canonicalRightsFieldKey(line string) string {
	m := reRightsCmpRowLabel.FindString(line)
	if m == "" {
		return ""
	}
	suffix := ""
	if reCommonClass.MatchString(m) {
		suffix = ":common"
	} else if reOtherClass.MatchString(m) {
		suffix = ":other"
	}
	switch {
	case reNewSharesHeader.MatchString(m):
		return "new_shares" + suffix
	case reMethodHeader.MatchString(m):
		return "method" + suffix
	case reConfirmedPriceHeader.MatchString(m):
		return "confirmed_price" + suffix
	case rePlannedPriceHeader.MatchString(m):
		return "planned_price" + suffix
	case reGenericPriceHeader.MatchString(m):
		return "generic_price" + suffix
	case reRecordDateAnchor.MatchString(m):
		return "record_date" + suffix
	case reAllotRatioAnchor.MatchString(m):
		return "allot_ratio" + suffix
	case strings.Contains(m, "할인율"):
		return "discount" + suffix
	default:
		return ""
	}
}

func projectRightsSpaceComparisonRow(trimmed string, afterSecond bool) (string, bool) {
	if parts := reRightsTabOrSpace.Split(trimmed, -1); len(parts) >= 3 {
		label := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[2])
		if !afterSecond {
			val = strings.TrimSpace(parts[1])
		}
		return label + " : " + val, true
	}

	loc := reRightsCmpRowLabel.FindStringIndex(trimmed)
	if loc == nil || loc[0] != 0 {
		return "", false
	}
	label := strings.TrimSpace(trimmed[:loc[1]])
	rawRest := strings.TrimSpace(trimmed[loc[1]:])
	if strings.HasPrefix(rawRest, ":") {
		return "", false
	}
	rest := strings.TrimLeft(rawRest, "| \t")
	if rest == "" {
		return "", false
	}

	if reRecordDateAnchor.MatchString(label) {
		if dates := reRightsSingleYMD.FindAllString(rest, -1); len(dates) == 2 {
			chosen := dates[1]
			if !afterSecond {
				chosen = dates[0]
			}
			return label + " : " + chosen, true
		}
	}

	for _, pref := range []string{"기명식 보통주식", "보통주식", "보통주", "기타주식", "종류주식", "우선주식"} {
		if strings.HasPrefix(rest, pref) {
			second := strings.Index(rest[len(pref):], pref)
			if second >= 0 {
				splitAt := len(pref) + second
				c1 := strings.TrimSpace(rest[:splitAt])
				c2 := strings.TrimSpace(rest[splitAt:])
				if afterSecond {
					return label + " : " + c2, true
				}
				return label + " : " + c1, true
			}
		}
	}

	cleanedRest := reFootnoteTag.ReplaceAllString(rest, " ")
	toks := reRightsCmpValueTok.FindAllString(cleanedRest, -1)
	if len(toks) >= 2 {
		chosen := strings.TrimSpace(toks[len(toks)-1])
		if !afterSecond {
			chosen = strings.TrimSpace(toks[0])
		}
		return label + " : " + chosen, true
	}

	if reMethodHeader.MatchString(label) {
		methods := findAllMethodSpans(rest)
		if len(methods) >= 2 {
			chosen := methods[len(methods)-1]
			if !afterSecond {
				chosen = methods[0]
			}
			return label + " : " + chosen, true
		}
	}

	return "", false
}

func findAllMethodSpans(s string) []string {
	type span struct {
		pos int
		txt string
	}
	var spans []span
	for _, re := range []*regexp.Regexp{reMethodShareholder, reMethodThirdParty, reMethodGeneralPublic} {
		for _, loc := range re.FindAllStringIndex(s, -1) {
			spans = append(spans, span{pos: loc[0], txt: s[loc[0]:loc[1]]})
		}
	}
	for i := 0; i < len(spans); i++ {
		for j := i + 1; j < len(spans); j++ {
			if spans[j].pos < spans[i].pos {
				spans[i], spans[j] = spans[j], spans[i]
			}
		}
	}
	out := make([]string, 0, len(spans))
	lastEnd := -1
	for _, sp := range spans {
		if sp.pos < lastEnd {
			continue
		}
		out = append(out, sp.txt)
		lastEnd = sp.pos + len(sp.txt)
	}
	return out
}

func extractRightsItemNum(s string) int {
	m := reRightsItemNum.FindStringSubmatch(s)
	if len(m) != 2 {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

func splitRightsPipeRow(line string) []string {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") {
		trimmed = trimmed[1 : len(trimmed)-1]
	}
	raw := strings.Split(trimmed, "|")
	cells := make([]string, len(raw))
	for i, c := range raw {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

func isRightsPipeSeparatorRow(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || !strings.Contains(trimmed, "-") {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if ch != '-' && ch != '|' && ch != ':' && ch != ' ' && ch != '\t' {
			return false
		}
	}
	return true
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

func extractNewSharesAndPreferred(txt string, wantPreferred bool) (fixed.Qty, bool) {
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
			if wantPreferred && oVal > 0 {
				q, _ := fixed.QtyFromInt(oVal)
				return q, true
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

		if wantPreferred && otherVal > 0 {
			q, _ := fixed.QtyFromInt(otherVal)
			return q, true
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
	sideConf, sidePlan := extractSideBySideIssuePrice(txt, allowPreferredFallback)
	if !sideConf.IsZero() {
		return sideConf
	}
	if px := extractPriceForHeader(txt, reConfirmedPriceHeader, reConfirmedPriceStop, allowPreferredFallback); !px.IsZero() {
		return px
	}
	for _, tier := range []*regexp.Regexp{reSecondPriceHeader, reFirstPriceHeader} {
		if px := extractPriceForHeader(txt, tier, reTieredPriceStop, allowPreferredFallback); !px.IsZero() {
			return px
		}
	}
	if !sidePlan.IsZero() {
		return sidePlan
	}
	if px := extractPriceForHeader(txt, rePlannedPriceHeader, rePlannedPriceStop, allowPreferredFallback); !px.IsZero() {
		return px
	}
	return extractPriceForHeader(txt, reGenericPriceHeader, rePlannedPriceStop, allowPreferredFallback)
}

func parseRightsPriceCell(cell string) fixed.Price {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(cell, " "))
	if cleaned == "" || cleaned == "-" || cleaned == "0" || cleaned == "0원" {
		return fixed.Price{}
	}
	m := rePriceCellTok.FindStringSubmatchIndex(cleaned)
	if len(m) < 4 {
		return fixed.Price{}
	}
	tok := cleaned[m[2]:m[3]]
	if tok == "-" {
		return fixed.Price{}
	}
	hasWon := strings.HasSuffix(strings.TrimSpace(cleaned[m[0]:m[1]]), "원")
	if !hasWon && isDisallowedBarePriceSuffix(cleaned[m[1]:]) {
		return fixed.Price{}
	}
	v, err := parseCommaInt(tok)
	if err != nil || v <= 0 {
		return fixed.Price{}
	}
	px, err := fixed.PriceFromInt(v)
	if err != nil {
		return fixed.Price{}
	}
	return px
}

func isSideBySidePriceHeaderLine(line string) bool {
	lc := reConfirmedPriceHeader.FindStringIndex(line)
	lp := rePlannedPriceHeader.FindStringIndex(line)
	if lc == nil || lp == nil {
		return false
	}
	midStart := lc[1]
	midEnd := lp[0]
	if lp[0] < lc[0] {
		midStart = lp[1]
		midEnd = lc[0]
	}
	if midEnd < midStart {
		return false
	}
	between := reFootnoteTag.ReplaceAllString(line[midStart:midEnd], " ")
	for i := 0; i < len(between); i++ {
		if between[i] >= '0' && between[i] <= '9' {
			return false
		}
	}
	return true
}

func wsPriceColumnRanks(hdr string, confLoc, planLoc []int) [2]int {
	targets := [2][]int{confLoc, planLoc}
	var ranks [2]int
	skipped := reWsSkippedPriceColHdr.FindAllStringIndex(hdr, -1)
	for i, t := range targets {
		for _, sk := range skipped {
			if sk[0] < t[0] {
				ranks[i]++
			}
		}
		if targets[1-i][0] < t[0] {
			ranks[i]++
		}
	}
	return ranks
}

func extractSideBySideIssuePrice(txt string, allowPreferredFallback bool) (fixed.Price, fixed.Price) {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(txt, "\r\n", "\n"), "\r", "\n"), "\n")
	for i := 0; i+1 < len(lines); i++ {
		hdr := strings.TrimSpace(lines[i])
		if !isSideBySidePriceHeaderLine(hdr) {
			continue
		}
		if strings.Contains(hdr, "|") {
			hdrCells := splitRightsPipeRow(hdr)
			confCol := -1
			planCol := -1
			for idx, c := range hdrCells {
				if confCol < 0 && reConfirmedPriceHeader.MatchString(c) {
					confCol = idx
				} else if planCol < 0 && rePlannedPriceHeader.MatchString(c) {
					planCol = idx
				}
			}
			if confCol < 0 || planCol < 0 {
				continue
			}

			var commonCells, otherCells, fallbackCells []string
			for j := i + 1; j < len(lines) && j <= i+6; j++ {
				rowStr := strings.TrimSpace(lines[j])
				if rowStr == "" || isRightsPipeSeparatorRow(rowStr) {
					continue
				}
				if !strings.Contains(rowStr, "|") {
					break
				}
				cells := splitRightsPipeRow(rowStr)
				if reCommonClass.MatchString(cells[0]) && commonCells == nil {
					commonCells = cells
				} else if reOtherClass.MatchString(cells[0]) && otherCells == nil {
					otherCells = cells
				} else if !reCommonClass.MatchString(cells[0]) && !reOtherClass.MatchString(cells[0]) && fallbackCells == nil {
					fallbackCells = cells
				}
			}

			var confPx, planPx fixed.Price
			readRow := func(cells []string) (fixed.Price, fixed.Price) {
				var cPx, pPx fixed.Price
				if cells == nil {
					return cPx, pPx
				}
				if confCol < len(cells) {
					cPx = parseRightsPriceCell(cells[confCol])
				}
				if planCol < len(cells) {
					pPx = parseRightsPriceCell(cells[planCol])
				}
				return cPx, pPx
			}

			if allowPreferredFallback {
				confPx, planPx = readRow(otherCells)
				if confPx.IsZero() && planPx.IsZero() {
					confPx, planPx = readRow(commonCells)
				}
			} else {
				confPx, planPx = readRow(commonCells)
			}
			if confPx.IsZero() && planPx.IsZero() {
				confPx, planPx = readRow(fallbackCells)
			}
			if !confPx.IsZero() || !planPx.IsZero() {
				return confPx, planPx
			}
			continue
		}

		lc := reConfirmedPriceHeader.FindStringIndex(hdr)
		lp := rePlannedPriceHeader.FindStringIndex(hdr)

		var commonLine, otherLine, fallbackLine string
		for j := i + 1; j < len(lines) && j <= i+6; j++ {
			rowStr := strings.TrimSpace(lines[j])
			if rowStr == "" {
				if commonLine != "" || otherLine != "" || fallbackLine != "" {
					break
				}
				continue
			}
			if reRecordDateAnchor.MatchString(rowStr) || reAllotRatioAnchor.MatchString(rowStr) {
				break
			}
			if reCommonClass.MatchString(rowStr) && commonLine == "" {
				commonLine = rowStr
			} else if reOtherClass.MatchString(rowStr) && otherLine == "" {
				otherLine = rowStr
			} else if !reCommonClass.MatchString(rowStr) && !reOtherClass.MatchString(rowStr) && fallbackLine == "" {
				fallbackLine = rowStr
			}
		}

		parseLine := func(line string) (fixed.Price, fixed.Price) {
			if line == "" {
				return fixed.Price{}, fixed.Price{}
			}
			stripped := reLeadingPriceClass.ReplaceAllString(line, "")
			stripped = reFootnoteTag.ReplaceAllString(stripped, " ")
			toks := rePriceCellTok.FindAllString(stripped, -1)
			if len(toks) < 2 {
				return fixed.Price{}, fixed.Price{}
			}
			ranks := wsPriceColumnRanks(hdr, lc, lp)
			if ranks[0] >= len(toks) || ranks[1] >= len(toks) {
				return fixed.Price{}, fixed.Price{}
			}
			return parseRightsPriceCell(toks[ranks[0]]), parseRightsPriceCell(toks[ranks[1]])
		}

		var confPx, planPx fixed.Price
		if allowPreferredFallback {
			confPx, planPx = parseLine(otherLine)
			if confPx.IsZero() && planPx.IsZero() {
				confPx, planPx = parseLine(commonLine)
			}
		} else {
			confPx, planPx = parseLine(commonLine)
		}
		if confPx.IsZero() && planPx.IsZero() {
			confPx, planPx = parseLine(fallbackLine)
		}
		if !confPx.IsZero() || !planPx.IsZero() {
			return confPx, planPx
		}
	}
	return fixed.Price{}, fixed.Price{}
}

func extractPriceForHeader(txt string, headerRe, stopRe *regexp.Regexp, allowPreferredFallback bool) fixed.Price {
	for _, loc := range headerRe.FindAllStringIndex(txt, -1) {
		lineStart := strings.LastIndexByte(txt[:loc[0]], '\n') + 1
		lineEnd := len(txt)
		if nl := strings.IndexByte(txt[loc[1]:], '\n'); nl >= 0 {
			lineEnd = loc[1] + nl
		}
		if isSideBySidePriceHeaderLine(txt[lineStart:lineEnd]) {
			continue
		}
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

func parseRatioCellTicks(raw string) int64 {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(raw, " "))
	cleaned = strings.TrimSuffix(strings.TrimSpace(cleaned), "주")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" || cleaned == "-" {
		return 0
	}
	if dot := strings.IndexByte(cleaned, '.'); dot >= 4 {
		return 0
	}
	ticks, err := fixed.ParseDecimal(truncateDecimal8(cleaned))
	if err != nil || ticks <= 0 {
		return 0
	}
	return ticks
}

func extractAllotRatioTicks(txt string, allowPreferredFallback bool) int64 {
	for _, loc := range reAllotRatioAnchor.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 240)
		if stop := reAllotRatioStop.FindStringIndex(win); stop != nil {
			win = win[:stop[0]]
		}

		winLines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(win, "\r\n", "\n"), "\r", "\n"), "\n")
		for i := 0; i+1 < len(winLines); i++ {
			hdr := strings.TrimSpace(winLines[i])
			if hdr == "" {
				continue
			}
			if strings.Contains(hdr, "|") && (reCommonClass.MatchString(hdr) || reOtherClass.MatchString(hdr)) {
				hdrCells := splitRightsPipeRow(hdr)
				comCol := -1
				othCol := -1
				for idx, c := range hdrCells {
					if comCol < 0 && reCommonClass.MatchString(c) {
						comCol = idx
					} else if othCol < 0 && reOtherClass.MatchString(c) {
						othCol = idx
					}
				}
				for j := i + 1; j < len(winLines) && j <= i+4; j++ {
					rowStr := strings.TrimSpace(winLines[j])
					if rowStr == "" || isRightsPipeSeparatorRow(rowStr) {
						continue
					}
					if !strings.Contains(rowStr, "|") {
						break
					}
					cells := splitRightsPipeRow(rowStr)
					var comTicks, othTicks int64
					if comCol >= 0 && comCol < len(cells) {
						comTicks = parseRatioCellTicks(cells[comCol])
					}
					if othCol >= 0 && othCol < len(cells) {
						othTicks = parseRatioCellTicks(cells[othCol])
					}
					if allowPreferredFallback && othTicks > 0 {
						return othTicks
					}
					if comTicks > 0 {
						return comTicks
					}
					if allowPreferredFallback && comTicks == 0 && othTicks > 0 {
						return othTicks
					}
				}
			}

			lc := reCommonClass.FindStringIndex(hdr)
			lo := reOtherClass.FindStringIndex(hdr)
			if lc != nil && lo != nil && !strings.Contains(hdr, "|") {
				commonFirst := lc[0] < lo[0]
				for j := i + 1; j < len(winLines) && j <= i+3; j++ {
					rowStr := strings.TrimSpace(winLines[j])
					if rowStr == "" {
						continue
					}
					stripped := reAllotRowLabelStrip.ReplaceAllString(rowStr, "")
					stripped = reFootnoteTag.ReplaceAllString(stripped, " ")
					matches := reAllotCellTok.FindAllStringSubmatch(stripped, -1)
					if len(matches) >= 2 {
						cRaw, oRaw := matches[0][1], matches[1][1]
						if !commonFirst {
							cRaw, oRaw = matches[1][1], matches[0][1]
						}
						comTicks := parseRatioCellTicks(cRaw)
						othTicks := parseRatioCellTicks(oRaw)
						if allowPreferredFallback && othTicks > 0 {
							return othTicks
						}
						if comTicks > 0 {
							return comTicks
						}
					}
					break
				}
			}
		}

		if allowPreferredFallback {
			if om := reAllotRowOther.FindStringSubmatch(win); len(om) == 2 {
				if ticks := parseRatioCellTicks(om[1]); ticks > 0 {
					return ticks
				}
			}
		}
		if cm := reAllotRowCommon.FindStringSubmatch(win); len(cm) == 2 {
			if ticks := parseRatioCellTicks(cm[1]); ticks > 0 {
				return ticks
			}
		}
		if allowPreferredFallback {
			if om := reAllotRowOther.FindStringSubmatch(win); len(om) == 2 {
				if ticks := parseRatioCellTicks(om[1]); ticks > 0 {
					return ticks
				}
			}
		}

		if m := reAllotInline.FindStringSubmatch(win); len(m) == 2 {
			if ticks := parseRatioCellTicks(m[1]); ticks > 0 {
				return ticks
			}
		}
	}
	return 0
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

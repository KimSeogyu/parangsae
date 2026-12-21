package tender

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

type ConditionKind string

const (
	ConditionUnconditionalFull    ConditionKind = "UNCONDITIONAL_FULL"
	ConditionConditionalMinCancel ConditionKind = "CONDITIONAL_MIN_CANCEL"
	ConditionPartialProRata       ConditionKind = "PARTIAL_PRORATA"
	ConditionUnknown              ConditionKind = "UNKNOWN"
)

type OfferDoc struct {
	RceptNo      string
	RceptDate    timeline.Date
	StockCode    string
	CorpName     string
	ReportName   string
	IsCash       bool
	IsShareSwap  bool
	IsPreferred  bool
	OfferPrice   fixed.Price
	TargetShares fixed.Qty
	TargetPctBps fixed.Bps
	Condition    ConditionKind
	StartDate    timeline.Date
	EndDate      timeline.Date
	SettleDate   timeline.Date
	IsAmendment  bool
}

type ResultDoc struct {
	RceptNo        string
	RceptDate      timeline.Date
	StockCode      string
	CorpName       string
	ReportName     string
	OfferPrice     fixed.Price
	TargetShares   fixed.Qty
	TenderedShares fixed.Qty
	BoughtShares   fixed.Qty
	WasCancelled   bool
	IsAmendment    bool
}

const ymdCapturePat = `(20[0-9]{2})\s*(?:년|\.|/|-)\s*([0-9]{1,2})\s*(?:월|\.|/|-)\s*([0-9]{1,2})\s*(?:일|\.)?`

var (
	reOfferPriceAnchor    = regexp.MustCompile(`(?:공\s*개\s*매\s*수\s*가\s*격|1\s*주\s*당\s*매\s*수\s*가\s*격|매\s*수\s*가\s*격)`)
	reOfferPriceTableTail = regexp.MustCompile(`^(?:[\s:|/·•]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|1\s*주\s*당|주\s*당|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|대\s*상\s*주\s*식|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\)|금)*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)
	reOfferPriceSkipTail  = regexp.MustCompile(`^\s*(?:산\s*정|결\s*정|에\s*관\s*한)`)
	reOfferPriceWon       = regexp.MustCompile(`([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{2,12})\s*원`)
	reFootnoteOrPerShare  = regexp.MustCompile(`\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|1\s*주\s*당`)

	reTargetQtyAnchor   = regexp.MustCompile(`(?:공\s*개\s*매\s*수\s*예\s*정\s*수\s*량|매\s*수\s*예\s*정\s*수\s*량|예\s*정\s*수\s*량|예\s*정\s*주\s*식\s*수)`)
	reTenderedQtyAnchor = regexp.MustCompile(`(?:총\s*응\s*모\s*주\s*식\s*수|응\s*모\s*주\s*식\s*수|총\s*응\s*모\s*수\s*량|응\s*모\s*수\s*량|총\s*청\s*약\s*주\s*식\s*수|청\s*약\s*주\s*식\s*수|총\s*청\s*약\s*수\s*량|청\s*약\s*수\s*량)`)
	reBoughtQtyAnchor   = regexp.MustCompile(`(?:실\s*제\s*매\s*수\s*주\s*식\s*수|매\s*수\s*한\s*주\s*식\s*수|매\s*수\s*주\s*식\s*수|매\s*수\s*수\s*량|취\s*득\s*주\s*식\s*수|취\s*득\s*수\s*량)`)
	reShareTableTail    = regexp.MustCompile(`^(?:[\s:|/·•]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*단\s*위\s*[:\s]\s*주\s*\)|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|합\s*계|총\s*계)*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(\s*주)?`)
	reShareProse        = regexp.MustCompile(`([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주`)
	reFootnoteTag       = regexp.MustCompile(`\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]`)
	reResultThreeNums   = regexp.MustCompile(`([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?\s+([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?\s+([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)

	reTargetPct         = regexp.MustCompile(`발\s*행\s*주\s*식\s*총\s*수\s*(?:의|대\s*비)\s*(?:\(\s*주\s*[0-9]*\s*\)\s*)?([0-9]+(?:\.[0-9]+)?)\s*%`)
	rePeriodAnchor      = regexp.MustCompile(`(?:공\s*개\s*매\s*수\s*기\s*간|매\s*수\s*기\s*간)`)
	reAnchoredDateRange = regexp.MustCompile(`^(?:[^0-9]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,40}?` + ymdCapturePat + `(?:\s*\([^)]{0,24}\)|\s*(?:오전|오후)?\s*[0-9]{1,2}\s*시(?:\s*[0-9]{1,2}\s*분)?|\s*[0-9]{1,2}:[0-9]{2})*\s*(?:[-~∼～]|부터\s*[-~∼～]?|(?:[-~∼～]\s*)?종\s*료\s*일\s*[:|]?)\s*` + ymdCapturePat)
	reSettleAnchor      = regexp.MustCompile(`(?:결\s*제\s*예\s*정\s*일|결\s*제\s*일)`)
	reSettleDateTail    = regexp.MustCompile(`^(?:[^0-9]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,24}?` + ymdCapturePat)

	rePriceOrSwapHeading   = regexp.MustCompile(`(?:공\s*개\s*)?매\s*수\s*가\s*격\s*또\s*는\s*교\s*환\s*비\s*율`)
	rePayCellAnchor        = regexp.MustCompile(`(?:지\s*급\s*방\s*법|결\s*제\s*수\s*단)`)
	reTenderProceedsAnchor = regexp.MustCompile(`공\s*개\s*매\s*수\s*대\s*금`)
	reTenderCondAnchor     = regexp.MustCompile(`공\s*개\s*매\s*수\s*조\s*건`)
	reSwapRatioAnchor      = regexp.MustCompile(`교\s*환\s*비\s*율`)
	reSwapRatioSkipTail    = regexp.MustCompile(`^\s*(?:의\s*)?산\s*정`)

	rePrefKeyword     = regexp.MustCompile(`우\s*선\s*주(?:식)?|종\s*류\s*주\s*식`)
	reCommonPosShares = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*([1-9][0-9,]*)\s*주?`)
	rePrefPosShares   = regexp.MustCompile(`(?:우\s*선\s*주(?:식)?|종\s*류\s*주\s*식)(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*([1-9][0-9,]*)\s*주?`)
	reZeroShares      = regexp.MustCompile(`(?:^|[^0-9,])0\s*주|^[\s:|()주원]*0(?:$|[\s|,;)])`)
	reDashCell        = regexp.MustCompile(`^[\s:|()주원]*-(?:$|[\s|,;)])|(?:^|[\s:|)])-(?:$|[\s|,;)])`)
	reIssuedTotalHdr  = regexp.MustCompile(`발\s*행\s*주\s*식\s*총\s*수\s*[:(]`)
)

type Parser struct{}

func (Parser) Family() event.Family { return event.FamilyTender }

func (Parser) Matches(reportName string) bool {
	if strings.Contains(reportName, "[첨부정정]") {
		return false
	}
	return strings.Contains(reportName, "공개매수신고서") ||
		strings.Contains(reportName, "공개매수정정신고서") ||
		strings.Contains(reportName, "공개매수결과보고서") ||
		strings.Contains(reportName, "공개매수철회신고서")
}

func (Parser) Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error) {
	supersedes := extractParentRceptNo(plainText, rceptNo)
	if isResultOrWithdrawalReport(reportName) {
		doc, err := ParseResultDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText)
		if err != nil {
			return event.ParsedDisclosure{}, err
		}
		return event.ParsedDisclosure{
			Family:     event.FamilyTender,
			RceptNo:    rceptNo,
			Supersedes: supersedes,
			StockCode:  stockCode,
			ReportName: reportName,
			EventDate:  doc.RceptDate,
			Detail:     doc,
		}, nil
	}
	doc, err := ParseOfferDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyTender,
		RceptNo:    rceptNo,
		Supersedes: supersedes,
		StockCode:  stockCode,
		ReportName: reportName,
		EventDate:  doc.RceptDate,
		Detail:     doc,
	}, nil
}

func ParseOfferDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (OfferDoc, error) {
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return OfferDoc{}, err
	}
	doc := OfferDoc{
		RceptNo:     rceptNo,
		RceptDate:   dt,
		StockCode:   stockCode,
		CorpName:    corpName,
		ReportName:  reportName,
		IsAmendment: isTenderAmendment(reportName),
		Condition:   ConditionUnknown,
	}
	doc.IsCash, doc.IsShareSwap = detectSettlementMedium(plainText)
	doc.IsPreferred = detectIsPreferred(reportName, stockCode, plainText)
	doc.OfferPrice = extractOfferPrice(plainText)
	doc.TargetShares = extractShareMetric(plainText, reTargetQtyAnchor, []string{"최소", "최소 "}, false)

	if m := reTargetPct.FindStringSubmatch(plainText); len(m) == 2 {
		if ticks, err := fixed.ParseDecimal(truncateDecimal8(m[1])); err == nil {
			if bps, err := fixed.MulDivFloor(ticks, 100, fixed.Scale); err == nil {
				doc.TargetPctBps = fixed.NewBps(bps)
			}
		}
	}
	doc.StartDate, doc.EndDate = extractTenderPeriod(plainText)
	doc.SettleDate = extractSettleDate(plainText)
	doc.Condition = classifyCondition(plainText)
	return doc, nil
}

func ParseResultDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (ResultDoc, error) {
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return ResultDoc{}, err
	}
	tQty, tendQty, bQty, multiCol := extractMultiColResultQtys(plainText)
	if !multiCol {
		tQty = extractShareMetric(plainText, reTargetQtyAnchor, []string{"최소", "최소 "}, false)
		tendQty = extractShareMetric(plainText, reTenderedQtyAnchor, nil, true)
		bQty = extractShareMetric(plainText, reBoughtQtyAnchor, []string{"최소", "최소 ", "예정", "예정 ", "목표", "목표 "}, true)
	}
	doc := ResultDoc{
		RceptNo:        rceptNo,
		RceptDate:      dt,
		StockCode:      stockCode,
		CorpName:       corpName,
		ReportName:     reportName,
		OfferPrice:     extractOfferPrice(plainText),
		TargetShares:   tQty,
		TenderedShares: tendQty,
		BoughtShares:   bQty,
		IsAmendment:    isTenderAmendment(reportName),
	}
	doc.WasCancelled = detectWasCancelled(reportName, plainText, doc.BoughtShares)
	return doc, nil
}

func isTenderAmendment(reportName string) bool {
	return strings.Contains(reportName, "기재정정") ||
		strings.Contains(reportName, "첨부정정") ||
		strings.Contains(reportName, "정정신고서")
}

var (
	explicitCashCues = []string{
		"현금 지급",
		"현금지급",
		"현금으로 지급",
		"현금매수",
	}
	globalShareSwapCues = []string{
		"유상증자 신주",
		"신주를 발행하여",
		"주식으로 교부",
		"현물출자 공개매수",
	}
	shareIssuanceWindowCues = []string{
		"신주 발행",
		"신주발행",
		"신주를 발행",
		"유상증자 신주",
		"주식으로 교부",
	}
	allAnchoredShareSwapCues = []string{
		"현물출자",
		"신주 발행",
		"신주발행",
		"신주를 발행",
		"유상증자 신주",
		"주식으로 교부",
		"주식교환",
	}
)

func isNegatedSwapCueAfter(after string) bool {
	trimmed := strings.TrimLeft(after, " \t:|")
	for _, neg := range []string{"하지 아니", "하지 않", "해당사항 없음", "해당사항없음", "해당 없음", "해당없음", "없음", "미발행"} {
		if strings.HasPrefix(trimmed, neg) {
			return true
		}
	}
	if strings.HasPrefix(trimmed, "-") {
		rest := trimmed[1:]
		if rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\n' || rest[0] == '\r' || rest[0] == ',' || rest[0] == ';' || rest[0] == ')' || rest[0] == '|' {
			return true
		}
	}
	return false
}

func containsUnnegatedCue(s string, cues []string) bool {
	for _, cue := range cues {
		search := s
		for {
			idx := strings.Index(search, cue)
			if idx < 0 {
				break
			}
			after := search[idx+len(cue):]
			if !isNegatedSwapCueAfter(after) {
				return true
			}
			search = after
		}
	}
	return false
}

func hasNonFractionalCashCue(s string, cues []string) bool {
	for _, cue := range cues {
		offset := 0
		for {
			idx := strings.Index(s[offset:], cue)
			if idx < 0 {
				break
			}
			pos := offset + idx
			start := pos - 48
			if start < 0 {
				start = 0
			}
			if !strings.Contains(s[start:pos], "단수주") {
				return true
			}
			offset = pos + len(cue)
		}
	}
	return false
}

func detectSettlementMedium(plainText string) (isCash, isShareSwap bool) {
	cleaned := rePriceOrSwapHeading.ReplaceAllString(plainText, " ")

	hasExplicitCash := hasNonFractionalCashCue(cleaned, explicitCashCues)
	if !hasExplicitCash {
		for _, loc := range rePayCellAnchor.FindAllStringIndex(cleaned, -1) {
			win := sliceRunes(cleaned[loc[1]:], 80)
			if strings.Contains(win, "현금") && !strings.Contains(win, "단수주") {
				hasExplicitCash = true
				break
			}
		}
	}

	hasShareIssuance := containsUnnegatedCue(cleaned, globalShareSwapCues)
	hasAnchoredSwap := hasShareIssuance

	for _, loc := range rePayCellAnchor.FindAllStringIndex(cleaned, -1) {
		win := sliceRunes(cleaned[loc[1]:], 140)
		if containsUnnegatedCue(win, shareIssuanceWindowCues) || containsUnnegatedCue(win, []string{"현물출자"}) {
			hasAnchoredSwap = true
			hasShareIssuance = true
		} else if containsUnnegatedCue(win, allAnchoredShareSwapCues) {
			hasAnchoredSwap = true
		}
	}
	for _, loc := range reTenderProceedsAnchor.FindAllStringIndex(cleaned, -1) {
		win := sliceRunes(cleaned[loc[1]:], 140)
		if containsUnnegatedCue(win, shareIssuanceWindowCues) {
			hasAnchoredSwap = true
			hasShareIssuance = true
		} else if containsUnnegatedCue(win, allAnchoredShareSwapCues) {
			hasAnchoredSwap = true
		}
	}
	for _, loc := range reSwapRatioAnchor.FindAllStringIndex(cleaned, -1) {
		tail := cleaned[loc[1]:]
		if reSwapRatioSkipTail.MatchString(tail) {
			continue
		}
		win := sliceRunes(tail, 140)
		if containsUnnegatedCue(win, shareIssuanceWindowCues) || containsUnnegatedCue(win, []string{"현물출자"}) {
			hasAnchoredSwap = true
			hasShareIssuance = true
		} else if containsUnnegatedCue(win, allAnchoredShareSwapCues) {
			hasAnchoredSwap = true
		}
	}
	for _, loc := range reTenderCondAnchor.FindAllStringIndex(cleaned, -1) {
		win := sliceRunes(cleaned[loc[1]:], 220)
		if containsUnnegatedCue(win, shareIssuanceWindowCues) {
			hasAnchoredSwap = true
			hasShareIssuance = true
		} else if containsUnnegatedCue(win, allAnchoredShareSwapCues) {
			hasAnchoredSwap = true
		}
	}

	cashOnlyOverride := hasExplicitCash && !hasShareIssuance
	if hasAnchoredSwap && !cashOnlyOverride {
		return false, true
	}
	if hasExplicitCash || strings.Contains(cleaned, "현금") || strings.Contains(cleaned, "원") {
		return true, false
	}
	return false, false
}

func isResultOrWithdrawalReport(reportName string) bool {
	return strings.Contains(reportName, "공개매수결과보고서") ||
		strings.Contains(reportName, "공개매수철회신고서")
}

func splitClauses(txt string) []string {
	replacer := strings.NewReplacer(
		"\r\n", "\n",
		"\r", "\n",
		";", "\n",
		"다.", "다\n",
		"함.", "함\n",
		"음.", "음\n",
		"임.", "임\n",
		". ", "\n",
		".\t", "\n",
	)
	raw := strings.Split(replacer.Replace(txt), "\n")
	out := make([]string, 0, len(raw))
	for _, c := range raw {
		c = strings.TrimSpace(c)
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

func isStatutoryWithdrawalClause(clause string) bool {
	return strings.Contains(clause, "응모의 취소") ||
		strings.Contains(clause, "응모를 취소") ||
		strings.Contains(clause, "청약의 취소") ||
		strings.Contains(clause, "청약을 취소") ||
		strings.Contains(clause, "철회권") ||
		strings.Contains(clause, "언제든지 취소할 수")
}

func classifyCondition(txt string) ConditionKind {
	clauses := splitClauses(txt)
	hasCancelCond := false
	hasProRata := false
	hasStrictUncond := false
	hasBuyAllPhrase := false

	for _, c := range clauses {
		if isStatutoryWithdrawalClause(c) {
			continue
		}
		if strings.Contains(c, "미달") || strings.Contains(c, "최소매수") {
			evenIfUnderBuyAll := strings.Contains(c, "미달하는 경우에도") &&
				strings.Contains(c, "전부") &&
				strings.Contains(c, "매수")
			hasWithdrawCall := (strings.Contains(c, "공개매수를 철회") && !strings.Contains(c, "공개매수를 철회하지")) ||
				(strings.Contains(c, "공개매수를 취소") && !strings.Contains(c, "공개매수를 취소하지"))
			hasRefusal := strings.Contains(c, "매수하지 아니") ||
				strings.Contains(c, "매수하지 않") ||
				strings.Contains(c, "일체 매수하지") ||
				hasWithdrawCall ||
				strings.Contains(c, "불성립")
			if hasRefusal && !evenIfUnderBuyAll {
				hasCancelCond = true
			}
		}

		proRataMatch := strings.Contains(c, "안분비례") ||
			strings.Contains(c, "안분배정") ||
			strings.Contains(c, "안분 배정") ||
			strings.Contains(c, "비례배분") ||
			strings.Contains(c, "비례 배분") ||
			strings.Contains(c, "안분하여 매수") ||
			strings.Contains(c, "비례하여 매수")
		proRataNegated := strings.Contains(c, "안분배정하지") ||
			strings.Contains(c, "안분 배정하지") ||
			strings.Contains(c, "안분배정을 하지") ||
			strings.Contains(c, "안분비례하지") ||
			strings.Contains(c, "안분 비례하지") ||
			strings.Contains(c, "비례배분하지") ||
			strings.Contains(c, "비례 배분하지") ||
			strings.Contains(c, "초과하는 경우에도 응모주식수 전부를 매수") ||
			strings.Contains(c, "초과하는 경우에도 응모한 주식의 전부를 매수") ||
			strings.Contains(c, "초과하는 경우에도 응모주식 전부를 매수") ||
			strings.Contains(c, "초과하는 경우에도 응모주식의 전부를 매수") ||
			strings.Contains(c, "초과하는 경우에도 전부를 매수")
		if proRataMatch && !proRataNegated {
			hasProRata = true
		}

		if !strings.Contains(c, "매수하지") {
			if strings.Contains(c, "제한 없이 전부 매수") ||
				strings.Contains(c, "제한없이 전부 매수") ||
				strings.Contains(c, "초과 여부와 관계없이 전부") ||
				strings.Contains(c, "초과여부와 관계없이 전부") {
				hasStrictUncond = true
			}
			if strings.Contains(c, "응모주식수 전부를 매수") ||
				strings.Contains(c, "응모한 주식 전부를 매수") ||
				strings.Contains(c, "응모한 주식의 전부를 매수") ||
				strings.Contains(c, "응모주식 전부를 매수") ||
				strings.Contains(c, "응모주식의 전부를 매수") ||
				strings.Contains(c, "응모주식을 전부 매수") ||
				strings.Contains(c, "전량 매수") ||
				(strings.Contains(c, "응모율에 관계없이") && strings.Contains(c, "전부를 매수")) ||
				(strings.Contains(c, "미달") && strings.Contains(c, "전부 매수")) {
				hasBuyAllPhrase = true
			}
		}
	}

	hasUncondAll := hasStrictUncond || (hasBuyAllPhrase && !hasCancelCond && !hasProRata)
	switch {
	case hasCancelCond:
		return ConditionConditionalMinCancel
	case hasProRata:
		return ConditionPartialProRata
	case hasUncondAll:
		return ConditionUnconditionalFull
	default:
		return ConditionUnknown
	}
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

func hasPositiveClassShares(txt string, re *regexp.Regexp) bool {
	for _, loc := range re.FindAllStringSubmatchIndex(txt, -1) {
		if len(loc) < 4 {
			continue
		}
		tail := txt[loc[1]:]
		if strings.HasPrefix(tail, "당") {
			continue
		}
		trimmedTail := strings.TrimLeft(tail, " \t")
		if strings.HasPrefix(trimmedTail, "원") {
			continue
		}
		if v, err := parseCommaInt(txt[loc[2]:loc[3]]); err == nil && v > 0 {
			return true
		}
	}
	return false
}

func isNegatedOrEmptyWindow(after string) bool {
	if strings.Contains(after, "해당사항 없음") ||
		strings.Contains(after, "해당사항없음") ||
		strings.Contains(after, "해당 없음") ||
		strings.Contains(after, "해당없음") ||
		strings.Contains(after, "없음") ||
		strings.Contains(after, "미발행") {
		return true
	}
	if reZeroShares.MatchString(after) {
		return true
	}
	return reDashCell.MatchString(after)
}

func isCapitalStructureClause(clause string, firstPrefStart int) bool {
	loc := reIssuedTotalHdr.FindStringIndex(clause)
	return loc != nil && loc[0] < firstPrefStart
}

func detectIsPreferred(reportName, stockCode, plainText string) bool {
	if strings.Contains(reportName, "우선주") || strings.Contains(reportName, "종류주") {
		return true
	}
	if isPreferredKRXCode(stockCode) {
		return true
	}
	if !strings.Contains(plainText, "우선주") && !strings.Contains(plainText, "종류주식") {
		return false
	}

	commonHasPositive := false
	prefHasPositive := false
	sawNegatedPref := false
	sawUnnegatedPref := false

	for _, clause := range splitClauses(plainText) {
		locs := rePrefKeyword.FindAllStringIndex(clause, -1)
		if len(locs) > 0 && isCapitalStructureClause(clause, locs[0][0]) {
			continue
		}
		if hasPositiveClassShares(clause, reCommonPosShares) {
			commonHasPositive = true
		}
		if len(locs) == 0 {
			continue
		}
		hasCommonOnClause := strings.Contains(clause, "보통주")
		clauseHasPrefPos := hasPositiveClassShares(clause, rePrefPosShares)
		if clauseHasPrefPos {
			prefHasPositive = true
		}
		for _, loc := range locs {
			after := sliceRunes(clause[loc[1]:], 40)
			if isNegatedOrEmptyWindow(after) {
				sawNegatedPref = true
				continue
			}
			if hasCommonOnClause && !clauseHasPrefPos {
				continue
			}
			sawUnnegatedPref = true
		}
	}

	if commonHasPositive && sawNegatedPref && !prefHasPositive {
		return false
	}
	return sawUnnegatedPref
}

func extractOfferPrice(txt string) fixed.Price {
	locs := reOfferPriceAnchor.FindAllStringIndex(txt, -1)
	for _, loc := range locs {
		tail := txt[loc[1]:]
		if reOfferPriceSkipTail.MatchString(tail) {
			continue
		}
		m := reOfferPriceTableTail.FindStringSubmatchIndex(tail)
		if len(m) < 6 {
			continue
		}
		numStr := tail[m[2]:m[3]]
		if numStr == "-" {
			continue
		}
		hasWon := m[4] >= 0 && m[5] > m[4]
		after := tail[m[1]:]
		if !hasWon && isDisallowedBarePriceSuffix(after) {
			continue
		}
		if v, err := parseCommaInt(numStr); err == nil && v > 0 {
			if px, err := fixed.PriceFromInt(v); err == nil {
				return px
			}
		}
	}

	for _, loc := range locs {
		tail := txt[loc[1]:]
		if reOfferPriceSkipTail.MatchString(tail) {
			continue
		}
		win := sliceRunes(tail, 120)
		if idx := strings.Index(win, "액면"); idx >= 0 {
			win = win[:idx]
		}
		cleaned := reFootnoteOrPerShare.ReplaceAllString(win, " ")
		if m := reOfferPriceWon.FindStringSubmatch(cleaned); len(m) == 2 {
			if v, err := parseCommaInt(m[1]); err == nil && v > 0 {
				if px, err := fixed.PriceFromInt(v); err == nil {
					return px
				}
			}
		}
	}
	return fixed.Price{}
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

func hasForbiddenPrefix(txt string, start int, prefixes []string) bool {
	if len(prefixes) == 0 || start <= 0 {
		return false
	}
	before := txt[:start]
	for _, p := range prefixes {
		if strings.HasSuffix(before, p) {
			return true
		}
	}
	return false
}

func extractShareMetric(txt string, anchorRe *regexp.Regexp, forbidPrefix []string, strictForbid bool) fixed.Qty {
	locs := anchorRe.FindAllStringIndex(txt, -1)
	passes := 1
	if len(forbidPrefix) > 0 && !strictForbid {
		passes = 2
	}
	for pass := 0; pass < passes; pass++ {
		for _, loc := range locs {
			if pass == 0 && hasForbiddenPrefix(txt, loc[0], forbidPrefix) {
				continue
			}
			tail := txt[loc[1]:]
			if m := reShareTableTail.FindStringSubmatchIndex(tail); len(m) >= 6 {
				numStr := tail[m[2]:m[3]]
				if numStr == "-" {
					continue
				}
				hadJu := m[4] >= 0 && m[5] > m[4]
				after := tail[m[1]:]
				if isDisallowedBareQtySuffix(after, hadJu) {
					continue
				}
				if v, err := parseCommaInt(numStr); err == nil && v >= 0 {
					if q, err := fixed.QtyFromInt(v); err == nil && v > 0 {
						return q
					}
					if v == 0 {
						return fixed.Qty{}
					}
				}
			}
		}
		for _, loc := range locs {
			if pass == 0 && hasForbiddenPrefix(txt, loc[0], forbidPrefix) {
				continue
			}
			win := sliceRunes(txt[loc[1]:], 80)
			if nl := strings.IndexByte(win, '\n'); nl >= 0 {
				win = win[:nl]
			}
			cleaned := reFootnoteTag.ReplaceAllString(win, " ")
			if m := reShareProse.FindStringSubmatchIndex(cleaned); len(m) >= 4 {
				if strings.HasPrefix(cleaned[m[1]:], "당") {
					continue
				}
				if v, err := parseCommaInt(cleaned[m[2]:m[3]]); err == nil && v > 0 {
					if q, err := fixed.QtyFromInt(v); err == nil {
						return q
					}
				}
			}
		}
	}
	return fixed.Qty{}
}

func extractMultiColResultQtys(txt string) (fixed.Qty, fixed.Qty, fixed.Qty, bool) {
	lines := strings.Split(strings.ReplaceAll(txt, "\r\n", "\n"), "\n")
	for i := 0; i+1 < len(lines); i++ {
		hdr := lines[i]
		lt := reTargetQtyAnchor.FindStringIndex(hdr)
		le := reTenderedQtyAnchor.FindStringIndex(hdr)
		lb := reBoughtQtyAnchor.FindStringIndex(hdr)
		if lt != nil && le != nil && lb != nil && lt[0] < le[0] && le[0] < lb[0] {
			if m := reResultThreeNums.FindStringSubmatch(lines[i+1]); len(m) == 4 {
				var q1, q2, q3 fixed.Qty
				if v1, err := parseCommaInt(m[1]); err == nil && v1 > 0 {
					q1, _ = fixed.QtyFromInt(v1)
				}
				if v2, err := parseCommaInt(m[2]); err == nil && v2 > 0 {
					q2, _ = fixed.QtyFromInt(v2)
				}
				if v3, err := parseCommaInt(m[3]); err == nil && v3 > 0 {
					q3, _ = fixed.QtyFromInt(v3)
				}
				return q1, q2, q3, true
			}
		}
	}
	return fixed.Qty{}, fixed.Qty{}, fixed.Qty{}, false
}

func extractTenderPeriod(txt string) (timeline.Date, timeline.Date) {
	for _, loc := range rePeriodAnchor.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 160)
		if sloc := reSettleAnchor.FindStringIndex(win); sloc != nil {
			win = win[:sloc[0]]
		}
		m := reAnchoredDateRange.FindStringSubmatch(win)
		if len(m) != 7 {
			continue
		}
		start := parseStrictYMD(m[1], m[2], m[3])
		end := parseStrictYMD(m[4], m[5], m[6])
		if start.IsZero() || end.IsZero() || end.Before(start) {
			continue
		}
		return start, end
	}
	return timeline.Date{}, timeline.Date{}
}

func extractSettleDate(txt string) timeline.Date {
	for _, loc := range reSettleAnchor.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 60)
		m := reSettleDateTail.FindStringSubmatch(win)
		if len(m) != 4 {
			continue
		}
		if dt := parseStrictYMD(m[1], m[2], m[3]); !dt.IsZero() {
			return dt
		}
	}
	return timeline.Date{}
}

func detectWasCancelled(reportName, plainText string, boughtShares fixed.Qty) bool {
	if strings.Contains(reportName, "철회") || strings.Contains(reportName, "취소") {
		return true
	}
	for _, c := range splitClauses(plainText) {
		if isStatutoryWithdrawalClause(c) {
			continue
		}
		if (strings.Contains(c, "공개매수를 철회") && !strings.Contains(c, "공개매수를 철회하지")) ||
			strings.Contains(c, "공개매수의 철회") ||
			strings.Contains(c, "공개매수 철회") ||
			(strings.Contains(c, "공개매수를 취소") && !strings.Contains(c, "공개매수를 취소하지")) {
			return true
		}
		if boughtShares.IsZero() &&
			(strings.Contains(c, "불성립") ||
				strings.Contains(c, "전부 매수하지 아니") ||
				strings.Contains(c, "매수하지 않기로") ||
				strings.Contains(c, "미달하여 매수하지")) {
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

func DiscountBps(offerPrice, marketPrice fixed.Price) (fixed.Bps, error) {
	if marketPrice.IsZero() {
		return fixed.Bps{}, fmt.Errorf("tender: zero market price")
	}
	diff, err := fixed.CheckedSub(offerPrice.Ticks(), marketPrice.Ticks())
	if err != nil {
		return fixed.Bps{}, err
	}
	bps, err := fixed.MulDivFloor(diff, fixed.BpsDenom, marketPrice.Ticks())
	if err != nil {
		return fixed.Bps{}, err
	}
	return fixed.NewBps(bps), nil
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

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
	reOfferPriceTableTail = regexp.MustCompile(`^(?:[ \t:/·•]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|1\s*주\s*당|주\s*당|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|대\s*상\s*주\s*식|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\)|금)*(?:[가-힣]+\s*\(\s*)?(?:\r?\n[ \t]*)?(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*\)?(\s*원)?`)
	reOfferPriceSkipTail  = regexp.MustCompile(`^\s*(?:산\s*정|결\s*정|에\s*관\s*한|의\s*산\s*정|또\s*는\s*교\s*환)`)
	reOfferPriceWon       = regexp.MustCompile(`([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{2,12})\s*\)?\s*원`)
	reOfferPriceWonParen  = regexp.MustCompile(`원\s*\(\s*(?:₩|\\|금\s*)?([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{2,12})\s*\)`)
	reFootnoteOrPerShare  = regexp.MustCompile(`\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|1\s*주\s*당`)

	reTargetQtyAnchor    = regexp.MustCompile(`(?:공\s*개\s*매\s*수\s*예\s*정\s*(?:수\s*량|주\s*식\s*수)|매\s*수\s*예\s*정\s*(?:수\s*량|주\s*식\s*수)|예\s*정\s*수\s*량|예\s*정\s*주\s*식\s*수)`)
	reTenderedQtyAnchor  = regexp.MustCompile(`(?:총\s*응\s*모\s*주\s*식\s*수|응\s*모\s*주\s*식\s*수|총\s*응\s*모\s*수\s*량|응\s*모\s*수\s*량|총\s*청\s*약\s*주\s*식\s*수|청\s*약\s*주\s*식\s*수|총\s*청\s*약\s*수\s*량|청\s*약\s*수\s*량)`)
	reBoughtQtyAnchor    = regexp.MustCompile(`(?:실\s*제\s*매\s*수\s*주\s*식\s*수|매\s*수\s*한\s*주\s*식\s*수|매\s*수\s*주\s*식\s*수|매\s*수\s*수\s*량|취\s*득\s*주\s*식\s*수|취\s*득\s*수\s*량)`)
	reShareTableSameLine = regexp.MustCompile(`^(?:[ \t:|/·•]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?주\s*\)|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|합\s*계|총\s*계)*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(\s*주)?`)
	reShareTableNextLine = regexp.MustCompile(`^(?:[ \t:/·•]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?주\s*\))*\r?\n(?:[ \t]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|합\s*계|총\s*계)*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(\s*주)?`)
	reShareProse         = regexp.MustCompile(`([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주`)
	reFootnoteTag        = regexp.MustCompile(`\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]`)
	reResultThreeCells   = regexp.MustCompile(`(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?\s+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?\s+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)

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

	reMinThresholdCue        = regexp.MustCompile(`(?:최\s*소\s*(?:매\s*수|예\s*정|응\s*모)|미\s*달|미\s*만)`)
	reNonPurchaseCue         = regexp.MustCompile(`(?:전\s*량\s*을\s*|전\s*부\s*를\s*|일\s*체\s*)?매\s*수\s*하\s*지\s*(?:아\s*니|않)`)
	reCancelOrWithdrawCue    = regexp.MustCompile(`(?:취\s*소|철\s*회|불\s*성\s*립)`)
	reNegatedWithdrawCancel  = regexp.MustCompile(`(?:철\s*회|취\s*소)\s*(?:하\s*지\s*(?:아\s*니|않)|없\s*이)`)
	reEvenIfUnderCue         = regexp.MustCompile(`(?:미\s*달|미\s*만)[^.\n]{0,24}?(?:경\s*우\s*에\s*도|하\s*더\s*라\s*도|일\s*지\s*라\s*도|여\s*부\s*와\s*관\s*계\s*없\s*이)`)
	reConditionalBuyAllGuard = regexp.MustCompile(`(?:이\s*상\s*(?:일|인)\s*경\s*우|이\s*상\s*이\s*면|이\s*상\s*응\s*모|충\s*족|조\s*건\s*(?:성\s*취|달\s*성))`)

	rePrefKeyword     = regexp.MustCompile(`우\s*선\s*주(?:식)?|종\s*류\s*주\s*식`)
	reCommonKeyword   = regexp.MustCompile(`보\s*통\s*주(?:식)?`)
	reCommonPosShares = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:[\s:|)]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*([1-9][0-9,]*)\s*주?`)
	rePrefPosShares   = regexp.MustCompile(`(?:우\s*선\s*주(?:식)?|종\s*류\s*주\s*식)(?:[\s:|)]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*([1-9][0-9,]*)\s*주?`)
	reZeroShares      = regexp.MustCompile(`(?:^|[^0-9,])0\s*주|^[\s:|()주원]*0(?:$|[\s|,;)])`)
	reDashCell        = regexp.MustCompile(`^[\s:|()주원]*-(?:$|[\s|,;)])|(?:^|[\s:|)])-(?:$|[\s|,;)])`)
	reIssuedTotalHdr  = regexp.MustCompile(`(?:발\s*행\s*주\s*식\s*총\s*수|자\s*본\s*금\s*및\s*주\s*식)\s*[:(]?`)

	reClassColHdr             = regexp.MustCompile(`(?:(?:주\s*식|증\s*권)[^|]{0,8}종\s*류|^구\s*분$|^종\s*류$)`)
	reTotalRowLabel           = regexp.MustCompile(`^(?:합\s*계|총\s*계|계)$`)
	reLeadingShareClassPrefix = regexp.MustCompile(`^(?:[\s:|·•-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|기\s*타\s*주(?:식)?|합\s*계|총\s*계)+`)
	reHangulParenNum          = regexp.MustCompile(`[가-힣]+\s*\(\s*([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{2,12})\s*\)`)
	rePlainCommaOrInt         = regexp.MustCompile(`([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})`)
	reWsOfferCellTok          = regexp.MustCompile(`(?:-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(?:\s*\)?\s*(?:원|주))?`)

	reAmendBefore          = regexp.MustCompile(`정\s*정\s*전`)
	reAmendAfter           = regexp.MustCompile(`정\s*정\s*후`)
	reAmendVertBefore      = regexp.MustCompile(`^[\s\-•·\[({\x{3010}]*정\s*정\s*전(?:[\])}\x{3011}\s:|]|$)`)
	reAmendVertAfter       = regexp.MustCompile(`^([\s\-•·\[({\x{3010}]*정\s*정\s*후[\])}\x{3011}\s:|]*)`)
	reRomanSectionHdr      = regexp.MustCompile(`^\s*(?:I|II|III|IV|V|Ⅰ|Ⅱ|Ⅲ|Ⅳ|Ⅴ)\s*[.\)]\s*\S`)
	reBracketSectionHdr    = regexp.MustCompile(`^\s*(?:【|\[\s*본\s*문\s*\])`)
	reStandaloneDocTitle   = regexp.MustCompile(`^\s*(?:공\s*개\s*매\s*수\s*(?:신\s*고\s*서|결\s*과\s*보\s*고\s*서|철\s*회\s*신\s*고\s*서))\s*$`)
	reNumberedBodyStart    = regexp.MustCompile(`^\s*1\s*[.\)]\s*(?:대\s*상\s*회\s*사|공\s*개\s*매\s*수)`)
	reLeadingItemNum       = regexp.MustCompile(`^\s*([0-9]{1,2})\s*[.\)]`)
	reTabOrMultiSpace      = regexp.MustCompile(`(?:\t+|\s{2,})`)
	reTenderCmpRowLabel    = regexp.MustCompile(`^(?:[0-9]{1,2}\s*[.\)]\s*|[가-하]\s*[.\)]\s*)?(?:공\s*개\s*매\s*수\s*대\s*금\s*의\s*지\s*급\s*방\s*법|공\s*개\s*매\s*수\s*가\s*격|1\s*주\s*당\s*매\s*수\s*가\s*격|매\s*수\s*가\s*격|공\s*개\s*매\s*수\s*예\s*정\s*(?:수\s*량|주\s*식\s*수)|매\s*수\s*예\s*정\s*(?:수\s*량|주\s*식\s*수)|예\s*정\s*수\s*량|예\s*정\s*주\s*식\s*수|총\s*응\s*모\s*주\s*식\s*수|응\s*모\s*주\s*식\s*수|총\s*응\s*모\s*수\s*량|응\s*모\s*수\s*량|총\s*청\s*약\s*주\s*식\s*수|청\s*약\s*주\s*식\s*수|실\s*제\s*매\s*수\s*주\s*식\s*수|매\s*수\s*한\s*주\s*식\s*수|매\s*수\s*주\s*식\s*수|매\s*수\s*수\s*량|취\s*득\s*주\s*식\s*수|취\s*득\s*수\s*량|공\s*개\s*매\s*수\s*기\s*간|매\s*수\s*기\s*간|결\s*제\s*예\s*정\s*일|결\s*제\s*일|지\s*급\s*방\s*법|결\s*제\s*수\s*단|공\s*개\s*매\s*수\s*조\s*건|매\s*수\s*조\s*건)(?:\s*\([^)]{0,20}\))*`)
	reSimpleDateRange      = regexp.MustCompile(ymdCapturePat + `(?:\s*\([^)]{0,24}\))?\s*(?:[-~∼～]|부터\s*[-~∼～]?)\s*` + ymdCapturePat + `(?:\s*까지)?`)
	reSimpleSingleYMD      = regexp.MustCompile(`(?:` + ymdCapturePat + `|미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-)`)
	reWsSkippedOfferColHdr = regexp.MustCompile(`액\s*면\s*(?:가\s*액|금\s*액|가)`)
	reWrapHeadingStart     = regexp.MustCompile(`^\s*(?:[0-9]{1,2}\s*[.\)]|[가-하]\s*[.\)]|\(\s*[0-9가-하]{1,2}\s*\)|[①-⑩]|[※•ㆍ·○●□■▶◆◇*-]|(?:I|II|III|IV|V|Ⅰ|Ⅱ|Ⅲ|Ⅳ|Ⅴ)\s*[.\)])`)
	reCmpValueTok          = regexp.MustCompile(`(?:미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]+(?:\.[0-9]+)?)\s*\)?\s*(?:원|주|%)?`)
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
	if isResultOrWithdrawalReport(reportName) {
		doc, err := ParseResultDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText)
		if err != nil {
			return event.ParsedDisclosure{}, err
		}
		return event.ParsedDisclosure{
			Family:     event.FamilyTender,
			RceptNo:    rceptNo,
			Supersedes: event.ExtractParentRceptNo(plainText, rceptNo),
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
	var supersedes string
	if doc.IsAmendment || event.IsAmendmentTitle(reportName) {
		supersedes = event.ExtractParentRceptNo(plainText, rceptNo)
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
	mainBody, fallbackAfter := splitTenderAmendmentSections(plainText)
	doc := parseOfferFields(rceptNo, dt, stockCode, corpName, reportName, mainBody)
	if fallbackAfter != "" {
		fb := parseOfferFields(rceptNo, dt, stockCode, corpName, reportName, fallbackAfter)
		if !doc.IsCash && !doc.IsShareSwap {
			doc.IsCash, doc.IsShareSwap = fb.IsCash, fb.IsShareSwap
		}
		if doc.OfferPrice.IsZero() {
			doc.OfferPrice = fb.OfferPrice
		}
		if doc.TargetShares.IsZero() {
			doc.TargetShares = fb.TargetShares
		}
		if doc.TargetPctBps.Int64() == 0 {
			doc.TargetPctBps = fb.TargetPctBps
		}
		if doc.StartDate.IsZero() || doc.EndDate.IsZero() {
			if !fb.StartDate.IsZero() && !fb.EndDate.IsZero() {
				doc.StartDate, doc.EndDate = fb.StartDate, fb.EndDate
			}
		}
		if doc.SettleDate.IsZero() {
			doc.SettleDate = fb.SettleDate
		}
		if doc.Condition == ConditionUnknown {
			doc.Condition = fb.Condition
		}
	}
	return doc, nil
}

func parseOfferFields(rceptNo string, dt timeline.Date, stockCode, corpName, reportName, body string) OfferDoc {
	doc := OfferDoc{
		RceptNo:     rceptNo,
		RceptDate:   dt,
		StockCode:   stockCode,
		CorpName:    corpName,
		ReportName:  reportName,
		IsAmendment: isTenderAmendment(reportName),
		Condition:   ConditionUnknown,
	}
	doc.IsCash, doc.IsShareSwap = detectSettlementMedium(body)
	doc.IsPreferred = detectIsPreferred(reportName, stockCode, body)

	tblPrice, tblQty, hasTblPrice, hasTblQty := extractMultiColOfferTable(body, doc.IsPreferred)
	if hasTblPrice && !tblPrice.IsZero() {
		doc.OfferPrice = tblPrice
	} else {
		doc.OfferPrice = extractOfferPriceForClass(body, doc.IsPreferred)
	}
	if hasTblQty && !tblQty.IsZero() {
		doc.TargetShares = tblQty
	} else {
		doc.TargetShares = extractTargetSharesForClass(body, doc.IsPreferred)
	}

	if m := reTargetPct.FindStringSubmatch(body); len(m) == 2 {
		if ticks, err := fixed.ParseDecimal(truncateDecimal8(m[1])); err == nil {
			if bps, err := fixed.MulDivFloor(ticks, 100, fixed.Scale); err == nil {
				doc.TargetPctBps = fixed.NewBps(bps)
			}
		}
	}
	doc.StartDate, doc.EndDate = extractTenderPeriod(body)
	doc.SettleDate = extractSettleDate(body)
	doc.Condition = classifyCondition(body)
	return doc
}

func ParseResultDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (ResultDoc, error) {
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return ResultDoc{}, err
	}
	mainBody, fallbackAfter := splitTenderAmendmentSections(plainText)
	doc, hasBoughtMain := parseResultFields(rceptNo, dt, stockCode, corpName, reportName, mainBody)
	if fallbackAfter != "" {
		fb, _ := parseResultFields(rceptNo, dt, stockCode, corpName, reportName, fallbackAfter)
		if doc.OfferPrice.IsZero() {
			doc.OfferPrice = fb.OfferPrice
		}
		if doc.TargetShares.IsZero() {
			doc.TargetShares = fb.TargetShares
		}
		if doc.TenderedShares.IsZero() {
			doc.TenderedShares = fb.TenderedShares
		}
		if doc.BoughtShares.IsZero() && !hasBoughtMain {
			doc.BoughtShares = fb.BoughtShares
		}
		doc.WasCancelled = detectWasCancelled(reportName, mainBody+"\n"+fallbackAfter, doc.TenderedShares, doc.BoughtShares)
	}
	return doc, nil
}

func parseResultFields(rceptNo string, dt timeline.Date, stockCode, corpName, reportName, body string) (ResultDoc, bool) {
	wantPref := isPreferredKRXCode(stockCode) || strings.Contains(reportName, "우선주") || strings.Contains(reportName, "종류주")
	tQty, tendQty, bQty, multiCol := extractMultiColResultQtys(body, wantPref)
	hasBought := multiCol
	if !multiCol {
		tQty, _ = extractShareMetricWithPresence(body, reTargetQtyAnchor, []string{"최소", "최소 "}, false)
		tendQty, _ = extractShareMetricWithPresence(body, reTenderedQtyAnchor, nil, true)
		bQty, hasBought = extractShareMetricWithPresence(body, reBoughtQtyAnchor, []string{"최소", "최소 ", "예정", "예정 ", "목표", "목표 "}, true)
	}
	offerPx := extractOfferPriceForClass(body, wantPref)
	if tblPx, _, hasTblPx, _ := extractMultiColOfferTable(body, wantPref); hasTblPx && !tblPx.IsZero() {
		offerPx = tblPx
	}
	doc := ResultDoc{
		RceptNo:        rceptNo,
		RceptDate:      dt,
		StockCode:      stockCode,
		CorpName:       corpName,
		ReportName:     reportName,
		OfferPrice:     offerPx,
		TargetShares:   tQty,
		TenderedShares: tendQty,
		BoughtShares:   bQty,
		IsAmendment:    isTenderAmendment(reportName),
	}
	doc.WasCancelled = detectWasCancelled(reportName, body, doc.TenderedShares, doc.BoughtShares)
	return doc, hasBought
}

func splitTenderAmendmentSections(plainText string) (string, string) {
	norm := strings.ReplaceAll(strings.ReplaceAll(plainText, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(norm, "\n")
	scanLimit := len(lines)
	if scanLimit > 80 {
		scanLimit = 80
	}

	hdrIdx := -1
	for i := 0; i < scanLimit; i++ {
		if reAmendBefore.MatchString(lines[i]) && reAmendAfter.MatchString(lines[i]) {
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
			cells := splitPipeRow(hdrLine)
			for idx, c := range cells {
				if beforeCol < 0 && reAmendBefore.MatchString(c) && !reAmendAfter.MatchString(c) {
					beforeCol = idx
				}
				if afterCol < 0 && reAmendAfter.MatchString(c) {
					afterCol = idx
				}
			}
			if beforeCol < 0 || afterCol < 0 {
				return plainText, ""
			}
			afterSecond = beforeCol < afterCol
		} else {
			lb := reAmendBefore.FindStringIndex(hdrLine)
			la := reAmendAfter.FindStringIndex(hdrLine)
			if lb == nil || la == nil {
				return plainText, ""
			}
			afterSecond = lb[0] < la[0]
		}

		var afterRows []string
		for k := 0; k < hdrIdx; k++ {
			t := strings.TrimSpace(lines[k])
			if t != "" && !reAmendBefore.MatchString(t) {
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
			if trimmed == "" || isPipeSeparatorRow(trimmed) {
				continue
			}
			if event.IsAmendmentReasonHeading(trimmed) {
				inReason = true
				continue
			}
			isBodyMarker := reBracketSectionHdr.MatchString(trimmed) ||
				(!strings.Contains(trimmed, "|") && reRomanSectionHdr.MatchString(trimmed)) ||
				(!strings.Contains(trimmed, "|") && reStandaloneDocTitle.MatchString(trimmed))
			if inReason {
				if isBodyMarker || reNumberedBodyStart.MatchString(trimmed) ||
					(strings.Contains(trimmed, "|") && isTenderMainPipeHeader(splitPipeRow(trimmed))) {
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
				cells := splitPipeRow(trimmed)
				if isTenderMainPipeHeader(cells) || len(cells) <= afterCol {
					bodyStartIdx = i
					break
				}
				if n := extractLeadingItemNum(cells[0]); n > 0 {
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

			if sawDataRow && reNumberedBodyStart.MatchString(trimmed) {
				bodyStartIdx = i
				break
			}
			if n := extractLeadingItemNum(trimmed); n > 0 {
				if lastItemNum > 0 && n < lastItemNum {
					bodyStartIdx = i
					break
				}
				lastItemNum = n
			}
			key := canonicalTenderFieldKey(trimmed)
			if key != "" && seenKeys[key] {
				bodyStartIdx = i
				break
			}
			projected, ok := projectSpaceComparisonRow(trimmed, reTenderCmpRowLabel, afterSecond)
			if !ok {
				if next := event.NextAmendmentValueLine(lines, i); next >= 0 {
					if folded, foldedOK := projectSpaceComparisonRow(trimmed+" "+strings.TrimSpace(lines[next]), reTenderCmpRowLabel, afterSecond); foldedOK {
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
		if vertBeforeIdx < 0 && reAmendVertBefore.MatchString(t) {
			vertBeforeIdx = i
		} else if vertBeforeIdx >= 0 && vertAfterIdx < 0 && reAmendVertAfter.MatchString(t) {
			vertAfterIdx = i
			break
		}
	}
	if vertBeforeIdx >= 0 && vertAfterIdx > vertBeforeIdx {
		var filtered []string
		inBefore := false
		for i, raw := range lines {
			t := strings.TrimSpace(raw)
			if i >= vertBeforeIdx && reAmendVertBefore.MatchString(t) {
				inBefore = true
				continue
			}
			if inBefore && reAmendVertAfter.MatchString(t) {
				inBefore = false
				rest := strings.TrimSpace(reAmendVertAfter.ReplaceAllString(t, ""))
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

func canonicalTenderFieldKey(line string) string {
	m := reTenderCmpRowLabel.FindString(line)
	if m == "" {
		return ""
	}
	suffix := ""
	if reCommonKeyword.MatchString(m) {
		suffix = ":common"
	} else if rePrefKeyword.MatchString(m) || strings.Contains(m, "기타주") {
		suffix = ":other"
	}
	switch {
	case reOfferPriceAnchor.MatchString(m):
		return "price" + suffix
	case reTargetQtyAnchor.MatchString(m):
		return "target_qty" + suffix
	case reTenderedQtyAnchor.MatchString(m):
		return "tendered_qty" + suffix
	case reBoughtQtyAnchor.MatchString(m):
		return "bought_qty" + suffix
	case rePeriodAnchor.MatchString(m):
		return "period" + suffix
	case reSettleAnchor.MatchString(m):
		return "settle" + suffix
	case rePayCellAnchor.MatchString(m):
		return "pay" + suffix
	case reTenderCondAnchor.MatchString(m):
		return "cond" + suffix
	default:
		return ""
	}
}

func isTenderMainPipeHeader(cells []string) bool {
	if len(cells) < 2 {
		return false
	}
	hasClass := reClassColHdr.MatchString(strings.TrimSpace(cells[0]))
	hasPrice := false
	hasTarget := false
	hasTendered := false
	hasBought := false
	hasPay := false
	for _, c := range cells {
		if reOfferPriceAnchor.MatchString(c) {
			hasPrice = true
		}
		if reTargetQtyAnchor.MatchString(c) {
			hasTarget = true
		}
		if reTenderedQtyAnchor.MatchString(c) {
			hasTendered = true
		}
		if !reTargetQtyAnchor.MatchString(c) && reBoughtQtyAnchor.MatchString(c) {
			hasBought = true
		}
		if rePayCellAnchor.MatchString(c) {
			hasPay = true
		}
	}
	return (hasPrice && hasTarget) ||
		(hasTendered && hasBought) ||
		(hasClass && (hasPrice || hasTarget || hasPay))
}

func projectSpaceComparisonRow(trimmed string, labelRe *regexp.Regexp, afterSecond bool) (string, bool) {
	if parts := reTabOrMultiSpace.Split(trimmed, -1); len(parts) >= 3 {
		label := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[2])
		if !afterSecond {
			val = strings.TrimSpace(parts[1])
		}
		return label + " : " + val, true
	}

	loc := labelRe.FindStringIndex(trimmed)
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

	if ranges := reSimpleDateRange.FindAllString(rest, -1); len(ranges) >= 2 {
		chosen := ranges[len(ranges)-1]
		if !afterSecond {
			chosen = ranges[0]
		}
		return label + " : " + chosen, true
	}

	if reSettleAnchor.MatchString(label) {
		if dates := reSimpleSingleYMD.FindAllString(rest, -1); len(dates) == 2 && !strings.Contains(rest, "~") && !strings.Contains(rest, "∼") && !strings.Contains(rest, "～") {
			chosen := dates[1]
			if !afterSecond {
				chosen = dates[0]
			}
			return label + " : " + chosen, true
		}
	}

	for _, pref := range []string{"기명식 보통주식", "보통주식", "보통주", "기명식 우선주식", "우선주식", "종류주식", "기타주식", "1주당 금", "1주당"} {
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
	toks := reCmpValueTok.FindAllString(cleanedRest, -1)
	if len(toks) >= 2 {
		chosen := strings.TrimSpace(toks[len(toks)-1])
		if !afterSecond {
			chosen = strings.TrimSpace(toks[0])
		}
		return label + " : " + chosen, true
	}

	if first, second, ok := event.SplitTwoClauseCells(rest); ok {
		chosen := second
		if !afterSecond {
			chosen = first
		}
		return label + " : " + chosen, true
	}

	return "", false
}

func extractLeadingItemNum(s string) int {
	m := reLeadingItemNum.FindStringSubmatch(s)
	if len(m) != 2 {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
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
	settlementSwapCues = []string{
		"주식교환",
		"주식의 교환",
		"현물출자",
		"신주 발행",
		"신주발행",
		"신주를 발행",
		"유상증자 신주",
		"주식으로 교부",
		"주식을 교부",
		"신주 교부",
		"신주를 교부",
	}
	conditionSwapCues = []string{
		"주식교환",
		"주식의 교환",
		"현물출자",
		"신주 발행",
		"신주발행",
		"신주를 발행",
		"유상증자 신주",
		"주식으로 교부",
		"주식을 교부",
		"신주 교부",
		"자기주식 교부",
		"자기주식을 교부",
	}
)

var documentDeliveryNouns = []string{"설명서", "확인서", "영수증", "통지서", "신고서"}

func containsAnySubstring(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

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

var treasurySwapVerbCues = []string{"교부", "지급", "대체", "이전", "교환", "현물", "배정"}

func hasSettlementTreasuryOrDeliverySwap(win string) bool {
	search := win
	for {
		idx := strings.Index(search, "자기주식")
		if idx < 0 {
			break
		}
		after := search[idx+len("자기주식"):]
		trimmedAfter := strings.TrimLeft(after, " \t의을를으로로")
		nearAfter := sliceRunes(trimmedAfter, 16)
		hasSwapVerb := containsAnySubstring(nearAfter, treasurySwapVerbCues)
		isSelfAcquire := strings.HasPrefix(trimmedAfter, "취득") ||
			strings.HasPrefix(trimmedAfter, "소각") ||
			strings.HasPrefix(trimmedAfter, "공개매수") ||
			strings.HasPrefix(trimmedAfter, "매수")
		if hasSwapVerb && !isSelfAcquire && !isNegatedSwapCueAfter(after) {
			return true
		}
		search = after
	}

	offset := 0
	for {
		idx := strings.Index(win[offset:], "교부")
		if idx < 0 {
			break
		}
		pos := offset + idx
		after := win[pos+len("교부"):]
		beforeRunes := []rune(win[:pos])
		start := len(beforeRunes) - 8
		if start < 0 {
			start = 0
		}
		beforeSnippet := string(beforeRunes[start:])
		isCashDelivery := strings.Contains(beforeSnippet, "현금") || strings.Contains(beforeSnippet, "금전")
		isDocumentDelivery := containsAnySubstring(beforeSnippet, documentDeliveryNouns)
		hasShareContext := containsAnySubstring(beforeSnippet, []string{"주식", "주권", "신주", "보통주", "우선주"})
		if !isCashDelivery && !isDocumentDelivery && hasShareContext && !isNegatedSwapCueAfter(after) {
			return true
		}
		offset = pos + len("교부")
	}
	return false
}

func isFractionalCashAt(runes []rune, startRune, endRune int) bool {
	parenDepth := 0
	bStart := startRune
	limitBack := startRune - 160
	if limitBack < 0 {
		limitBack = 0
	}
	insideParen := false
	lineBreakIdx := -1
	for i := startRune - 1; i >= limitBack; i-- {
		r := runes[i]
		if r == '\n' || r == '\r' || r == ';' {
			bStart = i + 1
			if r != ';' {
				lineBreakIdx = i
			}
			break
		}
		if r == ')' {
			parenDepth++
		} else if r == '(' {
			if parenDepth > 0 {
				parenDepth--
			} else {
				insideParen = true
				bStart = i
				break
			}
		}
		if r == '.' && i+1 < startRune && (runes[i+1] == ' ' || runes[i+1] == '\t') {
			bStart = i + 1
			break
		}
		bStart = i
	}

	fEnd := endRune
	limitFwd := endRune + 160
	if limitFwd > len(runes) {
		limitFwd = len(runes)
	}
	fwdDepth := 0
	var fwdBuf strings.Builder
	for i := endRune; i < limitFwd; i++ {
		r := runes[i]
		if r == '\n' || r == '\r' || r == ';' {
			break
		}
		if insideParen {
			if r == '(' {
				fwdDepth++
			} else if r == ')' {
				if fwdDepth == 0 {
					break
				}
				fwdDepth--
			}
			fwdBuf.WriteRune(r)
		} else {
			if r == '(' {
				fwdDepth++
				continue
			}
			if r == ')' {
				if fwdDepth > 0 {
					fwdDepth--
				}
				continue
			}
			if fwdDepth == 0 {
				if r == '.' && i+1 < limitFwd && (runes[i+1] == ' ' || runes[i+1] == '\t') {
					break
				}
				fwdBuf.WriteRune(r)
			}
		}
		fEnd = i + 1
	}
	_ = fEnd

	beforeClause := string(runes[bStart:startRune])
	if lineBreakIdx > 0 && len([]rune(strings.TrimSpace(beforeClause))) <= 6 {
		prevEnd := lineBreakIdx
		prevStart := prevEnd
		for prevStart > 0 && prevEnd-prevStart < 160 && runes[prevStart-1] != '\n' && runes[prevStart-1] != '\r' {
			prevStart--
		}
		beforeClause = string(runes[prevStart:prevEnd]) + " " + beforeClause
	}
	afterClause := fwdBuf.String()
	combined := beforeClause + afterClause
	return strings.Contains(combined, "단수주") ||
		strings.Contains(combined, "1주 미만") ||
		strings.Contains(combined, "1주미만") ||
		strings.Contains(combined, "단주")
}

func hasNonFractionalCashCue(s string, cues []string) bool {
	runes := []rune(s)
	for _, cue := range cues {
		cueRunes := []rune(cue)
		if len(cueRunes) == 0 {
			continue
		}
		for i := 0; i+len(cueRunes) <= len(runes); i++ {
			match := true
			for k := 0; k < len(cueRunes); k++ {
				if runes[i+k] != cueRunes[k] {
					match = false
					break
				}
			}
			if !match {
				continue
			}
			afterStr := string(runes[i+len(cueRunes):])
			if isNegatedSwapCueAfter(afterStr) {
				continue
			}
			if !isFractionalCashAt(runes, i, i+len(cueRunes)) {
				return true
			}
		}
	}
	return false
}

func hasAnchoredNonFractionalCash(cleaned string, anchorRe *regexp.Regexp, winRunes int) bool {
	fullRunes := []rune(cleaned)
	target := []rune("현금")
	for _, loc := range anchorRe.FindAllStringIndex(cleaned, -1) {
		prefixRunes := len([]rune(cleaned[:loc[1]]))
		endLimit := prefixRunes + winRunes
		if endLimit > len(fullRunes) {
			endLimit = len(fullRunes)
		}
		for i := prefixRunes; i+len(target) <= endLimit; i++ {
			if fullRunes[i] == target[0] && fullRunes[i+1] == target[1] {
				afterStr := string(fullRunes[i+len(target):])
				if isNegatedSwapCueAfter(afterStr) {
					continue
				}
				if !isFractionalCashAt(fullRunes, i, i+len(target)) {
					return true
				}
			}
		}
	}
	return false
}

func sliceSettlementFieldWindow(tail string, maxRunes int) string {
	win := sliceRunes(tail, maxRunes)
	lines := strings.Split(win, "\n")
	if len(lines) <= 1 {
		return win
	}
	var kept []string
	kept = append(kept, lines[0])
	for i := 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if reRomanSectionHdr.MatchString(trimmed) ||
			strings.Contains(trimmed, "공개매수 목적") ||
			strings.Contains(trimmed, "공개매수의 목적") ||
			strings.Contains(trimmed, "회사의 연혁") ||
			strings.Contains(trimmed, "장래계획") {
			break
		}
		kept = append(kept, lines[i])
	}
	return strings.Join(kept, "\n")
}

func detectSettlementMedium(plainText string) (isCash, isShareSwap bool) {
	cleaned := rePriceOrSwapHeading.ReplaceAllString(plainText, " ")

	hasExplicitCash := hasNonFractionalCashCue(cleaned, explicitCashCues)
	if !hasExplicitCash {
		hasExplicitCash = hasAnchoredNonFractionalCash(cleaned, rePayCellAnchor, 100) ||
			hasAnchoredNonFractionalCash(cleaned, reTenderProceedsAnchor, 100)
	}

	hasAnchoredSwap := containsUnnegatedCue(cleaned, globalShareSwapCues)

	for _, loc := range rePayCellAnchor.FindAllStringIndex(cleaned, -1) {
		win := sliceSettlementFieldWindow(cleaned[loc[1]:], 160)
		if containsUnnegatedCue(win, settlementSwapCues) || hasSettlementTreasuryOrDeliverySwap(win) {
			hasAnchoredSwap = true
		}
	}
	for _, loc := range reTenderProceedsAnchor.FindAllStringIndex(cleaned, -1) {
		win := sliceSettlementFieldWindow(cleaned[loc[1]:], 160)
		if containsUnnegatedCue(win, settlementSwapCues) || hasSettlementTreasuryOrDeliverySwap(win) {
			hasAnchoredSwap = true
		}
	}
	for _, loc := range reSwapRatioAnchor.FindAllStringIndex(cleaned, -1) {
		tail := cleaned[loc[1]:]
		if reSwapRatioSkipTail.MatchString(tail) {
			continue
		}
		win := sliceSettlementFieldWindow(tail, 140)
		if containsUnnegatedCue(win, settlementSwapCues) || hasSettlementTreasuryOrDeliverySwap(win) {
			hasAnchoredSwap = true
		}
	}
	for _, loc := range reTenderCondAnchor.FindAllStringIndex(cleaned, -1) {
		win := sliceSettlementFieldWindow(cleaned[loc[1]:], 220)
		if containsUnnegatedCue(win, conditionSwapCues) {
			hasAnchoredSwap = true
		}
	}

	if hasAnchoredSwap {
		return hasExplicitCash, true
	}
	if hasExplicitCash || hasNonFractionalCashCue(cleaned, []string{"현금"}) || strings.Contains(cleaned, "원") {
		return true, false
	}
	return false, false
}

func isResultOrWithdrawalReport(reportName string) bool {
	return strings.Contains(reportName, "공개매수결과보고서") ||
		strings.Contains(reportName, "공개매수철회신고서") ||
		strings.Contains(reportName, "결과") ||
		strings.Contains(reportName, "철회")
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
		strings.Contains(clause, "응모의 철회") ||
		strings.Contains(clause, "응모를 철회") ||
		strings.Contains(clause, "청약의 철회") ||
		strings.Contains(clause, "청약을 철회") ||
		strings.Contains(clause, "철회권") ||
		strings.Contains(clause, "언제든지 취소할 수") ||
		strings.Contains(clause, "언제든지 철회할 수")
}

func endsWithClauseTerminator(line string) bool {
	runes := []rune(line)
	switch runes[len(runes)-1] {
	case '.', '다', '함', '음', '임', ';', ':', '?', '!':
		return true
	}
	return false
}

func joinWrappedClauseLines(txt string) string {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(txt, "\r\n", "\n"), "\r", "\n"), "\n")
	out := make([]string, 0, len(lines))
	continues := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continues = false
			continue
		}
		if continues && !reWrapHeadingStart.MatchString(t) && !strings.Contains(t, "|") {
			out[len(out)-1] += " " + t
		} else {
			out = append(out, t)
		}
		continues = !endsWithClauseTerminator(t) && !strings.Contains(t, "|")
	}
	return strings.Join(out, "\n")
}

func classifyCondition(txt string) ConditionKind {
	clauses := splitClauses(joinWrappedClauseLines(txt))
	hasCancelCond := false
	hasProRata := false
	hasStrictUncond := false
	hasBuyAllPhrase := false

	for _, c := range clauses {
		if isStatutoryWithdrawalClause(c) {
			continue
		}
		if reMinThresholdCue.MatchString(c) {
			hasNonPurchase := reNonPurchaseCue.MatchString(c)
			hasCancelOrWithdraw := reCancelOrWithdrawCue.MatchString(c) && !reNegatedWithdrawCancel.MatchString(c)
			evenIfUnderBuyAll := !hasNonPurchase &&
				reEvenIfUnderCue.MatchString(c) &&
				(strings.Contains(c, "전부") || strings.Contains(c, "전량")) &&
				strings.Contains(c, "매수")
			if (hasNonPurchase || hasCancelOrWithdraw) && !evenIfUnderBuyAll {
				hasCancelCond = true
			}
		}

		proRataMatch := strings.Contains(c, "안분비례") ||
			strings.Contains(c, "안분 비례") ||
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

		if !strings.Contains(c, "매수하지") && !reConditionalBuyAllGuard.MatchString(c) {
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
				(reEvenIfUnderCue.MatchString(c) && strings.Contains(c, "전부") && strings.Contains(c, "매수")) {
				hasBuyAllPhrase = true
			}
		}
	}

	hasUncondAll := (hasStrictUncond || hasBuyAllPhrase) && !hasCancelCond && !hasProRata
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

func isCommonKRXCode(stockCode string) bool {
	if len(stockCode) != 6 || stockCode[5] != '0' {
		return false
	}
	for i := 0; i < 5; i++ {
		if stockCode[i] < '0' || stockCode[i] > '9' {
			return false
		}
	}
	return true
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

func isNegatedOrEmptyWindow(before, after string) bool {
	if strings.Contains(before, "제외") {
		return true
	}
	for _, cue := range []string{
		"해당사항 없음",
		"해당사항없음",
		"해당 없음",
		"해당없음",
		"없음",
		"미발행",
		"아닙니다",
		"아님",
		"아니함",
		"아니합니다",
		"아니하며",
		"아니고",
		"않습니다",
		"않음",
		"않고",
		"제외",
	} {
		if strings.Contains(after, cue) {
			return true
		}
	}
	if reZeroShares.MatchString(after) {
		return true
	}
	return reDashCell.MatchString(after)
}

func isCapitalStructureClause(clause string, classPos int) bool {
	loc := reIssuedTotalHdr.FindStringIndex(clause)
	return loc != nil && loc[0] < classPos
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
	if _, cq, _, hasCQ := extractMultiColOfferTable(plainText, false); hasCQ && !cq.IsZero() {
		commonHasPositive = true
	}
	if _, pq, _, hasPQ := extractMultiColOfferTable(plainText, true); hasPQ && !pq.IsZero() {
		prefHasPositive = true
	}

	sawNegatedPref := false
	sawUnnegatedPref := false

	for _, clause := range splitClauses(plainText) {
		cLoc := reCommonKeyword.FindStringIndex(clause)
		if cLoc != nil && !isCapitalStructureClause(clause, cLoc[0]) {
			if hasPositiveClassShares(clause, reCommonPosShares) {
				commonHasPositive = true
			}
		}
		locs := rePrefKeyword.FindAllStringIndex(clause, -1)
		if len(locs) == 0 {
			continue
		}
		if isCapitalStructureClause(clause, locs[0][0]) {
			continue
		}
		hasCommonOnClause := cLoc != nil
		clauseHasPrefPos := hasPositiveClassShares(clause, rePrefPosShares)
		if clauseHasPrefPos {
			prefHasPositive = true
		}
		for _, loc := range locs {
			beforeRunes := []rune(clause[:loc[0]])
			bStart := len(beforeRunes) - 16
			if bStart < 0 {
				bStart = 0
			}
			before := string(beforeRunes[bStart:])
			after := sliceRunes(clause[loc[1]:], 40)
			if isNegatedOrEmptyWindow(before, after) {
				sawNegatedPref = true
				continue
			}
			if hasCommonOnClause && !clauseHasPrefPos {
				continue
			}
			sawUnnegatedPref = true
		}
	}

	if isCommonKRXCode(stockCode) && commonHasPositive {
		return false
	}
	if commonHasPositive && sawNegatedPref && !prefHasPositive {
		return false
	}
	return sawUnnegatedPref
}

func splitPipeRow(line string) []string {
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

func isPipeSeparatorRow(line string) bool {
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

func parsePriceCell(cell string) (fixed.Price, bool) {
	cleaned := strings.TrimSpace(reFootnoteOrPerShare.ReplaceAllString(cell, " "))
	if cleaned == "" {
		return fixed.Price{}, false
	}
	if cleaned == "-" || cleaned == "0" || cleaned == "0원" || strings.Contains(cleaned, "해당사항 없음") || strings.Contains(cleaned, "해당 없음") {
		return fixed.Price{}, true
	}
	if idx := strings.Index(cleaned, "액면"); idx >= 0 {
		cleaned = cleaned[:idx]
	}
	if m := reOfferPriceWon.FindStringSubmatch(cleaned); len(m) == 2 {
		if v, err := parseCommaInt(m[1]); err == nil && v > 0 {
			if px, err := fixed.PriceFromInt(v); err == nil {
				return px, true
			}
		}
	}
	if m := reOfferPriceWonParen.FindStringSubmatch(cleaned); len(m) == 2 {
		if v, err := parseCommaInt(m[1]); err == nil && v > 0 {
			if px, err := fixed.PriceFromInt(v); err == nil {
				return px, true
			}
		}
	}
	if m := reHangulParenNum.FindStringSubmatch(cleaned); len(m) == 2 {
		if v, err := parseCommaInt(m[1]); err == nil && v > 0 {
			if px, err := fixed.PriceFromInt(v); err == nil {
				return px, true
			}
		}
	}
	if m := rePlainCommaOrInt.FindStringSubmatchIndex(cleaned); len(m) >= 4 {
		after := cleaned[m[1]:]
		if !isDisallowedBarePriceSuffix(after) {
			if v, err := parseCommaInt(cleaned[m[2]:m[3]]); err == nil && v > 0 {
				if px, err := fixed.PriceFromInt(v); err == nil {
					return px, true
				}
			}
		}
	}
	return fixed.Price{}, false
}

func parseQtyCell(cell string) (fixed.Qty, bool) {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(cell, " "))
	if cleaned == "" {
		return fixed.Qty{}, false
	}
	if cleaned == "-" || cleaned == "0" || cleaned == "0주" || strings.Contains(cleaned, "해당사항 없음") || strings.Contains(cleaned, "해당 없음") || cleaned == "없음" {
		return fixed.Qty{}, true
	}
	if m := reShareProse.FindStringSubmatchIndex(cleaned); len(m) >= 4 {
		if !strings.HasPrefix(cleaned[m[1]:], "당") {
			if v, err := parseCommaInt(cleaned[m[2]:m[3]]); err == nil {
				if v == 0 {
					return fixed.Qty{}, true
				}
				if v > 0 {
					if q, err := fixed.QtyFromInt(v); err == nil {
						return q, true
					}
				}
			}
		}
	}
	if m := rePlainCommaOrInt.FindStringSubmatchIndex(cleaned); len(m) >= 4 {
		after := cleaned[m[1]:]
		if !isDisallowedBareQtySuffix(after, false) {
			if v, err := parseCommaInt(cleaned[m[2]:m[3]]); err == nil {
				if v == 0 {
					return fixed.Qty{}, true
				}
				if v > 0 {
					if q, err := fixed.QtyFromInt(v); err == nil {
						return q, true
					}
				}
			}
		}
	}
	return fixed.Qty{}, false
}

func rowHasPositivePriceOrQty(cells []string, priceCol, qtyCol int) bool {
	if priceCol >= 0 && priceCol < len(cells) {
		if px, ok := parsePriceCell(cells[priceCol]); ok && !px.IsZero() {
			return true
		}
	}
	if qtyCol >= 0 && qtyCol < len(cells) {
		if q, ok := parseQtyCell(cells[qtyCol]); ok && !q.IsZero() {
			return true
		}
	}
	return false
}

func hasPositiveNumberToken(row string) bool {
	for _, tok := range rePlainCommaOrInt.FindAllString(reFootnoteOrPerShare.ReplaceAllString(row, " "), -1) {
		if v, err := parseCommaInt(tok); err == nil && v > 0 {
			return true
		}
	}
	return false
}

func wsOfferColumnRanks(hdr string, priceLoc, qtyLoc []int) [2]int {
	targets := [2][]int{priceLoc, qtyLoc}
	var ranks [2]int
	skipped := reWsSkippedOfferColHdr.FindAllStringIndex(hdr, -1)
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

func extractVerticalOfferTable(lines []string, wantPreferred bool) (fixed.Price, fixed.Qty, bool, bool) {
	nonEmpty := make([]string, 0, len(lines))
	for _, ln := range lines {
		s := strings.TrimSpace(ln)
		if s != "" {
			nonEmpty = append(nonEmpty, s)
		}
	}
	for i := 0; i+4 < len(nonEmpty); i++ {
		if !reClassColHdr.MatchString(nonEmpty[i]) || len([]rune(nonEmpty[i])) > 20 {
			continue
		}
		priceOff, qtyOff, endOff := -1, -1, 0
		for off := 1; off <= 4 && i+off < len(nonEmpty); off++ {
			cell := nonEmpty[i+off]
			if len([]rune(cell)) > 24 {
				break
			}
			if priceOff < 0 {
				if loc := reOfferPriceAnchor.FindStringIndex(cell); loc != nil && !reOfferPriceSkipTail.MatchString(cell[loc[1]:]) {
					priceOff = off
					endOff = off
					continue
				}
			}
			if qtyOff < 0 && reTargetQtyAnchor.MatchString(cell) && !strings.Contains(cell, "최소") {
				qtyOff = off
				endOff = off
				continue
			}
			if rePayCellAnchor.MatchString(cell) {
				endOff = off
				continue
			}
			break
		}
		if priceOff < 0 || qtyOff < 0 {
			continue
		}
		numCols := endOff + 1
		rowStart := i + numCols
		if rowStart+endOff >= len(nonEmpty) {
			continue
		}
		label := nonEmpty[rowStart]
		isCom := reCommonKeyword.MatchString(label)
		isPrf := rePrefKeyword.MatchString(label) || strings.Contains(label, "기타주")
		if wantPreferred && isCom && !isPrf {
			continue
		}
		if !wantPreferred && isPrf && !isCom {
			continue
		}
		var outPx fixed.Price
		var outQty fixed.Qty
		hasPx, hasQty := false, false
		if px, ok := parsePriceCell(nonEmpty[rowStart+priceOff]); ok && !px.IsZero() {
			outPx = px
			hasPx = true
		}
		qtyStr := strings.TrimPrefix(strings.TrimSpace(nonEmpty[rowStart+qtyOff]), "최대")
		qtyStr = strings.TrimSpace(qtyStr)
		if q, ok := parseQtyCell(qtyStr); ok && !q.IsZero() {
			outQty = q
			hasQty = true
		}
		if hasPx || hasQty {
			return outPx, outQty, hasPx, hasQty
		}
	}
	return fixed.Price{}, fixed.Qty{}, false, false
}

func extractMultiColOfferTable(txt string, wantPreferred bool) (fixed.Price, fixed.Qty, bool, bool) {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(txt, "\r\n", "\n"), "\r", "\n"), "\n")
	if px, q, hp, hq := extractVerticalOfferTable(lines, wantPreferred); hp || hq {
		return px, q, hp, hq
	}
	for i := 0; i+1 < len(lines); i++ {
		hdr := strings.TrimSpace(lines[i])
		if hdr == "" {
			continue
		}
		if strings.Contains(hdr, "|") {
			hdrCells := splitPipeRow(hdr)
			if len(hdrCells) < 2 {
				continue
			}
			classCol := -1
			priceCol := -1
			qtyCol := -1
			for idx, c := range hdrCells {
				ct := strings.TrimSpace(c)
				if classCol < 0 && reClassColHdr.MatchString(ct) {
					classCol = idx
				}
				if priceCol < 0 {
					if loc := reOfferPriceAnchor.FindStringIndex(ct); loc != nil && !reOfferPriceSkipTail.MatchString(ct[loc[1]:]) {
						priceCol = idx
					}
				}
				if qtyCol < 0 && reTargetQtyAnchor.MatchString(ct) && !strings.Contains(ct, "최소") {
					qtyCol = idx
				}
			}
			if qtyCol < 0 {
				for idx, c := range hdrCells {
					if reTargetQtyAnchor.MatchString(c) {
						qtyCol = idx
						break
					}
				}
			}
			isMultiOfferHdr := (priceCol >= 0 && qtyCol >= 0 && priceCol != qtyCol) ||
				(classCol >= 0 && (priceCol >= 0 || qtyCol >= 0))
			if !isMultiOfferHdr {
				continue
			}

			var commonCells, prefCells, fallbackCells []string
			for j := i + 1; j < len(lines) && j <= i+8; j++ {
				rowStr := strings.TrimSpace(lines[j])
				if rowStr == "" || isPipeSeparatorRow(rowStr) {
					continue
				}
				if !strings.Contains(rowStr, "|") {
					break
				}
				cells := splitPipeRow(rowStr)
				labelCell := cells[0]
				if classCol >= 0 && classCol < len(cells) {
					labelCell = cells[classCol]
				}
				if reTotalRowLabel.MatchString(strings.TrimSpace(labelCell)) {
					continue
				}
				isCom := reCommonKeyword.MatchString(labelCell)
				isPrf := rePrefKeyword.MatchString(labelCell) || strings.Contains(labelCell, "기타주")
				if isCom && commonCells == nil {
					commonCells = cells
				} else if isPrf && prefCells == nil {
					prefCells = cells
				} else if !isCom && !isPrf && fallbackCells == nil && rowHasPositivePriceOrQty(cells, priceCol, qtyCol) {
					fallbackCells = cells
				}
			}

			var chosen []string
			if wantPreferred {
				if prefCells != nil {
					chosen = prefCells
				} else if commonCells == nil {
					chosen = fallbackCells
				}
			} else {
				if commonCells != nil {
					chosen = commonCells
				} else if prefCells == nil {
					chosen = fallbackCells
				}
			}
			if chosen == nil {
				continue
			}

			var px fixed.Price
			var qty fixed.Qty
			var gotPx, gotQty bool
			if priceCol >= 0 && priceCol < len(chosen) {
				px, gotPx = parsePriceCell(chosen[priceCol])
			}
			if qtyCol >= 0 && qtyCol < len(chosen) {
				qty, gotQty = parseQtyCell(chosen[qtyCol])
			}
			if gotPx || gotQty {
				return px, qty, gotPx, gotQty
			}
			continue
		}

		lp := reOfferPriceAnchor.FindStringIndex(hdr)
		lq := reTargetQtyAnchor.FindStringIndex(hdr)
		if lp == nil || lq == nil {
			continue
		}
		if reOfferPriceSkipTail.MatchString(hdr[lp[1]:]) {
			continue
		}
		midStart := lp[1]
		midEnd := lq[0]
		if lq[0] < lp[0] {
			midStart = lq[1]
			midEnd = lp[0]
		}
		if midEnd < midStart {
			continue
		}
		between := reFootnoteOrPerShare.ReplaceAllString(hdr[midStart:midEnd], " ")
		hasDigitBetween := false
		for k := 0; k < len(between); k++ {
			if between[k] >= '0' && between[k] <= '9' {
				hasDigitBetween = true
				break
			}
		}
		if hasDigitBetween {
			continue
		}

		var commonLine, prefLine, fallbackLine string
		for j := i + 1; j < len(lines) && j <= i+6; j++ {
			rowStr := strings.TrimSpace(lines[j])
			if rowStr == "" {
				if commonLine != "" || prefLine != "" || fallbackLine != "" {
					break
				}
				continue
			}
			if reRomanSectionHdr.MatchString(rowStr) || rePeriodAnchor.MatchString(rowStr) || reSettleAnchor.MatchString(rowStr) {
				break
			}
			isCom := reCommonKeyword.MatchString(rowStr)
			isPrf := rePrefKeyword.MatchString(rowStr) || strings.Contains(rowStr, "기타주")
			if isCom && commonLine == "" {
				commonLine = rowStr
			} else if isPrf && prefLine == "" {
				prefLine = rowStr
			} else if !isCom && !isPrf && fallbackLine == "" && !strings.HasPrefix(rowStr, "합계") && !strings.HasPrefix(rowStr, "총계") && hasPositiveNumberToken(rowStr) {
				fallbackLine = rowStr
			}
		}

		var chosenLine string
		if wantPreferred {
			if prefLine != "" {
				chosenLine = prefLine
			} else if commonLine == "" {
				chosenLine = fallbackLine
			}
		} else {
			if commonLine != "" {
				chosenLine = commonLine
			} else if prefLine == "" {
				chosenLine = fallbackLine
			}
		}
		if chosenLine == "" {
			continue
		}

		stripped := reLeadingShareClassPrefix.ReplaceAllString(chosenLine, "")
		stripped = reFootnoteOrPerShare.ReplaceAllString(stripped, " ")
		toks := reWsOfferCellTok.FindAllString(stripped, -1)
		if len(toks) < 2 {
			continue
		}
		ranks := wsOfferColumnRanks(hdr, lp, lq)
		if ranks[0] >= len(toks) || ranks[1] >= len(toks) {
			continue
		}
		px, gotPx := parsePriceCell(toks[ranks[0]])
		qty, gotQty := parseQtyCell(toks[ranks[1]])
		if gotPx || gotQty {
			return px, qty, gotPx, gotQty
		}
	}
	return fixed.Price{}, fixed.Qty{}, false, false
}

func extractOfferPriceForClass(txt string, wantPreferred bool) fixed.Price {
	targetClassRe := reCommonKeyword
	otherClassRe := rePrefKeyword
	if wantPreferred {
		targetClassRe = rePrefKeyword
		otherClassRe = reCommonKeyword
	}
	for _, loc := range reOfferPriceAnchor.FindAllStringIndex(txt, -1) {
		tail := txt[loc[1]:]
		if reOfferPriceSkipTail.MatchString(tail) {
			continue
		}
		win := sliceRunes(tail, 120)
		if nl := strings.IndexByte(win, '\n'); nl >= 0 {
			win = win[:nl]
		}
		if targetClassRe.MatchString(win) && otherClassRe.MatchString(win) {
			tLoc := targetClassRe.FindStringIndex(win)
			sub := win[tLoc[1]:]
			if oLoc := otherClassRe.FindStringIndex(sub); oLoc != nil {
				sub = sub[:oLoc[0]]
			}
			if px, ok := parsePriceCell(sub); ok && !px.IsZero() {
				return px
			}
		}
	}
	return extractOfferPrice(txt)
}

func extractTargetSharesForClass(txt string, wantPreferred bool) fixed.Qty {
	targetClassRe := reCommonKeyword
	otherClassRe := rePrefKeyword
	if wantPreferred {
		targetClassRe = rePrefKeyword
		otherClassRe = reCommonKeyword
	}
	for _, loc := range reTargetQtyAnchor.FindAllStringIndex(txt, -1) {
		if hasForbiddenPrefix(txt, loc[0], []string{"최소", "최소 "}) {
			continue
		}
		win := sliceRunes(txt[loc[1]:], 120)
		if nl := strings.IndexByte(win, '\n'); nl >= 0 {
			win = win[:nl]
		}
		if targetClassRe.MatchString(win) && otherClassRe.MatchString(win) {
			tLoc := targetClassRe.FindStringIndex(win)
			sub := win[tLoc[1]:]
			if oLoc := otherClassRe.FindStringIndex(sub); oLoc != nil {
				sub = sub[:oLoc[0]]
			}
			if q, ok := parseQtyCell(sub); ok && !q.IsZero() {
				return q
			}
		}
	}
	return extractShareMetric(txt, reTargetQtyAnchor, []string{"최소", "최소 "}, false)
}

func extractOfferPrice(txt string) fixed.Price {
	locs := reOfferPriceAnchor.FindAllStringIndex(txt, -1)
	for _, loc := range locs {
		if isMultiColumnAnchorLine(txt, loc[0], loc[1]) {
			continue
		}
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
		if isMultiColumnAnchorLine(txt, loc[0], loc[1]) {
			continue
		}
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
		if m := reOfferPriceWonParen.FindStringSubmatch(cleaned); len(m) == 2 {
			if v, err := parseCommaInt(m[1]); err == nil && v > 0 {
				if px, err := fixed.PriceFromInt(v); err == nil {
					return px
				}
			}
		}
	}
	return fixed.Price{}
}

func isMultiColumnAnchorLine(txt string, start, end int) bool {
	lineStart := strings.LastIndexByte(txt[:start], '\n') + 1
	lineEnd := len(txt)
	if nl := strings.IndexByte(txt[end:], '\n'); nl >= 0 {
		lineEnd = end + nl
	}
	line := txt[lineStart:lineEnd]
	if !strings.Contains(line, "|") {
		return false
	}
	cells := splitPipeRow(line)
	if len(cells) < 2 {
		return false
	}
	for _, c := range cells {
		ct := strings.TrimSpace(c)
		if ct == "" {
			continue
		}
		if reOfferPriceAnchor.MatchString(ct) || reTargetQtyAnchor.MatchString(ct) || reTenderedQtyAnchor.MatchString(ct) || reBoughtQtyAnchor.MatchString(ct) || reClassColHdr.MatchString(ct) || rePayCellAnchor.MatchString(ct) || rePeriodAnchor.MatchString(ct) || reSettleAnchor.MatchString(ct) {
			continue
		}
		if _, ok := parsePriceCell(ct); ok {
			return false
		}
		if _, ok := parseQtyCell(ct); ok {
			return false
		}
	}
	return true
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
	q, _ := extractShareMetricWithPresence(txt, anchorRe, forbidPrefix, strictForbid)
	return q
}

func extractShareMetricWithPresence(txt string, anchorRe *regexp.Regexp, forbidPrefix []string, strictForbid bool) (fixed.Qty, bool) {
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
			if isMultiColumnAnchorLine(txt, loc[0], loc[1]) {
				continue
			}
			tail := txt[loc[1]:]
			if m := reShareTableSameLine.FindStringSubmatchIndex(tail); len(m) >= 6 {
				numStr := tail[m[2]:m[3]]
				if numStr == "-" {
					return fixed.Qty{}, true
				}
				hadJu := m[4] >= 0 && m[5] > m[4]
				after := tail[m[1]:]
				if !isDisallowedBareQtySuffix(after, hadJu) {
					if v, err := parseCommaInt(numStr); err == nil && v >= 0 {
						if v == 0 {
							return fixed.Qty{}, true
						}
						if q, err := fixed.QtyFromInt(v); err == nil {
							return q, true
						}
					}
				}
			}
			lineStart := strings.LastIndexByte(txt[:loc[0]], '\n') + 1
			lineEnd := len(txt)
			if nl := strings.IndexByte(tail, '\n'); nl >= 0 {
				lineEnd = loc[1] + nl
			}
			anchorLine := txt[lineStart:lineEnd]
			if !strings.Contains(anchorLine, "|") && !hasMultipleShareAnchors(anchorLine) {
				if m := reShareTableNextLine.FindStringSubmatchIndex(tail); len(m) >= 6 {
					nextLine := tail[m[0]:]
					if nl := strings.IndexByte(nextLine, '\n'); nl >= 0 {
						nextLine = nextLine[:nl]
					}
					if !strings.Contains(nextLine, "|") {
						numStr := tail[m[2]:m[3]]
						if numStr == "-" {
							return fixed.Qty{}, true
						}
						hadJu := m[4] >= 0 && m[5] > m[4]
						after := tail[m[1]:]
						if !isDisallowedBareQtySuffix(after, hadJu) {
							if v, err := parseCommaInt(numStr); err == nil && v >= 0 {
								if v == 0 {
									return fixed.Qty{}, true
								}
								if q, err := fixed.QtyFromInt(v); err == nil {
									return q, true
								}
							}
						}
					}
				}
			}
		}
		for _, loc := range locs {
			if pass == 0 && hasForbiddenPrefix(txt, loc[0], forbidPrefix) {
				continue
			}
			if isMultiColumnAnchorLine(txt, loc[0], loc[1]) {
				continue
			}
			win := sliceRunes(txt[loc[1]:], 80)
			if nl := strings.IndexByte(win, '\n'); nl >= 0 {
				win = win[:nl]
			}
			if strings.Contains(win, "|") {
				pipes := strings.SplitN(win, "|", 3)
				if len(pipes) >= 2 {
					win = pipes[0] + " " + pipes[1]
				}
			}
			cleaned := reFootnoteTag.ReplaceAllString(win, " ")
			if m := reShareProse.FindStringSubmatchIndex(cleaned); len(m) >= 4 {
				if strings.HasPrefix(cleaned[m[1]:], "당") {
					continue
				}
				if v, err := parseCommaInt(cleaned[m[2]:m[3]]); err == nil && v >= 0 {
					if v == 0 {
						return fixed.Qty{}, true
					}
					if q, err := fixed.QtyFromInt(v); err == nil {
						return q, true
					}
				}
			}
		}
	}
	return fixed.Qty{}, false
}

func hasMultipleShareAnchors(line string) bool {
	count := 0
	if reTargetQtyAnchor.MatchString(line) {
		count++
	}
	if reTenderedQtyAnchor.MatchString(line) {
		count++
	}
	trimmedForBought := reTargetQtyAnchor.ReplaceAllString(line, " ")
	if reBoughtQtyAnchor.MatchString(trimmedForBought) {
		count++
	}
	return count >= 2
}

func extractMultiColResultQtys(txt string, wantPreferred bool) (fixed.Qty, fixed.Qty, fixed.Qty, bool) {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(txt, "\r\n", "\n"), "\r", "\n"), "\n")
	for i := 0; i+1 < len(lines); i++ {
		hdr := strings.TrimSpace(lines[i])
		if hdr == "" {
			continue
		}
		if strings.Contains(hdr, "|") {
			hdrCells := splitPipeRow(hdr)
			if len(hdrCells) < 2 {
				continue
			}
			classCol := -1
			tCol := -1
			eCol := -1
			bCol := -1
			matchedCols := 0
			for idx, c := range hdrCells {
				ct := strings.TrimSpace(c)
				if classCol < 0 && reClassColHdr.MatchString(ct) {
					classCol = idx
				}
				if tCol < 0 && reTargetQtyAnchor.MatchString(ct) {
					tCol = idx
					matchedCols++
					continue
				}
				if eCol < 0 && reTenderedQtyAnchor.MatchString(ct) {
					eCol = idx
					matchedCols++
					continue
				}
				if bCol < 0 && reBoughtQtyAnchor.MatchString(ct) {
					bCol = idx
					matchedCols++
					continue
				}
			}
			if matchedCols < 2 {
				continue
			}

			var commonCells, prefCells, fallbackCells []string
			for j := i + 1; j < len(lines) && j <= i+8; j++ {
				rowStr := strings.TrimSpace(lines[j])
				if rowStr == "" || isPipeSeparatorRow(rowStr) {
					continue
				}
				if !strings.Contains(rowStr, "|") {
					break
				}
				cells := splitPipeRow(rowStr)
				labelCell := cells[0]
				if classCol >= 0 && classCol < len(cells) {
					labelCell = cells[classCol]
				}
				if reTotalRowLabel.MatchString(strings.TrimSpace(labelCell)) {
					if fallbackCells == nil {
						fallbackCells = cells
					}
					continue
				}
				isCom := reCommonKeyword.MatchString(labelCell)
				isPrf := rePrefKeyword.MatchString(labelCell) || strings.Contains(labelCell, "기타주")
				if isCom && commonCells == nil {
					commonCells = cells
				} else if isPrf && prefCells == nil {
					prefCells = cells
				} else if !isCom && !isPrf && fallbackCells == nil {
					fallbackCells = cells
				}
			}

			var chosen []string
			if wantPreferred {
				if prefCells != nil {
					chosen = prefCells
				} else {
					chosen = fallbackCells
				}
			} else {
				if commonCells != nil {
					chosen = commonCells
				} else {
					chosen = fallbackCells
				}
			}
			if chosen == nil {
				continue
			}

			var tQty, eQty, bQty fixed.Qty
			valid := false
			if tCol >= 0 && tCol < len(chosen) {
				if q, ok := parseQtyCell(chosen[tCol]); ok {
					tQty = q
					valid = true
				}
			}
			if eCol >= 0 && eCol < len(chosen) {
				if q, ok := parseQtyCell(chosen[eCol]); ok {
					eQty = q
					valid = true
				}
			}
			if bCol >= 0 && bCol < len(chosen) {
				if q, ok := parseQtyCell(chosen[bCol]); ok {
					bQty = q
					valid = true
				}
			}
			if valid {
				return tQty, eQty, bQty, true
			}
			continue
		}

		lt := reTargetQtyAnchor.FindStringIndex(hdr)
		le := reTenderedQtyAnchor.FindStringIndex(hdr)
		maskedHdr := hdr
		if lt != nil {
			maskedHdr = hdr[:lt[0]] + strings.Repeat(" ", lt[1]-lt[0]) + hdr[lt[1]:]
		}
		lb := reBoughtQtyAnchor.FindStringIndex(maskedHdr)
		if lt != nil && le != nil && lb != nil {
			dataIdx := i + 1
			for dataIdx < len(lines) && strings.TrimSpace(lines[dataIdx]) == "" {
				dataIdx++
			}
			if dataIdx >= len(lines) {
				continue
			}
			dataRow := reLeadingShareClassPrefix.ReplaceAllString(strings.TrimSpace(lines[dataIdx]), "")
			if m := reResultThreeCells.FindStringSubmatch(dataRow); len(m) == 4 {
				cellsByRank := [3]fixed.Qty{}
				for k := 0; k < 3; k++ {
					q, ok := parseQtyCell(m[k+1])
					if !ok {
						q = fixed.Qty{}
					}
					cellsByRank[k] = q
				}
				tRank := rankOfThree(lt[0], le[0], lb[0])
				eRank := rankOfThree(le[0], lt[0], lb[0])
				bRank := rankOfThree(lb[0], lt[0], le[0])
				return cellsByRank[tRank], cellsByRank[eRank], cellsByRank[bRank], true
			}
		}
	}
	if tQty, eQty, bQty, ok := extractVerticalResultQtys(lines); ok {
		return tQty, eQty, bQty, true
	}
	return fixed.Qty{}, fixed.Qty{}, fixed.Qty{}, false
}

func extractVerticalResultQtys(lines []string) (fixed.Qty, fixed.Qty, fixed.Qty, bool) {
	nonEmpty := make([]string, 0, len(lines))
	for _, ln := range lines {
		s := strings.TrimSpace(ln)
		if s != "" {
			nonEmpty = append(nonEmpty, s)
		}
	}
	for i := 0; i+4 < len(nonEmpty); i++ {
		if !reTargetQtyAnchor.MatchString(nonEmpty[i]) || len([]rune(nonEmpty[i])) > 20 {
			continue
		}
		if !reTenderedQtyAnchor.MatchString(nonEmpty[i+1]) || len([]rune(nonEmpty[i+1])) > 20 {
			continue
		}
		maskedNext := reTargetQtyAnchor.ReplaceAllString(nonEmpty[i+2], " ")
		if !reBoughtQtyAnchor.MatchString(maskedNext) || len([]rune(nonEmpty[i+2])) > 20 {
			continue
		}
		valStart := i + 3
		if valStart+3 >= len(nonEmpty) {
			break
		}
		if _, isQty := parseVerticalResultQtyCell(nonEmpty[valStart]); !isQty {
			valStart++
		}
		if valStart+2 >= len(nonEmpty) {
			continue
		}
		tq, tok := parseVerticalResultQtyCell(nonEmpty[valStart])
		eq, eok := parseVerticalResultQtyCell(nonEmpty[valStart+1])
		bq, bok := parseVerticalResultQtyCell(nonEmpty[valStart+2])
		if tok && eok && bok {
			return tq, eq, bq, true
		}
	}
	return fixed.Qty{}, fixed.Qty{}, fixed.Qty{}, false
}

func parseVerticalResultQtyCell(cell string) (fixed.Qty, bool) {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(cell, " "))
	if idx := strings.IndexByte(cleaned, '('); idx > 0 {
		cleaned = strings.TrimSpace(cleaned[:idx])
	}
	return parseQtyCell(cleaned)
}

func rankOfThree(target, other1, other2 int) int {
	rank := 0
	if target > other1 {
		rank++
	}
	if target > other2 {
		rank++
	}
	return rank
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

func detectWasCancelled(reportName, plainText string, tenderedShares, boughtShares fixed.Qty) bool {
	if strings.Contains(reportName, "철회") || strings.Contains(reportName, "취소") {
		return true
	}
	if !boughtShares.IsZero() {
		return false
	}
	if !tenderedShares.IsZero() {
		return true
	}
	for _, c := range splitClauses(plainText) {
		if isStatutoryWithdrawalClause(c) {
			continue
		}
		if !containsAnySubstring(c, negatedWithdrawalCues) &&
			((strings.Contains(c, "공개매수를 철회") && !strings.Contains(c, "공개매수를 철회하지")) ||
				strings.Contains(c, "공개매수의 철회") ||
				strings.Contains(c, "공개매수 철회") ||
				(strings.Contains(c, "공개매수를 취소") && !strings.Contains(c, "공개매수를 취소하지"))) {
			return true
		}
		if !containsAnySubstring(c, negatedCancelCues) &&
			(strings.Contains(c, "불성립") ||
				strings.Contains(c, "미달") ||
				strings.Contains(c, "미만") ||
				reNonPurchaseCue.MatchString(c) ||
				strings.Contains(c, "전부 매수하지 아니") ||
				strings.Contains(c, "매수하지 않기로")) {
			return true
		}
	}
	return false
}

var (
	negatedWithdrawalCues = []string{"해당사항 없음", "해당사항없음", "해당 없음", "해당없음", "없음", "없습니다", "없다", "미발생", "아니"}
	negatedCancelCues     = []string{"해당사항 없음", "해당사항없음", "해당 없음", "해당없음", "없음", "없습니다", "없다", "미발생", "조건 없음", "조건없음"}
)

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

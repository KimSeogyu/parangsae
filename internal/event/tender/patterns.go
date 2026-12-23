package tender

import "github.com/KimSeogyu/parangsae/internal/event"

const (
	ymdCapturePat      = `(20[0-9]{2})\s*(?:년|\.|/|-)\s*([0-9]{1,2})\s*(?:월|\.|/|-)\s*([0-9]{1,2})\s*(?:일|\.)?`
	replacedPaymentPat = `\s*(?:지\s*급\s*)?[을를에의이]?\s*(?:대\s*신|갈\s*음|아\s*닌)`
)

var (
	reOfferPriceAnchor    = event.LazyPattern(`(?:공\s*개\s*매\s*수\s*가\s*격|1\s*주\s*당\s*매\s*수\s*가\s*격|매\s*수\s*가\s*격)`)
	reOfferPriceTableTail = event.LazyPattern(`^(?:[ \t:/·•]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|1\s*주\s*당|주\s*당|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|대\s*상\s*주\s*식|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\)|금)*(?:[가-힣]+\s*\(\s*)?(?:\r?\n[ \t]*)?(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*\)?(\s*원)?`)
	reOfferPriceSkipTail  = event.LazyPattern(`^\s*(?:산\s*정|결\s*정|에\s*관\s*한|의\s*산\s*정|또\s*는\s*교\s*환)`)
	reOfferPriceWon       = event.LazyPattern(`([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{2,12})\s*\)?\s*원`)
	reOfferPriceWonParen  = event.LazyPattern(`원\s*\(\s*(?:₩|\\|금\s*)?([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{2,12})\s*\)`)
	reFootnoteOrPerShare  = event.LazyPattern(`\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|1\s*주\s*당`)

	reTargetQtyAnchor    = event.LazyPattern(`(?:공\s*개\s*매\s*수\s*예\s*정\s*(?:수\s*량|주\s*식\s*수)|매\s*수\s*예\s*정\s*(?:수\s*량|주\s*식\s*수)|예\s*정\s*수\s*량|예\s*정\s*주\s*식\s*수)`)
	reTenderedQtyAnchor  = event.LazyPattern(`(?:총\s*응\s*모\s*주\s*식\s*수|응\s*모\s*주\s*식\s*수|총\s*응\s*모\s*수\s*량|응\s*모\s*수\s*량|총\s*청\s*약\s*주\s*식\s*수|청\s*약\s*주\s*식\s*수|총\s*청\s*약\s*수\s*량|청\s*약\s*수\s*량)`)
	reBoughtQtyAnchor    = event.LazyPattern(`(?:실\s*제\s*매\s*수\s*주\s*식\s*수|매\s*수\s*한\s*주\s*식\s*수|매\s*수\s*주\s*식\s*수|매\s*수\s*수\s*량|취\s*득\s*주\s*식\s*수|취\s*득\s*수\s*량)`)
	reShareTableSameLine = event.LazyPattern(`^(?:[ \t:|/·•]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?주\s*\)|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|합\s*계|총\s*계)*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(\s*주)?`)
	reShareTableNextLine = event.LazyPattern(`^(?:[ \t:/·•]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?주\s*\))*\r?\n(?:[ \t]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|합\s*계|총\s*계)*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(\s*주)?`)
	reShareProse         = event.LazyPattern(`([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주`)
	reFootnoteTag        = event.LazyPattern(`\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]`)
	reResultThreeCells   = event.LazyPattern(`(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?\s+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?\s+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)

	reTargetPct         = event.LazyPattern(`발\s*행\s*주\s*식\s*총\s*수\s*(?:의|대\s*비)?\s*(?:\(\s*주\s*[0-9]*\s*\)\s*)?(?:약\s*)?([0-9]+(?:\.[0-9]+)?)\s*%`)
	rePeriodAnchor      = event.LazyPattern(`(?:공\s*개\s*매\s*수\s*기\s*간|매\s*수\s*기\s*간)`)
	reAnchoredDateRange = event.LazyPattern(`^(?:[^0-9]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,40}?` + ymdCapturePat + `(?:\s*\([^)]{0,24}\)|\s*(?:오전|오후)?\s*[0-9]{1,2}\s*시(?:\s*[0-9]{1,2}\s*분)?|\s*[0-9]{1,2}:[0-9]{2})*\s*(?:[-~∼～]|부터\s*[-~∼～]?|(?:[-~∼～]\s*)?종\s*료\s*일\s*[:|]?)\s*` + ymdCapturePat)
	reSettleAnchor      = event.LazyPattern(`결\s*제\s*(?:예\s*정\s*|/\s*환\s*불\s*)?일`)
	reSettleDateTail    = event.LazyPattern(`^(?:[^0-9]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,24}?` + ymdCapturePat)

	rePriceOrSwapHeading   = event.LazyPattern(`(?:공\s*개\s*)?매\s*수\s*가\s*격\s*또\s*는\s*교\s*환\s*비\s*율`)
	rePayCellAnchor        = event.LazyPattern(`(?:지\s*급\s*방\s*법|결\s*제\s*수\s*단)`)
	reTenderProceedsAnchor = event.LazyPattern(`공\s*개\s*매\s*수\s*대\s*금`)
	reTenderCondAnchor     = event.LazyPattern(`공\s*개\s*매\s*수\s*조\s*건`)
	reSwapRatioAnchor      = event.LazyPattern(`교\s*환\s*비\s*율`)
	reSwapRatioSkipTail    = event.LazyPattern(`^\s*(?:의\s*)?산\s*정`)

	reMinThresholdCue        = event.LazyPattern(`(?:최\s*소\s*(?:매\s*수|예\s*정|응\s*모)|미\s*달|미\s*만|하\s*회)`)
	reNonPurchaseCue         = event.LazyPattern(`(?:전\s*량\s*을\s*|전\s*부\s*를\s*|일\s*체\s*)?매\s*수\s*하\s*지\s*(?:아\s*니|않)`)
	reCancelOrWithdrawCue    = event.LazyPattern(`(?:취\s*소|철\s*회|불\s*성\s*립)`)
	reNegatedWithdrawCancel  = event.LazyPattern(`(?:철\s*회|취\s*소)\s*(?:하\s*지\s*(?:아\s*니|않)|없\s*이)`)
	reEvenIfUnderCue         = event.LazyPattern(`(?:미\s*달|미\s*만)[^.\n]{0,24}?(?:경\s*우\s*에\s*도|하\s*더\s*라\s*도|일\s*지\s*라\s*도|여\s*부\s*와\s*관\s*계\s*없\s*이)`)
	reConditionalBuyAllGuard = event.LazyPattern(`(?:이\s*상\s*(?:일|인)\s*경\s*우|이\s*상\s*이\s*면|이\s*상\s*응\s*모|충\s*족|조\s*건\s*(?:성\s*취|달\s*성))`)

	rePrefKeyword     = event.LazyPattern(`우\s*선\s*주(?:식)?|종\s*류\s*주\s*식`)
	reCommonKeyword   = event.LazyPattern(`보\s*통\s*주(?:식)?`)
	reCommonPosShares = event.LazyPattern(`보\s*통\s*주(?:식)?(?:[\s:|)]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*([1-9][0-9,]*)\s*주?`)
	rePrefPosShares   = event.LazyPattern(`(?:우\s*선\s*주(?:식)?|종\s*류\s*주\s*식)(?:[\s:|)]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*([1-9][0-9,]*)\s*주?`)
	reZeroShares      = event.LazyPattern(`(?:^|[^0-9,])0\s*주|^[\s:|()주원]*0(?:$|[\s|,;)])`)
	reDashCell        = event.LazyPattern(`^[\s:|()주원]*-(?:$|[\s|,;)])|(?:^|[\s:|)])-(?:$|[\s|,;)])`)
	reIssuedTotalHdr  = event.LazyPattern(`(?:발\s*행\s*주\s*식\s*총\s*수|자\s*본\s*금\s*및\s*주\s*식)\s*[:(]?`)

	reClassColHdr             = event.LazyPattern(`(?:(?:주\s*식|증\s*권)[^|]{0,8}종\s*류|^구\s*분$|^종\s*류$)`)
	reTotalRowLabel           = event.LazyPattern(`^(?:합\s*계|총\s*계|계)$`)
	reLeadingShareClassPrefix = event.LazyPattern(`^(?:[\s:|·•-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?|기\s*타\s*주(?:식)?|합\s*계|총\s*계)+`)
	reHangulParenNum          = event.LazyPattern(`[가-힣]+\s*\(\s*([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{2,12})\s*\)`)
	rePlainCommaOrInt         = event.LazyPattern(`([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})`)
	reWsOfferCellTok          = event.LazyPattern(`(?:-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(?:\s*\)?\s*(?:원|주))?`)

	reAmendBefore          = event.LazyPattern(`정\s*정\s*전`)
	reAmendAfter           = event.LazyPattern(`정\s*정\s*후`)
	reAmendVertBefore      = event.LazyPattern(`^[\s\-•·\[({\x{3010}]*정\s*정\s*전(?:[\])}\x{3011}\s:|]|$)`)
	reAmendVertAfter       = event.LazyPattern(`^([\s\-•·\[({\x{3010}]*정\s*정\s*후[\])}\x{3011}\s:|]*)`)
	reRomanSectionHdr      = event.LazyPattern(`^\s*(?:I|II|III|IV|V|Ⅰ|Ⅱ|Ⅲ|Ⅳ|Ⅴ)\s*[.\)]\s*\S`)
	reBracketSectionHdr    = event.LazyPattern(`^\s*(?:【|\[\s*본\s*문\s*\])`)
	reStandaloneDocTitle   = event.LazyPattern(`^\s*(?:공\s*개\s*매\s*수\s*(?:신\s*고\s*서|결\s*과\s*보\s*고\s*서|철\s*회\s*신\s*고\s*서))\s*$`)
	reNumberedBodyStart    = event.LazyPattern(`^\s*1\s*[.\)]\s*(?:대\s*상\s*회\s*사|공\s*개\s*매\s*수)`)
	reLeadingItemNum       = event.LazyPattern(`^\s*([0-9]{1,2})\s*[.\)]`)
	reTabOrMultiSpace      = event.LazyPattern(`(?:\t+|\s{2,})`)
	reTenderCmpRowLabel    = event.LazyPattern(`^(?:[0-9]{1,2}\s*[.\)]\s*|[가-하]\s*[.\)]\s*)?(?:공\s*개\s*매\s*수\s*대\s*금\s*의\s*지\s*급\s*방\s*법|공\s*개\s*매\s*수\s*가\s*격|1\s*주\s*당\s*매\s*수\s*가\s*격|매\s*수\s*가\s*격|공\s*개\s*매\s*수\s*예\s*정\s*(?:수\s*량|주\s*식\s*수)|매\s*수\s*예\s*정\s*(?:수\s*량|주\s*식\s*수)|예\s*정\s*수\s*량|예\s*정\s*주\s*식\s*수|총\s*응\s*모\s*주\s*식\s*수|응\s*모\s*주\s*식\s*수|총\s*응\s*모\s*수\s*량|응\s*모\s*수\s*량|총\s*청\s*약\s*주\s*식\s*수|청\s*약\s*주\s*식\s*수|실\s*제\s*매\s*수\s*주\s*식\s*수|매\s*수\s*한\s*주\s*식\s*수|매\s*수\s*주\s*식\s*수|매\s*수\s*수\s*량|취\s*득\s*주\s*식\s*수|취\s*득\s*수\s*량|공\s*개\s*매\s*수\s*기\s*간|매\s*수\s*기\s*간|결\s*제\s*예\s*정\s*일|결\s*제\s*일|지\s*급\s*방\s*법|결\s*제\s*수\s*단|공\s*개\s*매\s*수\s*조\s*건|매\s*수\s*조\s*건)(?:\s*\([^)]{0,20}\))*`)
	reSimpleDateRange      = event.LazyPattern(ymdCapturePat + `(?:\s*\([^)]{0,24}\))?\s*(?:[-~∼～]|부터\s*[-~∼～]?)\s*` + ymdCapturePat + `(?:\s*까지)?`)
	reSimpleSingleYMD      = event.LazyPattern(`(?:` + ymdCapturePat + `|미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-)`)
	reWsSkippedOfferColHdr = event.LazyPattern(`액\s*면\s*(?:가\s*액|금\s*액|가)`)
	reWrapHeadingStart     = event.LazyPattern(`^\s*(?:[0-9]{1,2}\s*[.\)]|[가-하]\s*[.\)]|\(\s*[0-9가-하]{1,2}\s*\)|[①-⑩]|[※•ㆍ·○●□■▶◆◇*-]|(?:I|II|III|IV|V|Ⅰ|Ⅱ|Ⅲ|Ⅳ|Ⅴ)\s*[.\)])`)
	reCmpValueTok          = event.LazyPattern(`(?:미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]+(?:\.[0-9]+)?)\s*\)?\s*(?:원|주|%)?`)

	reRestatedFilingTitle = event.LazyPattern(`공\s*개\s*매\s*수\s*(?:정\s*정\s*신\s*고\s*서|신\s*고\s*서|결\s*과\s*보\s*고\s*서|철\s*회\s*신\s*고\s*서)\s*\n\s*금\s*융\s*위\s*원\s*회\s*귀\s*중`)
	reGluedBlockMarker    = event.LazyPattern(`(?m)^[ \t]*\(?\s*주\s*[0-9]+\s*\)\s*정\s*정\s*([전후])([^\s|후ㆍ·,/.~-])`)
	reAdjacentMarkerCells = event.LazyPattern(`(?m)^[\s\-•·\[({\x{3010}]*정\s*정\s*전[\s0-9\])}\x{3011}:]*\n[\s\-•·\[({\x{3010}]*정\s*정\s*후[ \t0-9\])}\x{3011}:]*$`)
	reNumberedBlockMarker = event.LazyPattern(`(?m)(^|[^|\s(])[ \t]*\(?\s*주\s*[0-9]+\s*\)\s*정\s*정\s*([전후])[ \t]*$`)
	reSummaryHeading      = event.LazyPattern(`(?m)^\s*<\s*요\s*약\s*정\s*보\s*>\s*$`)
	reStatedMaximumQty    = event.LazyPattern(`최\s*대(?:[\s:：(약인]|(?:공\s*개\s*)?매\s*수|예\s*정|목\s*표|수\s*량|주\s*식\s*(?:수|등\s*의\s*수)|주\s*수|기\s*명\s*식|(?:보\s*통|우\s*선|종\s*류)\s*주(?:\s*식)?)*([0-9][0-9,]*)\s*(?:[^0-9,.%\s]|$)`)
	reLeadingMinimumLabel = event.LazyPattern(`^[^0-9]*최\s*소`)
	reQtyRangeUpper       = event.LazyPattern(`[0-9]\s*(?:주|KDR)?\s*(?:\([^)]*\)\s*)?[~∼～]\s*([0-9])`)
	reSpacedThousands     = event.LazyPattern(`([0-9])\s*,\s*([0-9]{3})`)
	reCellPct             = event.LazyPattern(`([0-9]+(?: *\. *[0-9]+)?)\s*%(?:\s*[~∼～]\s*([0-9]+(?: *\. *[0-9]+)?)\s*%)?`)
	reShareCountCell      = event.LazyPattern(`^(?:-|없음|(?:최\s*[소대]\s*)?(?:[0-9]{1,3}(?:,[0-9]{3})+|[0-9]+)\s*(?:주|KDR)?\s*(?:[(~∼～최].*)?)$`)
	reNegatedCashMethod   = event.LazyPattern(`현\s*금\s*(?:을\s*지\s*급\s*하\s*는\s*['‘"“]?\s*현\s*금\s*)?매\s*수\s*방\s*식\s*['’"”]?\s*이\s*아\s*닌`)
	reReplacedCash        = event.LazyPattern(`현\s*금` + replacedPaymentPat)
	reReplacedMoney       = event.LazyPattern(`금\s*전` + replacedPaymentPat)
	reTreasuryBesideCash  = event.LazyPattern(`^\s*(?:과|와|및)\s*(?:현\s*금|금\s*전)`)
	reTreasuryHandedOver  = event.LazyPattern(`^\s*(?:등|(?:기\s*명\s*식\s*)?보\s*통\s*주(?:\s*식)?)?\s*(?:[0-9][0-9,]*\s*주)?\s*(?:을|를|으\s*로|로)`)
	reTenderConsideration = event.LazyPattern(`(?:매\s*수|취\s*득)\s*(?:대\s*금|대\s*가|가\s*격)`)
	reCashHandedOver      = event.LazyPattern(`(?:현\s*금|금\s*전)\s*(?:을|를|으\s*로|$)`)
	reNegatedFailure      = event.LazyPattern(`미\s*달\s*하\s*여[^.\n]{0,40}?매\s*수\s*하\s*지\s*않\s*는\s*다\s*는\s*의\s*미\s*의\s*실\s*패\s*는\s*예\s*정\s*되\s*어\s*있\s*지\s*않`)
	reExcessNotBought     = event.LazyPattern(`초\s*과\s*(?:하\s*는\s*|한\s*)?(?:응\s*모\s*)?(?:주\s*식\s*(?:수|등)?|부\s*분|분)\s*[은는을를]?\s*매\s*수\s*하\s*지\s*(?:아\s*니|않)`)
	reCappedPurchase      = event.LazyPattern(`초\s*과[^.\n]{0,60}?매\s*수\s*하\s*지\s*(?:아\s*니|않)`)
	reAffirmedPurchase    = event.LazyPattern(`매\s*수\s*하\s*(?:고|며|되)|매\s*수\s*할\s*(?:예\s*정\s*[이임]|것)|(?:전\s*부|모\s*두|전\s*량)\s*[을를]?\s*매\s*수\s*(?:할|함|하\s*여|,|$)`)
	reOversubscribed      = event.LazyPattern(`초\s*과|상\s*회\s*(?:하|할|한|시)|넘\s*(?:는|을|으|어)|웃\s*(?:도|돌)|보\s*다\s*많|많\s*(?:을|으\s*면|은\s*(?:경\s*우|때))`)
	reCoOfferorSplit      = event.LazyPattern(`비\s*율\s*(?:대\s*로|로)\s*안\s*분\s*하\s*여\s*매\s*수[^.\n]*1\s*주\s*더\s*매\s*수`)
	reSeveralOfferors     = event.LazyPattern(`각\s*공\s*개\s*매\s*수\s*자|공\s*개\s*매\s*수\s*자\s*중|[0-9]\s*%\s*:\s*[0-9]+(?:\.[0-9]+)?\s*%`)
	reEveryRemainingShare = event.LazyPattern(`보\s*유\s*하\s*고\s*있\s*지\s*(?:않\s*은|아\s*니\s*한)[^.]{0,60}?전\s*부\s*\(\s*([0-9]{1,3}(?:,[0-9]{3})+)\s*주`)
	reParenthetical       = event.LazyPattern(`\([^()]*\)`)
	reClauseEnd           = event.LazyPattern(`[\n;]|\.(?:[^0-9]|$)`)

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
	documentDeliveryNouns = []string{"설명서", "확인서", "영수증", "통지서", "신고서"}
	negatedWithdrawalCues = []string{"해당사항 없음", "해당사항없음", "해당 없음", "해당없음", "없음", "없습니다", "없다", "미발생", "아니"}
	negatedCancelCues     = []string{"해당사항 없음", "해당사항없음", "해당 없음", "해당없음", "없음", "없습니다", "없다", "미발생", "조건 없음", "조건없음"}
)

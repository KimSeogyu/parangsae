package rights

import "github.com/KimSeogyu/parangsae/internal/event"

const (
	rightsYmdPat        = `(20[0-9]{2})\s*(?:년|\.|/|-)\s*([0-9]{1,2})\s*(?:월|\.|/|-)\s*([0-9]{1,2})\s*(?:일|\.)?`
	plannedPriceStopPat = `확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|확\s*정\s*예\s*정\s*일|기\s*준\s*주\s*가|액\s*면\s*가\s*액|신\s*주\s*배\s*정|산\s*정\s*방\s*법|청\s*약\s*기\s*일|납\s*입\s*기\s*일`
)

var (
	reMethodHeader        = event.LazyPattern(`증\s*자\s*방\s*식`)
	reMethodShareholder   = event.LazyPattern(`주\s*주\s*배\s*정\s*후\s*실\s*권\s*주\s*일\s*반\s*공\s*모|주\s*주\s*배\s*정(?:\s*증\s*자)?|주\s*주\s*우\s*선\s*공\s*모`)
	reMethodThirdParty    = event.LazyPattern(`제\s*3\s*자\s*배\s*정(?:\s*증\s*자)?`)
	reMethodGeneralPublic = event.LazyPattern(`일\s*반\s*공\s*모(?:\s*증\s*자)?`)

	reNewSharesHeader    = event.LazyPattern(`신\s*주\s*의\s*(?:종\s*류\s*와\s*)?수`)
	reNewSharesStopBound = event.LazyPattern(`액\s*면\s*가\s*액|증\s*자\s*전|자\s*금\s*조\s*달|증\s*자\s*방\s*식|(?:신\s*주\s*|예\s*정\s*|확\s*정\s*)?발\s*행\s*가(?:\s*액)?|신\s*주\s*배\s*정\s*기\s*준\s*일`)
	reTwoColSharesBlock  = event.LazyPattern(`보\s*통\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])+(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*\r?\n(?:[-|: \t]+\r?\n)?(?:[^\n0-9\-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,28}(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?[ \t|]+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reCommonSharesRow    = event.LazyPattern(`보\s*통\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reOtherSharesRow     = event.LazyPattern(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reInlineNewShares    = event.LazyPattern(`^(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(\s*주)?`)

	reConfirmedPriceHeader = event.LazyPattern(`확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?`)
	rePlannedPriceHeader   = event.LazyPattern(`(?:예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|신\s*주\s*예\s*정\s*발\s*행\s*가(?:\s*액)?)`)
	reGenericPriceHeader   = event.LazyPattern(`(?:신\s*주\s*발\s*행\s*가\s*액|1\s*주\s*당\s*발\s*행\s*가\s*액)`)
	rePriceSkipTail        = event.LazyPattern(`^\s*(?:산\s*정|결\s*정|에\s*관\s*한)`)
	reConfirmedPriceStop   = event.LazyPattern(`예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|확\s*정\s*예\s*정\s*일|기\s*준\s*주\s*가|액\s*면\s*가\s*액|신\s*주\s*배\s*정|산\s*정\s*방\s*법|청\s*약\s*기\s*일|납\s*입\s*기\s*일`)
	rePlannedPriceStop     = event.LazyPattern(plannedPriceStopPat)
	reTwoColPriceBlock     = event.LazyPattern(`보\s*통\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))+(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))*\r?\n(?:[-|: \t]+\r?\n)?(?:[^\n0-9\-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,28}(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*원?[ \t|]+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*원?`)
	reCommonPriceRow       = event.LazyPattern(`보\s*통\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\]|\s*\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)
	reOtherPriceRow        = event.LazyPattern(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\]|\s*\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\))*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)
	reInlinePriceTail      = event.LazyPattern(`^(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\)|1\s*주\s*당|주\s*당|금)*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})(\s*원)?`)
	rePriceCellTok         = event.LazyPattern(`(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,12})\s*원?`)

	reCommonClass = event.LazyPattern(`보\s*통\s*주(?:식)?`)
	reOtherClass  = event.LazyPattern(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?`)
	reFootnoteTag = event.LazyPattern(`\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]`)

	reRecordDateAnchor   = event.LazyPattern(`신\s*주\s*배\s*정\s*기\s*준\s*일`)
	reRecordDateTail     = event.LazyPattern(`^(?:[^0-9]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,30}?(20[0-9]{2})\s*(?:년|\.|/|-)\s*([0-9]{1,2})\s*(?:월|\.|/|-)\s*([0-9]{1,2})`)
	reAllotRatioAnchor   = event.LazyPattern(`1\s*주\s*당\s*신\s*주\s*배\s*정\s*주\s*식\s*수`)
	reAllotRatioStop     = event.LazyPattern(`청\s*약|납\s*입|신\s*주\s*배\s*정\s*기\s*준\s*일|상\s*장\s*예\s*정|할\s*인\s*율|신\s*주\s*권|기\s*타\s*투\s*자`)
	reAllotInline        = event.LazyPattern(`^(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*단\s*위\s*[:\s]\s*주\s*\)|기\s*명\s*식|보\s*통\s*주(?:식)?)*([0-9]+(?:\.[0-9]+)?)`)
	reAllotRowCommon     = event.LazyPattern(`보\s*통\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]+(?:\.[0-9]+)?)`)
	reAllotRowOther      = event.LazyPattern(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]+(?:\.[0-9]+)?)`)
	reAllotRowLabelStrip = event.LazyPattern(`^(?:[\s:|·•-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|1\s*주\s*당\s*신\s*주\s*배\s*정\s*주\s*식\s*수|1\s*주\s*당\s*배\s*정\s*주\s*식\s*수|신\s*주\s*배\s*정\s*주\s*식\s*수|배\s*정\s*주\s*식\s*수|배\s*정\s*비\s*율)+`)
	reAllotCellTok       = event.LazyPattern(`(-|[0-9]+(?:\.[0-9]+)?)\s*주?`)
	reDiscount           = event.LazyPattern(`할\s*인\s*율(?:\s*\(\s*주\s*[0-9]*\s*\)|\s*\([^)]{0,20}\))*\s*[:|]?\s*([0-9]+(?:\.[0-9]+)?)\s*%`)

	reRightsAmendBefore    = event.LazyPattern(`정\s*정\s*전`)
	reRightsAmendAfter     = event.LazyPattern(`정\s*정\s*후`)
	reRightsVertBefore     = event.LazyPattern(`^[\s\-•·\[({\x{3010}]*정\s*정\s*전(?:[\])}\x{3011}\s:|]|$)`)
	reRightsVertAfter      = event.LazyPattern(`^([\s\-•·\[({\x{3010}]*정\s*정\s*후[\])}\x{3011}\s:|]*)`)
	reRightsRomanHdr       = event.LazyPattern(`^\s*(?:I|II|III|IV|V|Ⅰ|Ⅱ|Ⅲ|Ⅳ|Ⅴ)\s*[.\)]\s*\S`)
	reRightsBracketHdr     = event.LazyPattern(`^\s*(?:【|\[\s*본\s*문\s*\])`)
	reRightsStandalone     = event.LazyPattern(`^\s*주\s*요\s*사\s*항\s*보\s*고\s*서(?:\s*\([^)]*\))?\s*$`)
	reRightsBodyItem1      = event.LazyPattern(`^\s*1\s*[.\)]\s*신\s*주\s*의\s*(?:종\s*류\s*와\s*)?수\s*$`)
	reRightsItemNum        = event.LazyPattern(`^\s*([0-9]{1,2})\s*[.\)]`)
	reSecondPriceHeader    = event.LazyPattern(`2\s*차\s*발\s*행\s*가\s*액`)
	reFirstPriceHeader     = event.LazyPattern(`1\s*차\s*발\s*행\s*가\s*액`)
	reTieredPriceStop      = event.LazyPattern(`[12]\s*차\s*발\s*행\s*가\s*액|` + plannedPriceStopPat)
	reWsSkippedPriceColHdr = event.LazyPattern(`액\s*면\s*가(?:\s*액)?|[12]\s*차\s*발\s*행\s*가\s*액`)
	reRightsTabOrSpace     = event.LazyPattern(`(?:\t+|\s{2,})`)
	reRightsCmpRowLabel    = event.LazyPattern(`^(?:[0-9]{1,2}\s*[.\)]\s*|[가-하]\s*[.\)]\s*)?(?:신\s*주\s*의\s*(?:종\s*류\s*와\s*)?수|증\s*자\s*방\s*식|확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|신\s*주\s*예\s*정\s*발\s*행\s*가(?:\s*액)?|신\s*주\s*발\s*행\s*가(?:\s*액)?|1\s*주\s*당\s*발\s*행\s*가(?:\s*액)?|신\s*주\s*배\s*정\s*기\s*준\s*일|1\s*주\s*당\s*신\s*주\s*배\s*정\s*주\s*식\s*수|할\s*인\s*율)(?:\s*\([^)]{0,20}\))*`)
	reRightsSingleYMD      = event.LazyPattern(`(?:` + rightsYmdPat + `|미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-)`)
	reRightsCmpValueTok    = event.LazyPattern(`(?:미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]+(?:\.[0-9]+)?)\s*\)?\s*(?:원|주|%)?`)
	reLeadingPriceClass    = event.LazyPattern(`^(?:[\s:|·•-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\)|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?)+`)

	rightsWithdrawalPhrases = []string{
		"유상증자 철회",
		"유상증자철회",
		"유상증자결정을 철회",
		"유상증자 결정 철회",
		"유상증자결정 철회",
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

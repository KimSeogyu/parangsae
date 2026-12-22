package rights

import "regexp"

const rightsYmdPat = `(20[0-9]{2})\s*(?:년|\.|/|-)\s*([0-9]{1,2})\s*(?:월|\.|/|-)\s*([0-9]{1,2})\s*(?:일|\.)?`

var (
	reMethodHeader        = regexp.MustCompile(`증\s*자\s*방\s*식`)
	reMethodShareholder   = regexp.MustCompile(`주\s*주\s*배\s*정\s*후\s*실\s*권\s*주\s*일\s*반\s*공\s*모|주\s*주\s*배\s*정(?:\s*증\s*자)?|주\s*주\s*우\s*선\s*공\s*모`)
	reMethodThirdParty    = regexp.MustCompile(`제\s*3\s*자\s*배\s*정(?:\s*증\s*자)?`)
	reMethodGeneralPublic = regexp.MustCompile(`일\s*반\s*공\s*모(?:\s*증\s*자)?`)

	reNewSharesHeader    = regexp.MustCompile(`신\s*주\s*의\s*(?:종\s*류\s*와\s*)?수`)
	reNewSharesStopBound = regexp.MustCompile(`액\s*면\s*가\s*액|증\s*자\s*전|자\s*금\s*조\s*달|증\s*자\s*방\s*식|(?:신\s*주\s*|예\s*정\s*|확\s*정\s*)?발\s*행\s*가(?:\s*액)?|신\s*주\s*배\s*정\s*기\s*준\s*일`)
	reTwoColSharesBlock  = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])+(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:[ \t:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*\r?\n(?:[-|: \t]+\r?\n)?(?:[^\n0-9\-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]){0,28}(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?[ \t|]+(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reCommonSharesRow    = regexp.MustCompile(`보\s*통\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reOtherSharesRow     = regexp.MustCompile(`(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?(?:\s*\)|\s*\(\s*주\s*[0-9]*\s*\)|\s*\[\s*주\s*[0-9]*\s*\])*\s*[:|]?\s*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})\s*주?`)
	reInlineNewShares    = regexp.MustCompile(`^(?:[\s:|]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\])*(-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,15})(\s*주)?`)

	reConfirmedPriceHeader = regexp.MustCompile(`확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?`)
	rePlannedPriceHeader   = regexp.MustCompile(`(?:예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|신\s*주\s*예\s*정\s*발\s*행\s*가(?:\s*액)?)`)
	reGenericPriceHeader   = regexp.MustCompile(`(?:신\s*주\s*발\s*행\s*가\s*액|1\s*주\s*당\s*발\s*행\s*가\s*액)`)
	rePriceSkipTail        = regexp.MustCompile(`^\s*(?:산\s*정|결\s*정|에\s*관\s*한)`)
	reConfirmedPriceStop   = regexp.MustCompile(`예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|확\s*정\s*예\s*정\s*일|기\s*준\s*주\s*가|액\s*면\s*가\s*액|신\s*주\s*배\s*정|산\s*정\s*방\s*법|청\s*약\s*기\s*일|납\s*입\s*기\s*일`)
	rePlannedPriceStop     = regexp.MustCompile(`확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|확\s*정\s*예\s*정\s*일|기\s*준\s*주\s*가|액\s*면\s*가\s*액|신\s*주\s*배\s*정|산\s*정\s*방\s*법|청\s*약\s*기\s*일|납\s*입\s*기\s*일`)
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
	reRightsCmpRowLabel    = regexp.MustCompile(`^(?:[0-9]{1,2}\s*[.\)]\s*|[가-하]\s*[.\)]\s*)?(?:신\s*주\s*의\s*(?:종\s*류\s*와\s*)?수|증\s*자\s*방\s*식|확\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|예\s*정\s*(?:신\s*주\s*)?발\s*행\s*가(?:\s*액)?|신\s*주\s*예\s*정\s*발\s*행\s*가(?:\s*액)?|신\s*주\s*발\s*행\s*가(?:\s*액)?|1\s*주\s*당\s*발\s*행\s*가(?:\s*액)?|신\s*주\s*배\s*정\s*기\s*준\s*일|1\s*주\s*당\s*신\s*주\s*배\s*정\s*주\s*식\s*수|할\s*인\s*율)(?:\s*\([^)]{0,20}\))*`)
	reRightsSingleYMD      = regexp.MustCompile(`(?:` + rightsYmdPat + `|미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-)`)
	reRightsCmpValueTok    = regexp.MustCompile(`(?:미\s*확\s*정|미\s*정|해\s*당\s*사\s*항\s*없\s*음|해\s*당\s*없\s*음|없\s*음|-|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]+(?:\.[0-9]+)?)\s*\)?\s*(?:원|주|%)?`)
	reLeadingPriceClass    = regexp.MustCompile(`^(?:[\s:|·•-]|\(\s*주\s*[0-9]*\s*\)|\[\s*주\s*[0-9]*\s*\]|\(\s*(?:단\s*위\s*[:\s]\s*)?원\s*\)|기\s*명\s*식|무\s*기\s*명\s*식|보\s*통\s*주(?:식)?|(?:기\s*타|종\s*류|우\s*선)\s*주(?:식)?)+`)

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

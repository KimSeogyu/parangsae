package tender

import "strings"

func extractWSOfferTable(afterLines []string, hdr string, wantPreferred bool) multiColOffer {
	lp, lq, ok := wsOfferHeaderLocs(hdr)
	if !ok {
		return multiColOffer{}
	}
	chosenLine := pickWSOfferLine(afterLines, wantPreferred)
	if chosenLine == "" {
		return multiColOffer{}
	}
	stripped := reFootnoteOrPerShare.ReplaceAllString(reLeadingShareClassPrefix.ReplaceAllString(chosenLine, ""), " ")
	toks := reWsOfferCellTok.FindAllString(stripped, -1)
	if len(toks) < 2 {
		return multiColOffer{}
	}
	ranks := wsOfferColumnRanks(hdr, lp, lq)
	if ranks[0] >= len(toks) || ranks[1] >= len(toks) {
		return multiColOffer{}
	}
	px, gotPx := parsePriceCell(toks[ranks[0]])
	qty, gotQty := parseQtyCell(toks[ranks[1]])
	return multiColOffer{price: px, qty: qty, hasPrice: gotPx, hasQty: gotQty}
}

func wsOfferHeaderLocs(hdr string) ([]int, []int, bool) {
	if !strings.Contains(hdr, "격") || !strings.Contains(hdr, "예") {
		return nil, nil, false
	}
	lp := reOfferPriceAnchor.FindStringIndex(hdr)
	if lp == nil {
		return nil, nil, false
	}
	lq := reTargetQtyAnchor.FindStringIndex(hdr)
	if lq == nil || reOfferPriceSkipTail.MatchString(hdr[lp[1]:]) {
		return nil, nil, false
	}
	midStart, midEnd := lp[1], lq[0]
	if lq[0] < lp[0] {
		midStart, midEnd = lq[1], lp[0]
	}
	if midEnd < midStart {
		return nil, nil, false
	}
	between := reFootnoteOrPerShare.ReplaceAllString(hdr[midStart:midEnd], " ")
	for k := 0; k < len(between); k++ {
		if between[k] >= '0' && between[k] <= '9' {
			return nil, nil, false
		}
	}
	return lp, lq, true
}

func pickWSOfferLine(afterLines []string, wantPreferred bool) string {
	var commonLine, prefLine, fallbackLine string
	limit := min(len(afterLines), 6)
	for j := 0; j < limit; j++ {
		rowStr := strings.TrimSpace(afterLines[j])
		if rowStr == "" {
			if commonLine != "" || prefLine != "" || fallbackLine != "" {
				break
			}
			continue
		}
		if reRomanSectionHdr.MatchString(rowStr) || rePeriodAnchor.MatchString(rowStr) || reSettleAnchor.MatchString(rowStr) {
			break
		}
		assignWSOfferLine(rowStr, &commonLine, &prefLine, &fallbackLine)
	}
	return selectWSOfferLine(commonLine, prefLine, fallbackLine, wantPreferred)
}

func assignWSOfferLine(rowStr string, com, pref, fb *string) {
	isCom := reCommonKeyword.MatchString(rowStr)
	isPrf := rePrefKeyword.MatchString(rowStr) || strings.Contains(rowStr, "기타주")
	switch {
	case isCom && *com == "":
		*com = rowStr
	case isPrf && *pref == "":
		*pref = rowStr
	case !isCom && !isPrf && *fb == "" && !strings.HasPrefix(rowStr, "합계") && !strings.HasPrefix(rowStr, "총계") && hasPositiveNumberToken(rowStr):
		*fb = rowStr
	}
}

func selectWSOfferLine(com, pref, fb string, wantPreferred bool) string {
	if wantPreferred {
		if pref != "" {
			return pref
		}
		if com == "" {
			return fb
		}
		return ""
	}
	if com != "" {
		return com
	}
	if pref == "" {
		return fb
	}
	return ""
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

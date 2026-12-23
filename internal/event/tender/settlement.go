package tender

import (
	"strings"
	"unicode/utf8"

	"github.com/KimSeogyu/parangsae/internal/event"
)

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
	if !strings.HasPrefix(trimmed, "-") {
		return false
	}
	rest := trimmed[1:]
	return rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\n' || rest[0] == '\r' || rest[0] == ',' || rest[0] == ';' || rest[0] == ')' || rest[0] == '|'
}

func containsUnnegatedCue(s string, cues []string) bool {
	for _, cue := range cues {
		if hasUnnegatedSingleCue(s, cue) {
			return true
		}
	}
	return false
}

func hasUnnegatedSingleCue(s, cue string) bool {
	search := s
	for {
		idx := strings.Index(search, cue)
		if idx < 0 {
			return false
		}
		after := search[idx+len(cue):]
		if !isNegatedSwapCueAfter(after) {
			return true
		}
		search = after
	}
}

var (
	treasurySwapVerbCues  = []string{"교부", "지급", "대체", "이전", "교환", "현물", "배정", "갈음"}
	treasuryRetentionCues = []string{"취득", "소각", "매수", "대상으로", "제외"}
	treasuryPaymentCues   = []string{"현금", "금전", "대금"}
)

func hasSettlementTreasuryOrDeliverySwap(win string) bool {
	return hasUnnegatedTreasurySwap(win) || hasUnnegatedShareDeliverySwap(win)
}

func hasUnnegatedTreasurySwap(win string) bool {
	search := joinWrappedClauseLines(win)
	for {
		idx := strings.Index(search, "자기주식")
		if idx < 0 {
			return false
		}
		after := search[idx+len("자기주식"):]
		if !isNegatedSwapCueAfter(after) && deliversTreasuryShares(after) {
			return true
		}
		search = after
	}
}

func deliversTreasuryShares(after string) bool {
	clause := reTreasuryBesideCash.ReplaceAllString(reParenthetical.ReplaceAllString(after, ""), "")
	if end := reClauseEnd.FindStringIndex(clause); end != nil {
		clause = clause[:end[0]]
	}
	for _, verb := range treasurySwapVerbCues {
		if at := strings.Index(clause, verb); at >= 0 && !keepsTreasuryShares(clause[:at]) {
			return true
		}
	}
	return false
}

func keepsTreasuryShares(lead string) bool {
	if reTreasuryHandedOver.MatchString(lead) {
		return reCashHandedOver.MatchString(lead) ||
			containsAnySubstring(reTenderConsideration.ReplaceAllString(lead, " "), treasuryRetentionCues)
	}
	return containsAnySubstring(lead, treasuryRetentionCues) || containsAnySubstring(lead, treasuryPaymentCues)
}

func hasUnnegatedShareDeliverySwap(win string) bool {
	offset := 0
	for {
		idx := strings.Index(win[offset:], "교부")
		if idx < 0 {
			return false
		}
		pos := offset + idx
		after := win[pos+len("교부"):]
		beforeSnippet := tailRunes(win[:pos], 8)
		isCashDelivery := strings.Contains(beforeSnippet, "현금") || strings.Contains(beforeSnippet, "금전")
		isDocumentDelivery := containsAnySubstring(beforeSnippet, documentDeliveryNouns)
		hasShareContext := containsAnySubstring(beforeSnippet, []string{"주식", "주권", "신주", "보통주", "우선주"})
		if !isCashDelivery && !isDocumentDelivery && hasShareContext && !isNegatedSwapCueAfter(after) {
			return true
		}
		offset = pos + len("교부")
	}
}

func tailRunes(s string, maxRunes int) string {
	start := len(s)
	for range maxRunes {
		if start == 0 {
			break
		}
		_, size := utf8.DecodeLastRuneInString(s[:start])
		start -= size
	}
	return s[start:]
}

func sliceSettlementFieldWindow(tail string, maxRunes int) string {
	win := sliceRunes(tail, maxRunes)
	lines := strings.Split(win, "\n")
	if len(lines) <= 1 {
		return win
	}
	kept := []string{lines[0]}
	for i := 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if reRomanSectionHdr.MatchString(trimmed) ||
			containsAnySubstring(trimmed, []string{"공개매수 목적", "공개매수의 목적", "회사의 연혁", "장래계획"}) {
			break
		}
		kept = append(kept, lines[i])
	}
	return strings.Join(kept, "\n")
}

func dropNegatedCash(text string) string {
	for _, negated := range []*event.Pattern{reNegatedCashMethod, reReplacedCash, reReplacedMoney} {
		text = negated.ReplaceAllString(text, " ")
	}
	return text
}

func detectSettlementMedium(plainText string) (isCash, isShareSwap bool) {
	cleaned := dropNegatedCash(rePriceOrSwapHeading.ReplaceAllString(plainText, " "))
	hasExplicitCash := hasNonFractionalCashCue(cleaned, explicitCashCues) ||
		hasAnchoredNonFractionalCash(cleaned, rePayCellAnchor, 100) ||
		hasAnchoredNonFractionalCash(cleaned, reTenderProceedsAnchor, 100)

	if hasAnchoredShareSwap(cleaned) {
		return hasExplicitCash, true
	}
	if hasExplicitCash || hasNonFractionalCashCue(cleaned, []string{"현금"}) || strings.Contains(cleaned, "원") {
		return true, false
	}
	return false, false
}

func hasAnchoredShareSwap(cleaned string) bool {
	if containsUnnegatedCue(cleaned, globalShareSwapCues) {
		return true
	}
	if hasSettlementSwapAt(cleaned, rePayCellAnchor, 160) || hasSettlementSwapAt(cleaned, reTenderProceedsAnchor, 160) {
		return true
	}
	if hasSwapRatioCue(cleaned) {
		return true
	}
	for _, loc := range reTenderCondAnchor.FindAllStringIndex(cleaned, -1) {
		if containsUnnegatedCue(sliceSettlementFieldWindow(cleaned[loc[1]:], 220), conditionSwapCues) {
			return true
		}
	}
	return false
}

func hasSettlementSwapAt(cleaned string, anchorRe *event.Pattern, winRunes int) bool {
	for _, loc := range anchorRe.FindAllStringIndex(cleaned, -1) {
		win := sliceSettlementFieldWindow(cleaned[loc[1]:], winRunes)
		if containsUnnegatedCue(win, settlementSwapCues) || hasSettlementTreasuryOrDeliverySwap(win) {
			return true
		}
	}
	return false
}

func hasSwapRatioCue(cleaned string) bool {
	for _, loc := range reSwapRatioAnchor.FindAllStringIndex(cleaned, -1) {
		tail := cleaned[loc[1]:]
		if reSwapRatioSkipTail.MatchString(tail) {
			continue
		}
		win := sliceSettlementFieldWindow(tail, 140)
		if containsUnnegatedCue(win, settlementSwapCues) || hasSettlementTreasuryOrDeliverySwap(win) {
			return true
		}
	}
	return false
}

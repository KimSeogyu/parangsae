package tender

import (
	"strings"
	"unicode/utf8"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

var (
	statutoryWithdrawalCues = []string{
		"응모의 취소", "응모를 취소", "청약의 취소", "청약을 취소",
		"응모의 철회", "응모를 철회", "청약의 철회", "청약을 철회",
		"철회권", "언제든지 취소할 수", "언제든지 철회할 수",
	}
	proRataMatchCues = []string{
		"안분비례", "안분 비례", "안분배정", "안분 배정",
		"비례배분", "비례 배분", "안분하여 매수", "비례하여 매수",
	}
	proRataNegatedCues = []string{
		"안분배정하지", "안분 배정하지", "안분배정을 하지",
		"안분비례하지", "안분 비례하지", "비례배분하지", "비례 배분하지",
		"초과하는 경우에도 응모주식수 전부를 매수",
		"초과하는 경우에도 응모한 주식의 전부를 매수",
		"초과하는 경우에도 응모주식 전부를 매수",
		"초과하는 경우에도 응모주식의 전부를 매수",
		"초과하는 경우에도 전부를 매수",
	}
	strictUncondCues = []string{
		"제한 없이 전부 매수", "제한없이 전부 매수",
		"초과 여부와 관계없이 전부", "초과여부와 관계없이 전부",
	}
	buyAllPhraseCues = []string{
		"응모주식수 전부를 매수", "응모한 주식 전부를 매수",
		"응모한 주식의 전부를 매수", "응모주식 전부를 매수",
		"응모주식의 전부를 매수", "응모주식을 전부 매수", "전량 매수",
	}
)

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
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func isStatutoryWithdrawalClause(clause string) bool {
	return containsAnySubstring(clause, statutoryWithdrawalCues)
}

func endsWithClauseTerminator(line string) bool {
	last, _ := utf8.DecodeLastRuneInString(line)
	switch last {
	case '.', '다', '함', '음', '임', ';', ':', '?', '!':
		return true
	}
	return false
}

func joinWrappedClauseLines(txt string) string {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(txt, "\r\n", "\n"), "\r", "\n"), "\n")
	var out strings.Builder
	out.Grow(len(txt))
	continues := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continues = false
			continue
		}
		switch {
		case out.Len() == 0:
		case continues && !strings.Contains(t, "|") && !reWrapHeadingStart.MatchString(t):
			out.WriteByte(' ')
		default:
			out.WriteByte('\n')
		}
		out.WriteString(t)
		continues = !endsWithClauseTerminator(t) && !strings.Contains(t, "|")
	}
	return out.String()
}

func classifyCondition(txt string) ConditionKind {
	clauses := splitClauses(joinWrappedClauseLines(txt))
	var hasCancelCond, hasProRata, hasStrictUncond, hasBuyAllPhrase bool
	previous := ""
	for _, c := range clauses {
		if isStatutoryWithdrawalClause(c) {
			continue
		}
		if isMinCancelClause(c) {
			hasCancelCond = true
		}
		if isProRataClause(previous, c) {
			hasProRata = true
		}
		previous = c
		if !strings.Contains(c, "매수하지") && !reConditionalBuyAllGuard.MatchString(c) {
			hasStrictUncond = hasStrictUncond || containsAnySubstring(c, strictUncondCues)
			hasBuyAllPhrase = hasBuyAllPhrase || isBuyAllClause(c)
		}
	}
	return resolveConditionKind(hasCancelCond, hasProRata, hasStrictUncond || hasBuyAllPhrase)
}

func isProRataClause(previous, c string) bool {
	isShared := containsAnySubstring(c, proRataMatchCues) && !isCoOfferorSplitClause(previous, c)
	return (isShared || reCappedPurchase.MatchString(c)) && !containsAnySubstring(c, proRataNegatedCues)
}

func isCoOfferorSplitClause(previous, c string) bool {
	return reCoOfferorSplit.MatchString(c) && reSeveralOfferors.MatchString(c) &&
		!reOversubscribed.MatchString(c) &&
		(!reOversubscribed.MatchString(previous) || containsAnySubstring(previous, proRataNegatedCues))
}

func dropRefusalOfExcessOnly(c string) string {
	excess := reExcessNotBought.FindStringIndex(c)
	if excess == nil {
		return c
	}
	lead := c[:excess[0]]
	if minimum := reMinThresholdCue.FindStringIndex(lead); minimum != nil && !reAffirmedPurchase.MatchString(lead[minimum[1]:]) {
		return c
	}
	return reExcessNotBought.ReplaceAllString(c, " ")
}

func isMinCancelClause(clause string) bool {
	if !reMinThresholdCue.MatchString(clause) {
		return false
	}
	c := dropRefusalOfExcessOnly(reNegatedFailure.ReplaceAllString(clause, " "))
	if !reMinThresholdCue.MatchString(c) {
		return false
	}
	hasNonPurchase := reNonPurchaseCue.MatchString(c)
	hasCancelOrWithdraw := reCancelOrWithdrawCue.MatchString(c) && !reNegatedWithdrawCancel.MatchString(c)
	evenIfUnderBuyAll := !hasNonPurchase &&
		reEvenIfUnderCue.MatchString(c) &&
		(strings.Contains(c, "전부") || strings.Contains(c, "전량")) &&
		strings.Contains(c, "매수")
	return (hasNonPurchase || hasCancelOrWithdraw) && !evenIfUnderBuyAll
}

func isBuyAllClause(c string) bool {
	if containsAnySubstring(c, buyAllPhraseCues) {
		return true
	}
	if strings.Contains(c, "응모율에 관계없이") && strings.Contains(c, "전부를 매수") {
		return true
	}
	return reEvenIfUnderCue.MatchString(c) && strings.Contains(c, "전부") && strings.Contains(c, "매수")
}

func resolveConditionKind(hasCancelCond, hasProRata, hasBuyAll bool) ConditionKind {
	switch {
	case hasCancelCond:
		return ConditionConditionalMinCancel
	case hasProRata:
		return ConditionPartialProRata
	case hasBuyAll:
		return ConditionUnconditionalFull
	default:
		return ConditionUnknown
	}
}

func detectWasCancelled(reportName, plainText string, tenderedShares, boughtShares fixed.Int128) bool {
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
		if isWithdrawalResultClause(c) || isCancelResultClause(c) {
			return true
		}
	}
	return false
}

func isWithdrawalResultClause(c string) bool {
	if containsAnySubstring(c, negatedWithdrawalCues) {
		return false
	}
	if strings.Contains(c, "공개매수를 철회") && !strings.Contains(c, "공개매수를 철회하지") {
		return true
	}
	if strings.Contains(c, "공개매수의 철회") || strings.Contains(c, "공개매수 철회") {
		return true
	}
	return strings.Contains(c, "공개매수를 취소") && !strings.Contains(c, "공개매수를 취소하지")
}

func isCancelResultClause(c string) bool {
	if containsAnySubstring(c, negatedCancelCues) {
		return false
	}
	if reNonPurchaseCue.MatchString(c) {
		return true
	}
	return containsAnySubstring(c, []string{"불성립", "미달", "미만", "전부 매수하지 아니", "매수하지 않기로"})
}

package tender

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type offerSummary struct {
	target    string
	condition string
	period    string
}

func readOfferSummary(body string) offerSummary {
	loc := reSummaryHeading.FindStringIndex(body)
	if loc == nil {
		return offerSummary{}
	}
	var sum offerSummary
	for line := range strings.SplitSeq(body[loc[1]:], "\n") {
		if reRomanSectionHdr.MatchString(line) {
			break
		}
		sum.absorbRow(line)
	}
	return sum
}

func (s *offerSummary) absorbRow(line string) {
	cells := splitPipeRow(line)
	if len(cells) < 2 {
		return
	}
	switch label := cells[0]; {
	case s.target == "" && reTargetQtyAnchor.MatchString(label):
		s.target = strings.Join(cells[1:], " ")
	case s.condition == "" && reTenderCondAnchor.MatchString(label):
		s.condition = strings.Join(cells[1:], " ")
	case s.period == "" && rePeriodAnchor.MatchString(label):
		s.period = line
	}
}

func (s offerSummary) overrideStatedFields(doc *OfferDoc, body string) {
	if isCash, isShareSwap := s.settlementMedium(); isCash || isShareSwap {
		doc.IsCash = isCash
		doc.IsShareSwap = isShareSwap || (doc.IsShareSwap && hasSettlementSwapAt(body, rePayCellAnchor, 160))
	}
	if target, ok := s.targetForClass(doc.IsPreferred); ok && !target.qty.IsZero() {
		doc.TargetShares = target.qty
		if target.hasPct {
			doc.TargetPctBps = target.pctBps
		}
	}
	if start, end := extractTenderPeriod(s.period); !start.IsZero() {
		doc.StartDate, doc.EndDate = start, end
	}
	if settle := extractSettleDate(s.period); !settle.IsZero() {
		doc.SettleDate = settle
	}
	doc.Condition = s.resolveCondition(doc.Condition, doc.TargetShares)
}

func (s offerSummary) settlementMedium() (isCash, isShareSwap bool) {
	for _, c := range splitClauses(dropNegatedCash(s.condition)) {
		isShareSwap = isShareSwap || containsUnnegatedCue(c, settlementSwapCues) || hasSettlementTreasuryOrDeliverySwap(c)
		isCash = isCash || hasNonFractionalCashCue(c, []string{"현금"})
	}
	return isCash, isShareSwap
}

func (s offerSummary) targetForClass(wantPreferred bool) (targetCell, bool) {
	targetClassRe, otherClassRe := classRegexPair(wantPreferred)
	if sub, ok := extractClassSubWindow(s.target, targetClassRe, otherClassRe); ok {
		return parseTargetCell(sub)
	}
	return parseTargetCell(s.target)
}

func (s offerSummary) resolveCondition(body ConditionKind, target fixed.Int128) ConditionKind {
	stated := classifyCondition(s.condition)
	switch {
	case stated == ConditionConditionalMinCancel || stated == ConditionPartialProRata:
		return stated
	case body == ConditionPartialProRata && s.coversEveryRemainingShare(target):
		return ConditionUnconditionalFull
	default:
		return body
	}
}

func (s offerSummary) coversEveryRemainingShare(target fixed.Int128) bool {
	m := reEveryRemainingShare.FindStringSubmatch(s.condition)
	if m == nil || !strings.Contains(s.condition, "응모율에 관계없이") {
		return false
	}
	remaining, ok := nonNegQtyFromToken(m[1])
	return ok && !remaining.IsZero() && remaining == target
}

package tender

import (
	"strings"
	"testing"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
)

func mustParseOffer(t *testing.T, reportName, plainText string) OfferDoc {
	t.Helper()
	doc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241011000061", RceptDt: "20241011", StockCode: "010130", CorpName: "고려아연", ReportName: reportName, PlainText: plainText})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func offerTableBlock(price, qty string) string {
	return "가. 공개매수 주식 등의 종류별 수량, 가격 및 지급방법\n주식 등의 종류\n매수가격\n매수예정수량\n결제수단\n주권\n주당 " + price + " 원\n" + qty + " 주\n현금 지급\n"
}

func TestAmendmentBlocksNeverYieldPreAmendmentValues(t *testing.T) {
	before, after := offerTableBlock("830,000", "3,726,591"), offerTableBlock("890,000", "4,140,657")
	for name, text := range map[string]string{
		"numbered markers":       "(주4) 정정 전\n" + before + "(주4) 정정 후\n" + after,
		"markers split by lines": "(\n주\n4)\n정정\n전\n" + before + "(\n주\n4)\n정정\n후\n" + after,
		"marker glued to prose":  "해제됩니다주7) 정정 전\n" + before + "주7) 정정 후\n" + after,
		"table then blocks":      "항 목 | 정정사유 | 정 정 전 | 정 정 후\n매수조건 | 변경 | 주4) 정정 전 | 주4) 정정 후\n주4) 정정 전\n" + before + "주4) 정정 후\n" + after,
	} {
		doc := mustParseOffer(t, "[기재정정]공개매수신고서", text)
		if doc.OfferPrice.Ticks() != 890_000*fixed.Scale || doc.TargetShares.WholeInt() != 4_140_657 {
			t.Errorf("%s: px=%d qty=%d, want the 정정 후 table", name, doc.OfferPrice.Ticks()/fixed.Scale, doc.TargetShares.WholeInt())
		}
	}
	unpaired := mustParseOffer(t, "[기재정정]공개매수신고서", "(주4) 정정 전\n"+before)
	if !unpaired.OfferPrice.IsZero() || !unpaired.TargetShares.IsZero() {
		t.Errorf("a filing that carries only the 정정 전 block must stay empty, got px=%d qty=%d", unpaired.OfferPrice.Ticks()/fixed.Scale, unpaired.TargetShares.WholeInt())
	}
}

func TestRestatedBodyMissingFieldFallsBackToAmendedColumnOnly(t *testing.T) {
	text := "정정신고(보고)\n항 목 | 정정요구 여부 | 정정사유 | 정 정 전 | 정 정 후\n- 변동사항은 굵은 파란색으로 표시하였습니다.\n" +
		"매수 가격 | 아니오 | 인상 | 주당 660,000원 | 주당 750,000원\n공개매수기간 | 아니오 | 연장 | 2024. 9.13. - 2024. 10. 4. | 2024. 9.13. - 2024. 10. 6.\n" +
		"주1) 정정 전\n결제일 | 2024년 10월 8일\n주1) 정정 후\n결제일 | 2024년 10월 10일\n" +
		"공 개 매 수 신 고 서\n금융위원회 귀중 | 2024년 9월 13일\n매수예정수량 3,024,881주\n"
	doc := mustParseOffer(t, "[기재정정]공개매수신고서", text)
	if doc.OfferPrice.Ticks() != 750_000*fixed.Scale || doc.EndDate.ISO() != "2024-10-06" || doc.SettleDate.ISO() != "2024-10-10" || doc.TargetShares.WholeInt() != 3_024_881 {
		t.Fatalf("px=%d end=%s settle=%s qty=%d", doc.OfferPrice.Ticks()/fixed.Scale, doc.EndDate.ISO(), doc.SettleDate.ISO(), doc.TargetShares.WholeInt())
	}
}

func TestTargetQuantityCellYieldsMaximum(t *testing.T) {
	for cell, want := range map[string]int64{
		"최소 19,315,214주 최대 25,934,385주":                          25_934_385,
		"최소19,315,214주(발행주식총수의 약 20.35%)최대25,934,385주(약 27.32%)": 25_934_385,
		"2,500,000주(발행주식총수의 25.3%) ~ 3,500,000주(35.5%)":          3_500_000,
		"4,000,000주 (최대 10,971,000주)":                            10_971_000,
		"14,048,218 KDR (최소 예정 수량 3,727,939 KDR)":                14_048_218,
		"최대 3,024,881 주":                                         3_024_881,
		"2 , 595,597주 (발행주식총수의 23.60%)":                          2_595_597,
		"1,000,000(발행주식총수의 5.71%)":                               1_000_000,
	} {
		if got, ok := parseTargetQtyCell(cell); !ok || got.WholeInt() != want {
			t.Errorf("%q: got %d ok=%v, want %d", cell, got.WholeInt(), ok, want)
		}
	}
	if got, ok := parseTargetQtyCell("최소 19,315,214주"); ok {
		t.Errorf("a minimum-only cell is not a target quantity, got %d", got.WholeInt())
	}
}

func TestVerticalTablesUseMaximumTargetQuantity(t *testing.T) {
	offer := extractMultiColOfferTable("주식 등의 종류\n매수가격\n매수예정수량\n결제수단\n주권\n주당 20,000원\n최소 19,315,214주 최대 25,934,385주\n현금 지급\n", false)
	if !offer.hasQty || offer.qty.WholeInt() != 25_934_385 {
		t.Errorf("vertical offer table: got %d", offer.qty.WholeInt())
	}
	minimumOnly := mustParseOffer(t, "공개매수신고서", "주식 등의 종류\n매수가격\n매수예정수량\n결제수단\n주권\n주당 20,000원\n최소 19,315,214주\n현금 지급\n최대매수예정수량 25,934,385주\n")
	if minimumOnly.TargetShares.WholeInt() != 25_934_385 {
		t.Errorf("minimum-only table cell must defer to prose, got %d", minimumOnly.TargetShares.WholeInt())
	}
	result := extractMultiColResultQtys("주식등의 종류\n예정주식수\n응모주식수\n매수주식수\n한국앤컴퍼니 주식회사 기명식 보통주식\n최소19,315,214주(발행주식총수의 약 20.35%)최대25,934,385주(발행주식총수의 약 27.32%)\n8,388,317주\n-\n", false)
	if !result.ok || result.target.WholeInt() != 25_934_385 || result.tendered.WholeInt() != 8_388_317 || !result.bought.IsZero() {
		t.Errorf("vertical result table: %+v", result)
	}
}

func TestVerticalResultTableSelectsShareClassRow(t *testing.T) {
	const header = "주식등의 종류\n예정주식수\n응모주식수\n매수주식수\n"
	const common, preferred = "보통주\n1,000,000주\n800,000주\n800,000주\n", "2우선주\n50,000주\n10,000주\n9,000주\n"
	for _, tc := range []struct {
		text                 string
		wantPreferred        bool
		target, tendered, bt int64
	}{
		{header + common + preferred, false, 1_000_000, 800_000, 800_000},
		{header + common + preferred, true, 50_000, 10_000, 9_000},
		{header + preferred + common, false, 1_000_000, 800_000, 800_000},
		{header + preferred, true, 50_000, 10_000, 9_000},
	} {
		got := extractMultiColResultQtys(tc.text, tc.wantPreferred)
		if !got.ok || got.target.WholeInt() != tc.target || got.tendered.WholeInt() != tc.tendered || got.bought.WholeInt() != tc.bt {
			t.Errorf("wantPreferred=%v: got %+v for %q", tc.wantPreferred, got, tc.text)
		}
	}
	if got := extractMultiColResultQtys(header+common, true); got.ok {
		t.Errorf("a preferred request must not return the common row: %+v", got)
	}
}

func TestTreasuryShareDeliveryIsShareSwap(t *testing.T) {
	for text, wantSwap := range map[string]bool{
		"지급방법 : 공개매수자가 보유한 자기주식(기명식 보통주 1,234,567주)을 응모주주에게 교부합니다.\n공개매수가격 10,000원":    true,
		"지급방법 : 공개매수자가 보유 중인 자기주식 1주당 대상회사 보통주 2주의 비율로 교환\n공개매수가격 10,000원":             true,
		"공개매수대금 17,600,000,000원, 기보유 자기주식 285,013주를 포함한 자기주식 전량 소각을 가정하였으며, 현금 지급합니다.": false,
		"지급방법 : 현금 지급\n공개매수대금은 자기주식 취득금액 한도 내에서 현금으로 지급합니다.":                           false,
	} {
		isCash, isSwap := detectSettlementMedium(text)
		if isSwap != wantSwap || isCash == wantSwap {
			t.Errorf("cash=%v swap=%v, want swap=%v: %s", isCash, isSwap, wantSwap, text)
		}
	}
}

func TestCashSummaryNeverClearsShareDeliveryInPaymentCell(t *testing.T) {
	const summary = "<요약정보>\n공개매수조건 | " + unconditionalSentence + "\nⅣ. 공개매수의 조건\n"
	delivered := mustParseOffer(t, "공개매수신고서", summary+"지급방법 : 공개매수자가 보유한 자기주식(기명식 보통주 1,234,567주)을 응모주주에게 교부합니다.\n")
	if !delivered.IsShareSwap {
		t.Errorf("payment cell delivers treasury shares, got cash=%v swap=%v", delivered.IsCash, delivered.IsShareSwap)
	}
}

func TestNegatedCashMethodIsNotCash(t *testing.T) {
	isCash, isSwap := detectSettlementMedium("공개매수조건 | 기명식 보통주식의 주주에게 현금을 지급하는 '현금매수 방식'이 아닌, 응모주주에게 기명식 보통주식을 발행하여 교부하는 '현물출자 신주발행의 방식'임.")
	if isCash || !isSwap {
		t.Fatalf("cash=%v swap=%v, want a pure share swap", isCash, isSwap)
	}
}

const (
	negatedFailureSentence   = "공개매수자는 공개매수 응모율에 관계없이 공개매수에 응모한 주식의 전부를 매수할 예정이므로 응모주식의 수량이 공개매수 예정주식 수에 미달하여 응모주식 전부를 매수하지 않는다는 의미의 실패는 예정되어 있지 않습니다."
	unconditionalSentence    = "공개매수자는 공개매수 응모율에 관계없이 공개매수에 응모한 주식의 전부를 매수할 예정이며 공개매수대금은 현금으로 지급할 예정입니다."
	coOfferorSplitSentence   = "공개매수자는 사전에 협의한 공개매수 조건에 따라 주식회사 가나안과 주식회사 에이션패션이 공개매수 청약주식을 60% : 40% 비율로 안분하여 매수하며, 단수주가 발생하는 경우 소수점 이하 절상하여 주식회사 가나안이 1주 더 매수할 예정입니다."
	excessNotBoughtSentence  = "공개매수자는 공개매수 기간 중에 공개매수 신청을 받아 최종 확정된 공개매수 응모주식수가 공개매수 예정주식수에 미달하는 경우에는 응모주식수를 모두 매수하고, 공개매수 예정주식수를 초과하는 경우에는 응모주식수에 비례하여 공개매수 예정주식수의 범위 내에서 안분 배정하여 취득할 예정이며 공개매수 예정주식수를 초과하는 응모주식수는 매수하지 않을 예정입니다."
	boilerplateProRata       = "공개매수자는 응모주식수가 매수예정수량을 하회할 경우 전량 매수할 예정이며, 매수예정수량을 초과할 경우 안분비례 매수할 예정입니다."
	genuineMinimumSentence   = "공개매수자는 공개매수에 응모한 주식이 최소 목표 수량인 2,500,000주(발행주식총수의 약 25.3%)에 미달하는 경우, 응모주식 전부를 매수하지 아니하고 최소 2,500,000주(발행주식총수의 약 25.3%) 이상부터 최대 매수 주수인 3,500,000주(발행주식총수의 35.5%) 까지는 응모주식 전부를 매수할 예정입니다."
	belowTargetNotBought     = "공개매수자는 응모증권수가 매수예정수량 3,727,939 KDR을 하회할 경우 응모된 증권 전량을 매수하지 아니할 예정이며, 매수예정수량을 초과할 경우 응모된 증권 전량을 매수할 예정입니다."
	singleOfferorSplit       = "공개매수자는 응모주식을 매수예정수량의 비율대로 안분하여 매수하며, 단수주가 발생하는 경우 소수점 이하 절상하여 1주 더 매수할 예정입니다."
	coOfferorSplitWithExcess = "공개매수자는 응모주식수가 매수예정수량을 초과하는 경우 응모주식수 비율대로 안분하여 매수하며, 단수주가 발생하는 경우 공개매수자가 1주 더 매수할 예정입니다."
)

func TestClassifyConditionReadsRealFilingSentences(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       ConditionKind
	}{
		{"negated failure 006580", negatedFailureSentence + "\n" + unconditionalSentence, ConditionUnconditionalFull},
		{"co-offeror split 005390", negatedFailureSentence + "\n" + coOfferorSplitSentence + "\n" + unconditionalSentence, ConditionUnconditionalFull},
		{"excess not bought 009240", excessNotBoughtSentence, ConditionPartialProRata},
		{"genuine minimum 062860", genuineMinimumSentence, ConditionConditionalMinCancel},
		{"below target 950180", belowTargetNotBought, ConditionConditionalMinCancel},
		{"negated failure beside a genuine minimum", negatedFailureSentence + "\n" + genuineMinimumSentence, ConditionConditionalMinCancel},
		{"split of an excess is pro-rata", unconditionalSentence + "\n" + coOfferorSplitWithExcess, ConditionPartialProRata},
		{"a single offeror's split is pro-rata", unconditionalSentence + "\n" + singleOfferorSplit, ConditionPartialProRata},
		{"boilerplate pro-rata without a summary", unconditionalSentence + "\n" + boilerplateProRata, ConditionPartialProRata},
	} {
		if got := classifyCondition(tc.text); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestRemainingSharesSummaryOverridesProRataOnlyWhenQuantitiesMatch(t *testing.T) {
	const form = "<요약정보>\n매수 예정 수량(비율) | TARGET주(발행주식총수의 38.5%)\n공개매수조건 | 공개매수자는 신고서 제출일 현재 최대주주가 보유하고 있지 않은 대상회사의 주식 전부(3,801,906주, 발행주식총수의 38.5%)에 대해 공개매수 응모율에 관계없이 공개매수에 응모한 주식의 전부를 매수할 예정입니다.\nⅣ. 공개매수의 조건\n"
	matching := strings.ReplaceAll(form, "TARGET", "3,801,906") + boilerplateProRata
	if got := mustParseOffer(t, "공개매수신고서", matching).Condition; got != ConditionUnconditionalFull {
		t.Errorf("offer for every remaining share: got %s", got)
	}
	capped := strings.ReplaceAll(form, "TARGET", "1,000,000") + boilerplateProRata
	if got := mustParseOffer(t, "공개매수신고서", capped).Condition; got != ConditionPartialProRata {
		t.Errorf("offer capped below the remaining shares: got %s", got)
	}
	withMinimum := strings.ReplaceAll(form, "TARGET", "3,801,906") + genuineMinimumSentence
	if got := mustParseOffer(t, "공개매수신고서", withMinimum).Condition; got != ConditionConditionalMinCancel {
		t.Errorf("a minimum in the body outranks the summary: got %s", got)
	}
}

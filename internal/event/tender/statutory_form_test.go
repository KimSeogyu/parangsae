package tender

import (
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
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

func TestVerticalComparisonTableNeverYieldsPreAmendmentValues(t *testing.T) {
	const table = "정정신고(보고)\n3. 정정사항\n항 목\n정정요구ㆍ명령관련 여부\n정정사유\n정 정 전\n정 정 후\n" +
		"<요약정보>매수가격\n아니오\n인상\n매수가격주당 금 육십육만(660,000)원\n매수가격주당 금 칠십오만(750,000)원\n" +
		"공개매수기간\n아니오\n연장\n2024. 9.13. - 2024. 10. 4.(결제일: 2024. 10. 8)\n2024. 9.13. - 2024. 10. 6.(결제일: 2024. 10. 10)\n" +
		"IV. 공개매수의 조건 2. 공개매수의 조건\n아니오\n기재정정\n주1) 정정 전\n주1) 정정 후\n"
	const blocks = "주1) 정정 전\n공개매수가격 660,000원\n결제일 2024년 10월 8일\n주1) 정정 후\n공개매수가격 750,000원\n결제일 2024년 10월 10일\n"
	const restated = "공 개 매 수 신 고 서\n금융위원회 귀중\n매수예정수량 3,024,881주\n"
	for _, tc := range []struct {
		name, text  string
		px          int64
		end, settle string
	}{
		{"table only", table, 0, "0000-00-00", "0000-00-00"},
		{"table then restated body", table + restated, 0, "0000-00-00", "0000-00-00"},
		{"table then blocks", table + blocks, 750_000, "0000-00-00", "2024-10-10"},
		{"table then blocks then restated body", table + blocks + restated, 750_000, "0000-00-00", "2024-10-10"},
		{"table then untitled-addressee body", table + "공개매수신고서\n공개매수가격 750,000원\n결제일 2024년 10월 10일\n", 750_000, "0000-00-00", "2024-10-10"},
	} {
		doc := mustParseOffer(t, "[기재정정]공개매수신고서", tc.text)
		if doc.OfferPrice.Ticks() != tc.px*fixed.Scale || doc.EndDate.ISO() != tc.end || doc.SettleDate.ISO() != tc.settle {
			t.Errorf("%s: px=%d end=%s settle=%s, want px=%d end=%s settle=%s", tc.name, doc.OfferPrice.Ticks()/fixed.Scale, doc.EndDate.ISO(), doc.SettleDate.ISO(), tc.px, tc.end, tc.settle)
		}
	}
}

func TestBlockMarkerGluedToItsOwnContentStillSplitsBlocks(t *testing.T) {
	doc := mustParseOffer(t, "[기재정정]공개매수신고서", "(주1) 정정 전가. 공개매수가격 660,000원\n결제일 2024년 10월 8일\n(주1) 정정 후가. 공개매수가격 750,000원\n결제일 2024년 10월 10일\n공 개 매 수 신 고 서\n금융위원회 귀중\n매수예정수량 3,024,881주\n")
	if doc.OfferPrice.Ticks() != 750_000*fixed.Scale || doc.SettleDate.ISO() != "2024-10-10" {
		t.Fatalf("px=%d settle=%s, want the 정정 후 block", doc.OfferPrice.Ticks()/fixed.Scale, doc.SettleDate.ISO())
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
		"1,000,000주 (최대주주 보유 2,000,000주 제외)":                     1_000_000,
		"1,000,000주(발행주식총수의 최대 30%)":                             1_000_000,
		"최소 1,000,000주, 최대 매수예정수량 : 보통주 3,000,000주":              3_000_000,
	} {
		if got, ok := parseTargetQtyCell(cell); !ok || got.WholeInt() != want {
			t.Errorf("%q: got %d ok=%v, want %d", cell, got.WholeInt(), ok, want)
		}
	}
	if got, ok := parseTargetQtyCell("최소 19,315,214주"); ok {
		t.Errorf("a minimum-only cell is not a target quantity, got %d", got.WholeInt())
	}
	if got, ok := parseTargetQtyCell("최소 1,000,000주 (최대주주 보유 2,000,000주 제외)"); ok {
		t.Errorf("the largest shareholder's holding is not a maximum, got %d", got.WholeInt())
	}
}

func TestLargestShareholderNoteKeepsTargetQuantityAndPercentage(t *testing.T) {
	for _, cell := range []string{
		"최대주주를 제외한 1,000,000주(발행주식총수의 10%)",
		"1,000,000주(발행주식총수의 10%, 최대주주 보유분 제외)",
		"1,000,000주(발행주식총수의 10%, 최대주주 보유 2,000,000주 제외)",
	} {
		got, ok := parseTargetCell(cell)
		if !ok || got.qty.WholeInt() != 1_000_000 || got.pctBps.Int64() != 1_000 {
			t.Errorf("%q: got %d shares %d bps ok=%v, want 1000000 shares 1000 bps", cell, got.qty.WholeInt(), got.pctBps.Int64(), ok)
		}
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

func TestTreasurySharesPaidAsConsiderationAreShareSwap(t *testing.T) {
	const price = "\n공개매수가격 10,000원"
	for text, wantSwap := range map[string]bool{
		"지급방법 : 공개매수자가 보유한 자기주식으로 대금을 지급합니다.":       true,
		"지급방법 : 응모주주에게 자기주식으로 매수대금을 지급":             true,
		"지급방법 : 자기주식(취득가액 100원)을 매수대가로 교부합니다.":      true,
		"지급방법 : 보유 자기주식을 현금 대신 응모주주에게 교부합니다.":       true,
		"결제수단 : 자기주식을 현금에 갈음하여 지급":                  true,
		"결제수단 : 자기주식을 현금에 갈음해 지급":                   true,
		"결제수단 : 현금이 아닌 자기주식 100주를 지급":               true,
		"지급방법 : 자기주식 보통주식 100주로 매수대금을 지급":           true,
		"지급방법 : 자기주식으로 매수대금에 갈음":                    true,
		"지급방법 : 자기주식 등으로 대금을 지급":                    true,
		"지급방법 : 자기주식 공개매수대금은 결제일에 응모주주의 계좌로 지급합니다.": false,
		"지급방법 : 자기주식의 매수대금을 응모주주의 계좌로 지급":           false,
		"지급방법 : 자기주식을 매수하고 그 대금을 지급":                false,
		"지급방법 : 자기주식을 대상으로 한 공개매수대금을 응모주주의 계좌로 지급":  false,
		"지급방법 : 자기주식을 제외한 응모주식에 대하여 현금으로 응모주주에게 지급": false,
	} {
		isCash, isSwap := detectSettlementMedium(text + price)
		if isSwap != wantSwap || isCash == wantSwap {
			t.Errorf("cash=%v swap=%v, want swap=%v: %s", isCash, isSwap, wantSwap, text)
		}
	}
	for _, mixed := range []string{
		"지급방법 : 응모주주에게 자기주식과 현금을 교부합니다.",
		"지급방법 : 자기주식을 현금과 함께 응모주주에게 교부합니다.",
	} {
		if isCash, isSwap := detectSettlementMedium(mixed + price); !isCash || !isSwap {
			t.Errorf("cash=%v swap=%v, want a mixed settlement: %s", isCash, isSwap, mixed)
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
	sharedRefusalSentence    = "응모주식수가 최소 매수예정수량에 미달하는 경우의 응모주식 및 최대 매수예정수량을 초과하는 응모주식은 매수하지 아니합니다."
	targetCompanySplit       = "공개매수자는 공개매수 응모주식을 각 공개매수자의 공개매수 예정 주식등의 수 비율대로 안분하여 매수하며, 단수주가 발생하는 경우 소수점 이하 절상하여 공개매수자 중 대상회사의 최대주주인 한국에프앤비홀딩스 유한회사가 1주 더 매수할 예정입니다."
	splitTail                = " 각 공개매수자의 매수예정수량 비율대로 안분하여 매수하며, 단수주가 발생하는 경우 공개매수자 중 갑이 1주 더 매수할 예정입니다."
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
		{"whole purchase below target 009410", "매수예정주식수에 미달할 경우 전부매수, 초과할 경우 공개매수 신청주식수에 비례하여 안분배정하고 그 초과부분은 매수하지 않음.", ConditionPartialProRata},
		{"co-offeror split naming the target company", unconditionalSentence + "\n" + targetCompanySplit, ConditionUnconditionalFull},
	} {
		if got := classifyCondition(tc.text); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestCapOrMinimumWordingOutranksBuyAllSentence(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       ConditionKind
	}{
		{"minimum and excess share one refusal", sharedRefusalSentence, ConditionConditionalMinCancel},
		{"minimum or excess refused", "응모주식수가 최소 매수예정수량에 미달하거나 매수예정수량을 초과하는 주식은 매수하지 않습니다.", ConditionConditionalMinCancel},
		{"minimum and excess joined by a comma", "응모주식수가 최소 매수예정수량에 미달하는 경우 응모주식 전부를, 최대 매수예정수량을 초과하는 경우 그 초과분을 매수하지 아니할 예정입니다.", ConditionConditionalMinCancel},
		{"excess refused", "공개매수자는 매수예정수량을 초과하는 주식은 매수하지 않을 예정입니다.", ConditionPartialProRata},
		{"excess tenders refused", "매수예정수량을 초과하여 응모된 주식에 대하여는 매수하지 않습니다.", ConditionPartialProRata},
		{"pro-rata split below target, excess refused 009240", "공개매수자는 공개매수에 응모한 주식 수가 매수예정수량을 하회할 경우 공개매수 예정 주식등의 수 비율대로 안분하여 매수할 예정이며, 공개매수에 응모한 주식이 매수예정수량 1,818,182주를 초과하는 경우에는 매수예정수량만큼만 안분비례하여 매수할 예정이며 초과분은 매수하지 않고 공개매수대금은 현금으로 지급할 예정입니다.", ConditionPartialProRata},
		{"whole purchase below target, excess refused", "공개매수자는 응모주식수가 매수예정수량에 미달하는 경우 응모주식 전부를 매수하고, 매수예정수량을 초과하는 주식은 매수하지 않을 예정입니다.", ConditionPartialProRata},
		{"split above target 상회", "매수예정수량을 하회할 경우 전량 매수할 예정이며, 매수예정수량을 상회할 경우" + splitTail, ConditionPartialProRata},
		{"split above target 넘는", "응모주식수가 매수예정수량을 넘는 경우" + splitTail, ConditionPartialProRata},
		{"split above target 많은", "응모주식수가 매수예정수량보다 많은 경우" + splitTail, ConditionPartialProRata},
		{"split above target 웃돌면", "응모주식수가 매수예정수량을 웃돌면" + splitTail, ConditionPartialProRata},
		{"split announced by the previous sentence", "응모주식수가 매수예정수량보다 많은 경우 다음과 같이 매수합니다." + splitTail, ConditionPartialProRata},
	} {
		if got := classifyCondition(unconditionalSentence + "\n" + tc.text); got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
		summary := "<요약정보>\n매수 예정 수량(비율) | 최소 1,000,000주(발행주식총수의 10%) 최대 3,000,000주(발행주식총수의 30%)\n공개매수조건 | " + tc.text + " 그 밖의 경우에는 응모한 주식의 전부를 매수하며, 공개매수대금은 현금으로 지급할 예정입니다.\nⅣ. 공개매수의 조건\n지급방법 : 현금 지급\n"
		if doc := mustParseOffer(t, "공개매수신고서", summary); doc.Condition != tc.want || !doc.IsCash || doc.IsShareSwap {
			t.Errorf("%s: filing parsed as %s cash=%v swap=%v, want %s in cash", tc.name, doc.Condition, doc.IsCash, doc.IsShareSwap, tc.want)
		}
	}
}

func TestSplitAfterAWholePurchaseSentenceStaysUnconditional(t *testing.T) {
	text := "매수예정수량을 초과하는 경우에도 응모주식 전부를 매수할 예정입니다." + splitTail
	if got := classifyCondition(text); got != ConditionUnconditionalFull {
		t.Errorf("got %s, want %s", got, ConditionUnconditionalFull)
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

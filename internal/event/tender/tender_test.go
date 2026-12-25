package tender

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func mustInt128(n int64) fixed.Int128 {
	v, err := fixed.Int128FromInt(n)
	if err != nil {
		panic(err)
	}
	return v
}

func wholeInt64(t testing.TB, v fixed.Int128) int64 {
	t.Helper()
	n, err := v.WholeInt64()
	if err != nil {
		t.Fatalf("WholeInt64(%s): %v", v.String(), err)
	}
	return n
}

func TestParseOfferDocPureFixedPoint(t *testing.T) {
	sample := `공개매수신고서 현금 지급 매수가격 15,000원 매수예정수량 1,000,000주 발행주식총수의 25.5% 공개매수기간 2024년 5월 1일 ~ 2024년 5월 20일 결제일 2024년 5월 22일 응모주식수 전부를 매수합니다`
	doc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240501000001", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "공개매수신고서", PlainText: sample})
	if err != nil {
		t.Fatal(err)
	}
	if !doc.IsCash || doc.IsShareSwap {
		t.Fatalf("expected cash offer: %+v", doc)
	}
	if doc.OfferPrice != mustInt128(15_000) {
		t.Fatalf("offer price got %s", doc.OfferPrice.String())
	}
	if wholeInt64(t, doc.TargetShares) != 1_000_000 {
		t.Fatalf("target shares got %d", wholeInt64(t, doc.TargetShares))
	}
	if doc.TargetPctBps.Int64() != 2550 {
		t.Fatalf("target pct bps got %d want 2550", doc.TargetPctBps.Int64())
	}
	if doc.StartDate.ISO() != "2024-05-01" || doc.EndDate.ISO() != "2024-05-20" || doc.SettleDate.ISO() != "2024-05-22" {
		t.Fatalf("dates mismatch: start=%s end=%s settle=%s", doc.StartDate.ISO(), doc.EndDate.ISO(), doc.SettleDate.ISO())
	}
	if doc.Condition != ConditionUnconditionalFull {
		t.Fatalf("condition got %s", doc.Condition)
	}
	mkt := mustInt128(14_700)
	disc, err := DiscountBps(doc.OfferPrice, mkt)
	if err != nil || disc.Int64() != 204 {
		t.Fatalf("discount bps got %d err=%v", disc.Int64(), err)
	}
	negDisc, err := DiscountBps(mustInt128(10_000), mustInt128(12_500))
	if err != nil || negDisc.Int64() != -2000 {
		t.Fatalf("negative discount bps got %d err=%v", negDisc.Int64(), err)
	}
	if doc.DisclosureFamily() != event.FamilyTender {
		t.Fatalf("unexpected DisclosureFamily: %s", doc.DisclosureFamily())
	}
}

func TestUnconditionalTenderIgnoresStatutoryWithdrawalParValueAndNegatedPreferred(t *testing.T) {
	sample := `공개매수신고서
1. 대상회사의 개요
최근 사업연도 : 2023.01.01 ~ 2023.12.31
자본금 및 주식에 관한 사항 : 1주당 액면가액 500원
발행주식총수 : 보통주식 26,000,000주, 종류주식 400,000주
2. 공개매수할 증권의 종류 및 수량
기명식 보통주식 : 2,450,000주 (발행주식총수의 18.75%)
기명식 종류주식 : 해당사항 없음
3. 공개매수 조건
매수가격(주1) : 1주당 금 66,000원 (현금 지급)
매수예정수량(주1) : 기명식 보통주식 2,450,000주
공개매수기간(주2) : 2024년 8월 13일부터 2024년 9월 2일까지
결제일 : 2024년 9월 4일
4. 매수조건
가. 응모주식수가 매수예정수량에 미달하는 경우에도 응모주식수 전부를 매수합니다.
나. 응모주식수가 매수예정수량을 초과하는 경우에도 안분배정하지 아니하고 응모주식수 전부를 매수합니다.
5. 응모의 취소
공개매수에 응모한 주주는 공개매수기간 종료일 오후 3시 30분까지 언제든지 취소할 수 있습니다 (철회권 보장).`

	doc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240813000123", RceptDt: "20240813", StockCode: "005930", CorpName: "루트로닉테스트", ReportName: "공개매수신고서", PlainText: sample})
	if err != nil {
		t.Fatal(err)
	}
	if doc.OfferPrice != mustInt128(66_000) {
		t.Fatalf("OfferPrice got %s want 66000 (must not capture 500 par value)", doc.OfferPrice.String())
	}
	if wholeInt64(t, doc.TargetShares) != 2_450_000 {
		t.Fatalf("TargetShares got %d want 2450000", wholeInt64(t, doc.TargetShares))
	}
	if doc.TargetPctBps.Int64() != 1875 {
		t.Fatalf("TargetPctBps got %d want 1875", doc.TargetPctBps.Int64())
	}
	if doc.IsPreferred {
		t.Fatalf("IsPreferred must be false when 종류주식 is 해당사항 없음")
	}
	if doc.Condition != ConditionUnconditionalFull {
		t.Fatalf("Condition got %s want %s", doc.Condition, ConditionUnconditionalFull)
	}
	if doc.StartDate.ISO() != "2024-08-13" || doc.EndDate.ISO() != "2024-09-02" {
		t.Fatalf("anchored period got %s..%s want 2024-08-13..2024-09-02", doc.StartDate.ISO(), doc.EndDate.ISO())
	}
	if doc.SettleDate.ISO() != "2024-09-04" {
		t.Fatalf("SettleDate got %s want 2024-09-04", doc.SettleDate.ISO())
	}

	noPriceDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240813000124", RceptDt: "20240813", StockCode: "005930", CorpName: "액면전용", ReportName: "공개매수신고서", PlainText: "1주당 액면가액 500원 최근 사업연도 2023.01.01 ~ 2023.12.31"})
	if err != nil {
		t.Fatal(err)
	}
	if !noPriceDoc.OfferPrice.IsZero() {
		t.Fatalf("unanchored 1주당 액면가액 500원 must not populate OfferPrice, got %s", noPriceDoc.OfferPrice.String())
	}
	if !noPriceDoc.StartDate.IsZero() || !noPriceDoc.EndDate.IsZero() {
		t.Fatalf("unanchored date range must not populate StartDate/EndDate, got %s..%s", noPriceDoc.StartDate.ISO(), noPriceDoc.EndDate.ISO())
	}
}

func TestConditionClassificationProRataAndConditionalMinCancel(t *testing.T) {
	proRataSample := `공개매수신고서
공개매수가격 : 보통주식 1주당 120,000원
공개매수예정수량 : 3,500,000주
공개매수기간 : 2024-02-10 ~ 2024-03-01
가. 응모주식수가 매수예정수량에 미달하는 경우에도 응모주식수 전부를 매수합니다.
나. 응모주식수가 매수예정수량을 초과하는 경우 안분배정(비례배분)하여 매수합니다.
5. 청약의 취소 : 공개매수기간 중 언제든지 취소할 수 있습니다.`

	proDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240210000010", RceptDt: "20240210", StockCode: "041510", CorpName: "에스엠테스트", ReportName: "공개매수신고서", PlainText: proRataSample})
	if err != nil {
		t.Fatal(err)
	}
	if proDoc.Condition != ConditionPartialProRata {
		t.Fatalf("expected ConditionPartialProRata, got %s", proDoc.Condition)
	}
	if proDoc.StartDate.ISO() != "2024-02-10" || proDoc.EndDate.ISO() != "2024-03-01" {
		t.Fatalf("period got %s..%s", proDoc.StartDate.ISO(), proDoc.EndDate.ISO())
	}

	minCancelSample := `[기재정정]공개매수신고서
최초 신고서 접수번호 : 20240913000011
1차 정정신고서 접수번호 : 20240920000015
자체 접수번호 : 20240926000022
공개매수가격 (원) : 기명식 보통주식 830,000
공개매수예정수량 (주) : 4,300,000
매수기간 : 2024/09/13 ～ 2024/10/04
가. 응모주식수가 최소매수예정수량에 미달하는 경우 응모주식 전부를 매수하지 아니합니다.
나. 응모주식수가 최대매수예정수량을 초과하는 경우 안분비례하여 매수합니다.`

	p := Parser{}
	if !p.Matches("[기재정정]공개매수신고서") || !p.Matches("공개매수정정신고서") || !p.Matches("공개매수결과보고서") || !p.Matches("공개매수철회신고서") {
		t.Fatalf("Parser.Matches rejected valid tender report names")
	}
	parsed, err := p.Parse(event.DisclosureInput{RceptNo: "20240926000022", RceptDt: "20240926", StockCode: "010130", CorpName: "고려아연테스트", ReportName: "공개매수정정신고서", PlainText: minCancelSample})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Supersedes != "20240920000015" {
		t.Fatalf("Supersedes got %q want immediate parent 20240920000015", parsed.Supersedes)
	}
	minDoc, ok := parsed.Detail.(OfferDoc)
	if !ok {
		t.Fatalf("expected OfferDoc detail, got %T", parsed.Detail)
	}
	if !minDoc.IsAmendment {
		t.Fatalf("expected IsAmendment=true for 공개매수정정신고서")
	}
	if minDoc.Condition != ConditionConditionalMinCancel {
		t.Fatalf("expected ConditionConditionalMinCancel, got %s", minDoc.Condition)
	}
	if minDoc.OfferPrice != mustInt128(830_000) || wholeInt64(t, minDoc.TargetShares) != 4_300_000 {
		t.Fatalf("price/qty mismatch: price=%s qty=%d", minDoc.OfferPrice.String(), wholeInt64(t, minDoc.TargetShares))
	}
	if minDoc.StartDate.ISO() != "2024-09-13" || minDoc.EndDate.ISO() != "2024-10-04" {
		t.Fatalf("period got %s..%s", minDoc.StartDate.ISO(), minDoc.EndDate.ISO())
	}
}

func TestIsPreferredDetectionAndStrictCalendarDates(t *testing.T) {
	prefByCode, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240601000001", RceptDt: "20240601", StockCode: "005935", CorpName: "삼성우", ReportName: "공개매수신고서", PlainText: "매수가격 55,000원"})
	if err != nil || !prefByCode.IsPreferred {
		t.Fatalf("expected IsPreferred=true for 005935, got %v err=%v", prefByCode.IsPreferred, err)
	}
	prefByAlphaCode, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240601000002", RceptDt: "20240601", StockCode: "00088K", CorpName: "한화3우B", ReportName: "공개매수신고서", PlainText: "매수가격 15,000원"})
	if err != nil || !prefByAlphaCode.IsPreferred {
		t.Fatalf("expected IsPreferred=true for 00088K, got %v err=%v", prefByAlphaCode.IsPreferred, err)
	}
	prefByText, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240601000003", RceptDt: "20240601", StockCode: "005930", CorpName: "테스트", ReportName: "공개매수신고서", PlainText: "공개매수 대상 : 종류주식 500,000주 매수가격 40,000원"})
	if err != nil || !prefByText.IsPreferred {
		t.Fatalf("expected IsPreferred=true for positive 종류주식 500,000주, got %v err=%v", prefByText.IsPreferred, err)
	}
	negZeroJu, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240601000004", RceptDt: "20240601", StockCode: "005930", CorpName: "테스트", ReportName: "공개매수신고서", PlainText: "보통주식 1,000,000주\n종류주식 : 0주\n우선주 : -"})
	if err != nil || negZeroJu.IsPreferred {
		t.Fatalf("expected IsPreferred=false when 종류주식 0주 and 우선주 -, got %v err=%v", negZeroJu.IsPreferred, err)
	}

	dotRange, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240601000007", RceptDt: "20240601", StockCode: "005930", CorpName: "테스트", ReportName: "[첨부정정]공개매수신고서", PlainText: "매수기간 : 2024.6.1 ∼ 2024.6.20"})
	if err != nil || !dotRange.IsAmendment || dotRange.StartDate.ISO() != "2024-06-01" || dotRange.EndDate.ISO() != "2024-06-20" {
		t.Fatalf("dot range / 첨부정정 mismatch: %+v err=%v", dotRange, err)
	}

	badFeb31, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240201000005", RceptDt: "20240201", StockCode: "005930", CorpName: "테스트", ReportName: "공개매수신고서", PlainText: "공개매수기간 : 2024년 2월 31일 ~ 2024년 3월 15일 결제일 2024-04-31"})
	if err != nil {
		t.Fatal(err)
	}
	if !badFeb31.StartDate.IsZero() || !badFeb31.EndDate.IsZero() || !badFeb31.SettleDate.IsZero() {
		t.Fatalf("invalid calendar dates Feb 31 / Apr 31 must be rejected, got start=%s end=%s settle=%s",
			badFeb31.StartDate.ISO(), badFeb31.EndDate.ISO(), badFeb31.SettleDate.ISO())
	}

	invertedDates, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240501000006", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "공개매수신고서", PlainText: "공개매수기간 : 2024-05-20 - 2024-05-01"})
	if err != nil {
		t.Fatal(err)
	}
	if !invertedDates.StartDate.IsZero() || !invertedDates.EndDate.IsZero() {
		t.Fatalf("EndDate < StartDate must be rejected, got %s..%s", invertedDates.StartDate.ISO(), invertedDates.EndDate.ISO())
	}
}

func TestParseResultDocNormalMultiColumnAndCancelledWithdrawn(t *testing.T) {
	p := Parser{}
	resultText := `공개매수결과보고서
최초 공개매수신고서 접수번호 : 20240813000123
1. 공개매수 조건 및 결과
매수가격(주1) : 1주당 66,000원
매수예정수량 : 기명식 보통주식 2,450,000주
응모주식수(주2) : 기명식 보통주식 2,310,500주
매수주식수 : 기명식 보통주식 2,310,500주
(참고: 응모의 취소는 공개매수기간 중 언제든지 취소할 수 있었습니다.)`

	parsedRes, err := p.Parse(event.DisclosureInput{RceptNo: "20240905000456", RceptDt: "20240905", StockCode: "005930", CorpName: "루트로닉테스트", ReportName: "공개매수결과보고서", PlainText: resultText})
	if err != nil {
		t.Fatal(err)
	}
	if parsedRes.Family != event.FamilyTender || parsedRes.Supersedes != "20240813000123" {
		t.Fatalf("unexpected ParsedDisclosure header: %+v", parsedRes)
	}
	resDoc, ok := parsedRes.Detail.(ResultDoc)
	if !ok {
		t.Fatalf("expected ResultDoc detail, got %T", parsedRes.Detail)
	}
	if resDoc.CorpName != "루트로닉테스트" || resDoc.ReportName != "공개매수결과보고서" || resDoc.IsAmendment {
		t.Fatalf("ResultDoc metadata mismatch: %+v", resDoc)
	}
	if resDoc.OfferPrice != mustInt128(66_000) ||
		wholeInt64(t, resDoc.TargetShares) != 2_450_000 ||
		wholeInt64(t, resDoc.TenderedShares) != 2_310_500 ||
		wholeInt64(t, resDoc.BoughtShares) != 2_310_500 ||
		resDoc.WasCancelled {
		t.Fatalf("unexpected normal ResultDoc values: %+v", resDoc)
	}

	multiColResult := `공개매수결과보고서
매수가격 : 50,000원
주식의 종류 매수예정수량(주) 응모주식수(주) 매수주식수(주)
기명식 보통주식 1,000,000 1,250,000 980,000`
	colDoc, err := ParseResultDoc(event.DisclosureInput{RceptNo: "20240910000111", RceptDt: "20240910", StockCode: "005930", CorpName: "컬럼테스트", ReportName: "공개매수결과보고서", PlainText: multiColResult})
	if err != nil {
		t.Fatal(err)
	}
	if wholeInt64(t, colDoc.TargetShares) != 1_000_000 || wholeInt64(t, colDoc.TenderedShares) != 1_250_000 || wholeInt64(t, colDoc.BoughtShares) != 980_000 || colDoc.WasCancelled {
		t.Fatalf("multi-column ResultDoc mismatch: %+v", colDoc)
	}

	withdrawText := `[기재정정]공개매수철회신고서
원신고서 접수번호 : 20240913000011
매수가격 : 1주당 75,000원
매수예정수량 : 1,500,000주
청약주식수 : 420,000주
취득주식수 : 0주
최소매수예정수량 미달로 인하여 본건 공개매수를 철회하며 불성립되었습니다.`

	parsedWithdraw, err := p.Parse(event.DisclosureInput{RceptNo: "20241007000789", RceptDt: "20241007", StockCode: "005930", CorpName: "철회테스트", ReportName: "[기재정정]공개매수철회신고서", PlainText: withdrawText})
	if err != nil {
		t.Fatal(err)
	}
	if parsedWithdraw.Supersedes != "20240913000011" {
		t.Fatalf("Supersedes got %q want 20240913000011", parsedWithdraw.Supersedes)
	}
	wDoc, ok := parsedWithdraw.Detail.(ResultDoc)
	if !ok {
		t.Fatalf("expected ResultDoc detail on withdrawal, got %T", parsedWithdraw.Detail)
	}
	if !wDoc.WasCancelled || !wDoc.IsAmendment {
		t.Fatalf("expected WasCancelled=true and IsAmendment=true, got %+v", wDoc)
	}
	if wholeInt64(t, wDoc.TenderedShares) != 420_000 || !wDoc.BoughtShares.IsZero() {
		t.Fatalf("expected TenderedShares=420000 BoughtShares=0, got %+v", wDoc)
	}
}

func TestReal2024FSSOpenDARTCashTendersShareSwapsAndAttachmentExclusions(t *testing.T) {
	p := Parser{}
	for _, attachName := range []string{
		"[첨부정정]공개매수신고서",
		"[첨부정정]공개매수정정신고서",
		"[첨부정정]공개매수결과보고서",
		"[첨부정정]공개매수철회신고서",
	} {
		if p.Matches(attachName) {
			t.Fatalf("Parser.Matches must reject attachment-only amendment %q", attachName)
		}
	}

	hyundaiEzwell := `공개매수신고서
I. 공개매수자 및 특별관계자에 관한 사항
회사의 연혁
(2023.03.24) - 현물출자 유상증자로 인한 타법인 주식 취득
III. 공개매수 조건
가. 공개매수가격 : 기명식 보통주식 1주당 7,000원
나. 공개매수가격 또는 교환비율의 산정근거
본 공개매수가격은 기준일 전 거래량가중평균주가를 고려하여 산정하였습니다.
교환비율 : 해당사항 없음
공개매수대금의 지급방법 : 현금 지급
공개매수예정수량 : 3,562,158주 (발행주식총수의 15.00%)
공개매수기간 : 2024년 11월 11일부터 2024년 12월 02일까지
결제일 : 2024년 12월 04일
응모주식수 전부를 매수합니다.`

	ezDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241111000001", RceptDt: "20241111", StockCode: "090850", CorpName: "현대이지웰", ReportName: "공개매수신고서", PlainText: hyundaiEzwell})
	if err != nil {
		t.Fatal(err)
	}
	if !ezDoc.IsCash || ezDoc.IsShareSwap {
		t.Fatalf("090850 현대이지웰 cash tender misclassified as share swap: IsCash=%v IsShareSwap=%v", ezDoc.IsCash, ezDoc.IsShareSwap)
	}
	if ezDoc.OfferPrice != mustInt128(7_000) || wholeInt64(t, ezDoc.TargetShares) != 3_562_158 {
		t.Fatalf("090850 price/qty mismatch: %+v", ezDoc)
	}
	if ezDoc.Condition != ConditionUnconditionalFull {
		t.Fatalf("090850 condition got %s", ezDoc.Condition)
	}

	shinsungTongsang := `공개매수신고서
1. 공개매수의 목적 및 장래계획
향후 관련 법령이 허용하는 절차에 따라 현금교부형 포괄적 주식교환 등을 검토할 수 있습니다.
2. 공개매수 조건
가. 공개매수가격 : 기명식 보통주식 1주당 2,300원
결제수단 : 현금
나. 공개매수가격 또는 교환비율의 산정근거
매수가격 또는 교환비율의 산정내역은 아래와 같습니다.
공개매수예정수량 : 31,644,219주
공개매수기간 : 2024년 06월 21일 ~ 2024년 07월 22일
결제예정일 : 2024년 07월 24일
공개매수 응모율에 관계없이 공개매수에 응모한 주식의 전부를 매수할 예정입니다.`

	ssDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240621000001", RceptDt: "20240621", StockCode: "005390", CorpName: "신성통상", ReportName: "공개매수신고서", PlainText: shinsungTongsang})
	if err != nil {
		t.Fatal(err)
	}
	if !ssDoc.IsCash || ssDoc.IsShareSwap {
		t.Fatalf("005390 신성통상 cash tender misclassified: IsCash=%v IsShareSwap=%v", ssDoc.IsCash, ssDoc.IsShareSwap)
	}
	if ssDoc.Condition != ConditionUnconditionalFull {
		t.Fatalf("005390 신성통상 expected ConditionUnconditionalFull, got %s", ssDoc.Condition)
	}

	if got := classifyCondition("응모주식의 전부를 매수할 예정입니다."); got != ConditionUnconditionalFull {
		t.Fatalf("응모주식의 전부를 매수 expected UNCONDITIONAL_FULL, got %s", got)
	}
	if got := classifyCondition("공개매수 응모율에 관계없이 응모 물량 전부를 매수합니다."); got != ConditionUnconditionalFull {
		t.Fatalf("응모율에 관계없이 + 전부를 매수 expected UNCONDITIONAL_FULL, got %s", got)
	}

	winsTechnet := `공개매수신고서
공개매수 조건
매수가격 : 1주당 13,500원 (현금 지급)
나. 공개매수가격 또는 교환비율의 산정근거
매수예정수량 : 1,365,400주
공개매수기간 2024년 11월 05일부터 - 2024년 11월 24일까지(결제일 : 2024년 11월 27일)
응모한 주식의 전부를 매수합니다.`

	wtDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241105000016", RceptDt: "20241105", StockCode: "136540", CorpName: "윈스테크넷", ReportName: "공개매수신고서", PlainText: winsTechnet})
	if err != nil {
		t.Fatal(err)
	}
	if !wtDoc.IsCash || wtDoc.IsShareSwap {
		t.Fatalf("136540 윈스테크넷 expected cash offer, got IsCash=%v IsShareSwap=%v", wtDoc.IsCash, wtDoc.IsShareSwap)
	}
	if wtDoc.StartDate.ISO() != "2024-11-05" || wtDoc.EndDate.ISO() != "2024-11-24" || wtDoc.SettleDate.ISO() != "2024-11-27" {
		t.Fatalf("136540 윈스테크넷 dates got start=%s end=%s settle=%s", wtDoc.StartDate.ISO(), wtDoc.EndDate.ISO(), wtDoc.SettleDate.ISO())
	}

	shareSwapWithFractionalCash := `공개매수신고서
공개매수 조건
공개매수가격 : 1주당 15,000원
공개매수대금의 지급방법 : 공개매수자의 기명식 보통주식을 신주 발행하여 교부(현물출자)하며, 1주 미만의 단수주에 대하여는 현금으로 지급합니다.
나. 공개매수가격 또는 교환비율의 산정근거
공개매수기간 : 2024년 09월 01일부터 2024년 09월 20일까지`

	swapDoc1, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240901000010", RceptDt: "20240901", StockCode: "005930", CorpName: "지주사현물출자", ReportName: "공개매수신고서", PlainText: shareSwapWithFractionalCash})
	if err != nil {
		t.Fatal(err)
	}
	if !swapDoc1.IsShareSwap || swapDoc1.IsCash {
		t.Fatalf("expected share-swap tender with fractional-share cash to set IsShareSwap=true IsCash=false, got IsCash=%v IsShareSwap=%v", swapDoc1.IsCash, swapDoc1.IsShareSwap)
	}

	for _, swapSample := range []string{
		"공개매수신고서 결제수단 : 주식교환 매수가격 20,000원 공개매수기간 2024-10-01 ~ 2024-10-20",
		"공개매수신고서 유상증자 신주 교부 매수가격 18,000원",
		"공개매수신고서 공개매수조건 : 현물출자 매수가격 18,000원",
	} {
		sd, sErr := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241001000001", RceptDt: "20241001", StockCode: "005930", CorpName: "교환테스트", ReportName: "공개매수신고서", PlainText: swapSample})
		if sErr != nil {
			t.Fatal(sErr)
		}
		if !sd.IsShareSwap || sd.IsCash {
			t.Fatalf("expected IsShareSwap=true IsCash=false for %q, got IsCash=%v IsShareSwap=%v", swapSample, sd.IsCash, sd.IsShareSwap)
		}
	}
}

func TestAmendmentComparisonTableAndStandaloneAfterColumn(t *testing.T) {
	p := Parser{}
	fullAmended := `공개매수정정신고서
정정신고(보고)
최초 신고서 접수번호 : 20240913000011
정정사항
항목 | 정정전 | 정정후
공개매수가격 | 1주당 660,000원 | 1주당 750,000원
매수예정수량 | 보통주식 3,024,881주 | 보통주식 3,623,075주
공개매수기간 | 2024-09-13 ~ 2024-10-04 | 2024-09-13 ~ 2024-10-14
결제일 | 2024-10-08 | 2024-10-16

I. 공개매수할 증권에 관한 사항
1. 공개매수 조건
공개매수가격 : 기명식 보통주식 1주당 750,000원
공개매수대금의 지급방법 : 현금 지급
매수예정수량 : 기명식 보통주식 3,623,075주 (발행주식총수의 17.50%)
공개매수기간 : 2024-09-13 ~ 2024-10-14
결제일 : 2024-10-16
응모주식수 전부를 매수합니다.`

	parsed, err := p.Parse(event.DisclosureInput{RceptNo: "20241004000099", RceptDt: "20241004", StockCode: "010130", CorpName: "고려아연정정", ReportName: "공개매수정정신고서", PlainText: fullAmended})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Supersedes != "20240913000011" {
		t.Fatalf("Supersedes got %q want 20240913000011", parsed.Supersedes)
	}
	doc, ok := parsed.Detail.(OfferDoc)
	if !ok {
		t.Fatalf("expected OfferDoc, got %T", parsed.Detail)
	}
	if doc.OfferPrice != mustInt128(750_000) {
		t.Fatalf("OfferPrice got %s want 750000", doc.OfferPrice.String())
	}
	if wholeInt64(t, doc.TargetShares) != 3_623_075 {
		t.Fatalf("TargetShares got %d want 3623075", wholeInt64(t, doc.TargetShares))
	}
	if doc.StartDate.ISO() != "2024-09-13" || doc.EndDate.ISO() != "2024-10-14" {
		t.Fatalf("period got %s..%s want 2024-09-13..2024-10-14", doc.StartDate.ISO(), doc.EndDate.ISO())
	}
	if doc.SettleDate.ISO() != "2024-10-16" {
		t.Fatalf("SettleDate got %s want 2024-10-16", doc.SettleDate.ISO())
	}

	standaloneTable := `공개매수정정신고서
정정사항
항목 | 정정전 | 정정후
공개매수가격 | 1주당 660,000원 | 1주당 750,000원
매수예정수량 | 보통주식 3,024,881주 | 보통주식 3,623,075주
공개매수기간 | 2024-09-13 ~ 2024-10-04 | 2024-09-13 ~ 2024-10-14
결제일 | 2024-10-08 | 2024-10-16`

	sDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241004000100", RceptDt: "20241004", StockCode: "010130", CorpName: "단독정정표", ReportName: "공개매수정정신고서", PlainText: standaloneTable})
	if err != nil {
		t.Fatal(err)
	}
	if sDoc.OfferPrice != mustInt128(750_000) ||
		wholeInt64(t, sDoc.TargetShares) != 3_623_075 ||
		sDoc.StartDate.ISO() != "2024-09-13" ||
		sDoc.EndDate.ISO() != "2024-10-14" ||
		sDoc.SettleDate.ISO() != "2024-10-16" {
		t.Fatalf("standalone 정정후 extraction mismatch: %+v", sDoc)
	}

	spaceStandalone := `공개매수정정신고서
정정사항
항목 정정전 정정후
공개매수가격 1주당 660,000원 1주당 750,000원
매수예정수량 보통주식 3,024,881주 보통주식 3,623,075주
공개매수기간 2024-09-13 ~ 2024-10-04 2024-09-13 ~ 2024-10-14
결제일 2024-10-08 2024-10-16`

	spDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241004000101", RceptDt: "20241004", StockCode: "010130", CorpName: "공백정정표", ReportName: "공개매수정정신고서", PlainText: spaceStandalone})
	if err != nil {
		t.Fatal(err)
	}
	if spDoc.OfferPrice != mustInt128(750_000) ||
		wholeInt64(t, spDoc.TargetShares) != 3_623_075 ||
		spDoc.EndDate.ISO() != "2024-10-14" ||
		spDoc.SettleDate.ISO() != "2024-10-16" {
		t.Fatalf("space-delimited standalone 정정후 extraction mismatch: %+v", spDoc)
	}

	bodyOmittedSettle := `[기재정정]공개매수신고서
정정사항
항목 | 정정전 | 정정후
공개매수가격 | 660,000원 | 750,000원
결제일 | 2024-10-08 | 2024-10-16
【 본 문 】
공개매수가격 : 750,000원
매수예정수량 : 3,623,075주
공개매수기간 : 2024-09-13 ~ 2024-10-14`

	omDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241004000102", RceptDt: "20241004", StockCode: "010130", CorpName: "본문누락폴백", ReportName: "[기재정정]공개매수신고서", PlainText: bodyOmittedSettle})
	if err != nil {
		t.Fatal(err)
	}
	if omDoc.OfferPrice != mustInt128(750_000) || omDoc.SettleDate.ISO() != "2024-10-16" {
		t.Fatalf("fallback from 정정후 failed: %+v", omDoc)
	}

	amendedResult := `[기재정정]공개매수결과보고서
정정사항
항목 | 정정전 | 정정후
응모주식수 | 2,100,000주 | 2,310,500주
매수주식수 | 2,100,000주 | 2,310,500주
1. 공개매수 결과
매수가격 : 66,000원
매수예정수량 : 2,450,000주
응모주식수 : 2,310,500주
매수주식수 : 2,310,500주`

	arDoc, err := ParseResultDoc(event.DisclosureInput{RceptNo: "20241018000010", RceptDt: "20241018", StockCode: "005930", CorpName: "결과정정", ReportName: "[기재정정]공개매수결과보고서", PlainText: amendedResult})
	if err != nil {
		t.Fatal(err)
	}
	if wholeInt64(t, arDoc.TenderedShares) != 2_310_500 || wholeInt64(t, arDoc.BoughtShares) != 2_310_500 {
		t.Fatalf("amended ResultDoc picked 정정전 instead of 정정후: %+v", arDoc)
	}
}

func TestKoreaZincHybridConditionTwoClauseAndSettlementMedium(t *testing.T) {
	kzHybrid := `(i) 최소 매수예정수량 미만일 경우 응모한 주식 전량을 매수하지 아니하고, (ii) 최소 매수예정수량 이상 최대 매수예정수량 이하일 경우 응모한 주식 전부를 매수하며, (iii) 최대 매수예정수량을 초과하는 경우 안분비례하여 매수합니다.`
	if got := classifyCondition(kzHybrid); got != ConditionConditionalMinCancel {
		t.Fatalf("Korea Zinc hybrid got %s want %s", got, ConditionConditionalMinCancel)
	}

	twoClauseCond := `(i) 최소 매수예정수량 미만일 경우 응모한 주식 전량을 매수하지 아니합니다. (ii) 최소 매수예정수량 이상일 경우 응모한 주식 전부를 매수합니다.`
	if got := classifyCondition(twoClauseCond); got != ConditionConditionalMinCancel {
		t.Fatalf("two-clause conditional got %s want %s", got, ConditionConditionalMinCancel)
	}

	for _, guarded := range []string{
		"최소 매수예정수량 이상일 경우 응모한 주식 전부를 매수합니다.",
		"최소응모수량 이상이면 응모주식 전부를 매수합니다.",
		"최소예정수량 충족 시 전량 매수합니다.",
	} {
		if got := classifyCondition(guarded); got == ConditionUnconditionalFull {
			t.Fatalf("threshold-conditioned buy-all %q must never classify as UNCONDITIONAL_FULL", guarded)
		}
	}

	for _, minCancelClause := range []string{
		"응모주식수가 최소 예정수량에 미달할 경우 본 공개매수를 취소합니다.",
		"최소 응모 수량 미만인 경우 공개매수를 철회합니다.",
		"최소 매수수량 미달 시 불성립됩니다.",
	} {
		if got := classifyCondition(minCancelClause); got != ConditionConditionalMinCancel {
			t.Fatalf("expected CONDITIONAL_MIN_CANCEL for %q, got %s", minCancelClause, got)
		}
	}

	longFracSwap := `공개매수신고서
공개매수가격 : 1주당 25,000원
결제수단 : 주식교환 (다만, 1주 미만의 단수주에 대하여는 공개매수 결제일에 전액 현금으로 지급합니다)
공개매수기간 : 2024-10-01 ~ 2024-10-20`
	swapDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241001000201", RceptDt: "20241001", StockCode: "005930", CorpName: "단수주교환", ReportName: "공개매수신고서", PlainText: longFracSwap})
	if err != nil {
		t.Fatal(err)
	}
	if swapDoc.IsCash || !swapDoc.IsShareSwap {
		t.Fatalf("long fractional-cash share swap got IsCash=%v IsShareSwap=%v, want false/true", swapDoc.IsCash, swapDoc.IsShareSwap)
	}

	mixedOffer := `공개매수신고서
공개매수가격 : 1주당 30,000원
결제수단 : 현금 지급(15,000원) 및 주식교환(공개매수자 기명식 보통주식 0.5주 교부, 다만 1주 미만의 단수주에 대하여는 현금으로 지급합니다)
공개매수기간 : 2024-10-01 ~ 2024-10-20`
	mixedDoc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241001000202", RceptDt: "20241001", StockCode: "005930", CorpName: "혼합결제", ReportName: "공개매수신고서", PlainText: mixedOffer})
	if err != nil {
		t.Fatal(err)
	}
	if !mixedDoc.IsCash || !mixedDoc.IsShareSwap {
		t.Fatalf("mixed cash+swap tender got IsCash=%v IsShareSwap=%v, want true/true", mixedDoc.IsCash, mixedDoc.IsShareSwap)
	}

	for _, anchoredSwap := range []string{
		"공개매수신고서 지급방법 : 자기주식 교부 매수가격 20,000원",
		"공개매수신고서 결제수단 : 신주발행 매수가격 20,000원",
		"공개매수신고서 결제수단 : 보통주 교부 매수가격 20,000원",
	} {
		ad, aErr := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241001000203", RceptDt: "20241001", StockCode: "005930", CorpName: "앵커교환", ReportName: "공개매수신고서", PlainText: anchoredSwap})
		if aErr != nil {
			t.Fatal(aErr)
		}
		if ad.IsCash || !ad.IsShareSwap {
			t.Fatalf("anchored swap %q got IsCash=%v IsShareSwap=%v, want false/true", anchoredSwap, ad.IsCash, ad.IsShareSwap)
		}
	}
}

func TestMultiColumnOfferParenthesizedPriceUnconsummatedResultAndDualTranchePreferred(t *testing.T) {
	pipeOffer := `공개매수신고서
주식등의 종류 | 매수가격 | 매수예정수량 | 지급방법
보통주식 | 30,000 원 | 6,000,000주 | 현금 지급
공개매수기간 : 2024-11-01 ~ 2024-11-20`
	d1, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241101000001", RceptDt: "20241101", StockCode: "005930", CorpName: "파이프표", ReportName: "공개매수신고서", PlainText: pipeOffer})
	if err != nil {
		t.Fatal(err)
	}
	if d1.OfferPrice != mustInt128(30_000) || wholeInt64(t, d1.TargetShares) != 6_000_000 || !d1.IsCash || d1.IsShareSwap {
		t.Fatalf("pipeOffer mismatch: %+v", d1)
	}

	unitInHdrOffer := `공개매수신고서
주식등의 종류 | 매수가격(원) | 매수예정수량(주)
보통주식 | 30,000 | 6,000,000`
	d2, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241101000002", RceptDt: "20241101", StockCode: "005930", CorpName: "단위헤더표", ReportName: "공개매수신고서", PlainText: unitInHdrOffer})
	if err != nil {
		t.Fatal(err)
	}
	if d2.OfferPrice != mustInt128(30_000) || wholeInt64(t, d2.TargetShares) != 6_000_000 {
		t.Fatalf("unitInHdrOffer mismatch: %+v", d2)
	}

	wsOffer := `공개매수신고서
주식등의 종류 매수가격(원) 매수예정수량(주) 지급방법
기명식 보통주식 30,000 6,000,000 현금 지급`
	d2ws, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241101000003", RceptDt: "20241101", StockCode: "005930", CorpName: "공백헤더표", ReportName: "공개매수신고서", PlainText: wsOffer})
	if err != nil {
		t.Fatal(err)
	}
	if d2ws.OfferPrice != mustInt128(30_000) || wholeInt64(t, d2ws.TargetShares) != 6_000_000 {
		t.Fatalf("wsOffer mismatch: %+v", d2ws)
	}

	parenPrice := `공개매수신고서
매수가격 : 1주당 금 육십육만(660,000) 원 (직전 영업일 종가 520,000원 대비 26.92% 할증)
매수예정수량 : 2,000,000주`
	d3, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241101000004", RceptDt: "20241101", StockCode: "010130", CorpName: "괄호가격", ReportName: "공개매수신고서", PlainText: parenPrice})
	if err != nil {
		t.Fatal(err)
	}
	if d3.OfferPrice != mustInt128(660_000) {
		t.Fatalf("parenthesized OfferPrice got %s want 660000", d3.OfferPrice.String())
	}

	unconsummatedPipe := `공개매수결과보고서
매수가격 : 75,000원
예정주식 수 | 응모주식 수 | 매수주식 수
1,500,000주 | 420,000주 | -
응모주식수가 최소매수예정수량에 미달하여 불성립`
	r1, err := ParseResultDoc(event.DisclosureInput{RceptNo: "20241125000001", RceptDt: "20241125", StockCode: "005930", CorpName: "불성립결과", ReportName: "공개매수결과보고서", PlainText: unconsummatedPipe})
	if err != nil {
		t.Fatal(err)
	}
	if wholeInt64(t, r1.TargetShares) != 1_500_000 || wholeInt64(t, r1.TenderedShares) != 420_000 || !r1.BoughtShares.IsZero() || !r1.WasCancelled {
		t.Fatalf("unconsummated pipe ResultDoc mismatch: %+v", r1)
	}

	pipeResultNormal := `공개매수결과보고서
매수가격 : 50,000원
예정주식 수(주) | 응모주식 수(주) | 매수주식 수(주)
1,000,000 | 1,250,000 | 980,000`
	r2, err := ParseResultDoc(event.DisclosureInput{RceptNo: "20241125000002", RceptDt: "20241125", StockCode: "005930", CorpName: "파이프결과", ReportName: "공개매수결과보고서", PlainText: pipeResultNormal})
	if err != nil {
		t.Fatal(err)
	}
	if wholeInt64(t, r2.TargetShares) != 1_000_000 || wholeInt64(t, r2.TenderedShares) != 1_250_000 || wholeInt64(t, r2.BoughtShares) != 980_000 || r2.WasCancelled {
		t.Fatalf("pipeResultNormal mismatch: %+v", r2)
	}

	dualTranche := `공개매수신고서
주식등의 종류 | 매수가격(원) | 매수예정수량(주) | 지급방법
우선주식 | 22,000 | 500,000 | 현금 지급
보통주식 | 30,000 | 5,000,000 | 현금 지급`
	commonDual, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241101000005", RceptDt: "20241101", StockCode: "005930", CorpName: "이중트랜치보통", ReportName: "공개매수신고서", PlainText: dualTranche})
	if err != nil {
		t.Fatal(err)
	}
	if commonDual.IsPreferred || commonDual.OfferPrice != mustInt128(30_000) || wholeInt64(t, commonDual.TargetShares) != 5_000_000 {
		t.Fatalf("dual-tranche common 005930 mismatch: %+v", commonDual)
	}
	prefDual, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241101000006", RceptDt: "20241101", StockCode: "005935", CorpName: "이중트랜치우선", ReportName: "공개매수신고서", PlainText: dualTranche})
	if err != nil {
		t.Fatal(err)
	}
	if !prefDual.IsPreferred || prefDual.OfferPrice != mustInt128(22_000) || wholeInt64(t, prefDual.TargetShares) != 500_000 {
		t.Fatalf("dual-tranche preferred 005935 mismatch: %+v", prefDual)
	}

	for _, negPrefText := range []string{
		"공개매수 대상 : 보통주식 1,000,000주 (우선주는 본 공개매수 대상이 아닙니다) 매수가격 30,000원",
		"공개매수 대상 : 기명식 보통주식 1,000,000주 (우선주 제외) 매수가격 30,000원",
		"보통주식 1,000,000주\n종류주식 : 매수하지 아니함\n매수가격 30,000원",
	} {
		nd, nErr := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241101000007", RceptDt: "20241101", StockCode: "005930", CorpName: "부정우선주", ReportName: "공개매수신고서", PlainText: negPrefText})
		if nErr != nil {
			t.Fatal(nErr)
		}
		if nd.IsPreferred {
			t.Fatalf("expected IsPreferred=false for %q, got true", negPrefText)
		}
	}

	parenFollowedByOtherAnchor := `공개매수신고서
매수가격 : 1주당 금 육십육만(660,000) 원 (직전 영업일 종가 520,000원 대비 할증)
비교대상 과거 매수가격 : 520,000원
매수예정수량 : 2,000,000주`
	d4, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241101000008", RceptDt: "20241101", StockCode: "010130", CorpName: "선행괄호우선", ReportName: "공개매수신고서", PlainText: parenFollowedByOtherAnchor})
	if err != nil || d4.OfferPrice != mustInt128(660_000) {
		t.Fatalf("expected first parenthesized 660,000 over later 520,000 anchor, got %+v err=%v", d4, err)
	}

	rowDashResult := `공개매수결과보고서
매수가격 | 75,000원 | 매수예정수량 | 1,500,000주
응모주식수 | 420,000주 | 매수주식수 | -`
	r3, err := ParseResultDoc(event.DisclosureInput{RceptNo: "20241125000003", RceptDt: "20241125", StockCode: "005930", CorpName: "인라인파이프결과", ReportName: "공개매수결과보고서", PlainText: rowDashResult})
	if err != nil {
		t.Fatal(err)
	}
	if r3.OfferPrice != mustInt128(75_000) || wholeInt64(t, r3.TargetShares) != 1_500_000 || wholeInt64(t, r3.TenderedShares) != 420_000 || !r3.BoughtShares.IsZero() || !r3.WasCancelled {
		t.Fatalf("rowDashResult mismatch: %+v", r3)
	}

	mijeongSpaceAmend := `[기재정정]공개매수신고서
정정사항
항목 정정전 정정후
공개매수가격 미정 750,000원
결제일 미정 2024-10-16
공개매수가격 750,000원
매수예정수량 3,623,075주`
	d5, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20241004000109", RceptDt: "20241004", StockCode: "010130", CorpName: "미정정정", ReportName: "[기재정정]공개매수신고서", PlainText: mijeongSpaceAmend})
	if err != nil || d5.OfferPrice != mustInt128(750_000) || d5.SettleDate.ISO() != "2024-10-16" || wholeInt64(t, d5.TargetShares) != 3_623_075 {
		t.Fatalf("mijeongSpaceAmend mismatch: %+v err=%v", d5, err)
	}
}

func TestASTRAR205TenderSupersedesStrictAnchorsAndInitialRivalExclusion(t *testing.T) {
	p := Parser{}

	rivalInitial := `공개매수신고서
1. 공개매수의 목적
대항 공개매수신고서 접수번호 20240913000001 제출에 대응하여 당사 자기주식 공개매수를 개시합니다.
공개매수가격 : 기명식 보통주식 1주당 830,000원 (현금 지급)
공개매수예정수량 : 3,726,591주
공개매수기간 : 2024-10-04 ~ 2024-10-23
결제일 : 2024-10-28
응모주식수 전부를 매수합니다.`
	parsedInitial, err := p.Parse(event.DisclosureInput{RceptNo: "20241004000100", RceptDt: "20241004", StockCode: "010130", CorpName: "고려아연", ReportName: "공개매수신고서", PlainText: rivalInitial})
	if err != nil {
		t.Fatal(err)
	}
	if parsedInitial.Supersedes != "" {
		t.Fatalf("initial rival counter-tender 공개매수신고서 must have empty Supersedes, got %q", parsedInitial.Supersedes)
	}

	amendWithOwnAndRival := `[기재정정]공개매수신고서
최초 신고서 접수번호 : 20240913000040
대항 공개매수 접수번호 20241004000100 가격 인상에 따른 정정
공개매수가격 : 기명식 보통주식 1주당 830,000원 (현금 지급)
공개매수예정수량 : 3,024,881주
공개매수기간 : 2024-09-13 ~ 2024-10-14`
	parsedAmend, err := p.Parse(event.DisclosureInput{RceptNo: "20241011000150", RceptDt: "20241011", StockCode: "010130", CorpName: "한국기업투자홀딩스", ReportName: "[기재정정]공개매수신고서", PlainText: amendWithOwnAndRival})
	if err != nil {
		t.Fatal(err)
	}
	if parsedAmend.Supersedes != "20240913000040" {
		t.Fatalf("amendment must supersede own anchored parent 20240913000040 and ignore rival 20241004000100, got %q", parsedAmend.Supersedes)
	}

	unanchoredAmend := `[기재정정]공개매수신고서
과거 계약번호 20230512000123 참조
공개매수가격 : 50,000원
공개매수예정수량 : 1,000,000주`
	parsedUnanchored, err := p.Parse(event.DisclosureInput{RceptNo: "20241011000151", RceptDt: "20241011", StockCode: "010130", CorpName: "비앵커정정", ReportName: "[기재정정]공개매수신고서", PlainText: unanchoredAmend})
	if err != nil {
		t.Fatal(err)
	}
	if parsedUnanchored.Supersedes != "" {
		t.Fatalf("unanchored 14-digit token in amendment must not populate Supersedes, got %q", parsedUnanchored.Supersedes)
	}
}

func TestClassifyConditionJoinsWrappedClauseLines(t *testing.T) {
	text := "응모주식수가 최소매수예정수량(500,000주)에 미달하는 경우\n공개매수자는 응모된 주식 전량을 매수하지 아니합니다.\n최소매수예정수량 이상인 경우\n응모주식수 전부를 매수합니다."
	if got := classifyCondition(text); got != ConditionConditionalMinCancel {
		t.Fatalf("got %s", got)
	}
}

func TestParseResultDocBoilerplateWithdrawalFieldDoesNotCancelFilledOffer(t *testing.T) {
	text := "공개매수예정수량 1,000,000주\n응모주식수 1,000,000주\n실제매수주식수 1,000,000주\n공개매수의 철회 : 해당사항 없음"
	doc, err := ParseResultDoc(event.DisclosureInput{RceptNo: "20240601000001", RceptDt: "20240601", StockCode: "005930", CorpName: "테스트", ReportName: "공개매수결과보고서", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if wholeInt64(t, doc.BoughtShares) != 1_000_000 || doc.WasCancelled {
		t.Fatalf("filled offer must not be cancelled: %+v", doc)
	}
	doc, err = ParseResultDoc(event.DisclosureInput{RceptNo: "20240601000002", RceptDt: "20240601", StockCode: "005930", CorpName: "테스트", ReportName: "공개매수결과보고서", PlainText: "응모주식수 1,000,000주\n실제매수주식수 1,000,000주\n공개매수를 철회합니다."})
	if err != nil {
		t.Fatal(err)
	}
	if doc.WasCancelled {
		t.Fatalf("body text alone must not cancel a bought offer: %+v", doc)
	}
}

func TestWhitespaceOfferTableSkipsParColumn(t *testing.T) {
	text := "주식의 종류 액면가액 공개매수가격 공개매수예정수량\n보통주식 500 50,000 1,000,000"
	res := extractMultiColOfferTable(text, false)
	if !res.hasPrice || !res.hasQty || res.price != mustInt128(50_000) || wholeInt64(t, res.qty) != 1_000_000 {
		t.Fatalf("got px=%s qty=%d %v %v", res.price.String(), wholeInt64(t, res.qty), res.hasPrice, res.hasQty)
	}
}

func TestAmendmentTableMultilineCellsFoldAfterValue(t *testing.T) {
	text := "정정사항\n항목 정정전 정정후\n공개매수가격 50,000원\n60,000원\n공개매수예정수량 1,000,000주\n1,200,000주"
	doc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240510000002", RceptDt: "20240510", StockCode: "005930", CorpName: "테스트", ReportName: "[기재정정]공개매수신고서", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if doc.OfferPrice != mustInt128(60_000) || wholeInt64(t, doc.TargetShares) != 1_200_000 {
		t.Fatalf("stale 정정전 leaked: px=%s qty=%d", doc.OfferPrice.String(), wholeInt64(t, doc.TargetShares))
	}
}

func TestAmendmentTableUnprojectedComparisonRowStaysInTable(t *testing.T) {
	text := "정정사항\n항목 정정전 정정후\n공개매수가격 50,000원 60,000원\n공개매수 조건 최소매수예정수량 미달 시 전부 매수하지 아니함 응모주식수 전부를 매수함"
	doc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240510000002", RceptDt: "20240510", StockCode: "005930", CorpName: "테스트", ReportName: "[기재정정]공개매수신고서", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if doc.Condition != ConditionUnconditionalFull || doc.OfferPrice != mustInt128(60_000) {
		t.Fatalf("got condition=%s px=%s", doc.Condition, doc.OfferPrice.String())
	}
}

func TestAmendmentPipeTableFollowedByReasonProse(t *testing.T) {
	text := "항목 | 정정전 | 정정후\n공개매수가격 | 50,000원 | 60,000원\nI. 정정사유\n당초 신고서의 공개매수가격 50,000원은 시장 상황을 반영하여 변경함"
	doc, err := ParseOfferDoc(event.DisclosureInput{RceptNo: "20240510000002", RceptDt: "20240510", StockCode: "005930", CorpName: "테스트", ReportName: "[기재정정]공개매수신고서", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if doc.OfferPrice != mustInt128(60_000) {
		t.Fatalf("reason prose overrode 정정후: %s", doc.OfferPrice.String())
	}
}

func TestSettlementMediumIgnoresDocumentDeliveryAndWrappedFractionalCash(t *testing.T) {
	isCash, isSwap := detectSettlementMedium("지급방법 현금 지급 (공개매수설명서 교부 후 응모)")
	if !isCash || isSwap {
		t.Fatalf("설명서 교부 must not imply share swap: cash=%v swap=%v", isCash, isSwap)
	}
	isCash, isSwap = detectSettlementMedium("지급방법 주식으로 교부 (유상증자 신주)\n단, 1주 미만의 단수주가 발생하는 경우\n현금 지급함.")
	if isCash || !isSwap {
		t.Fatalf("wrapped fractional cash: cash=%v swap=%v", isCash, isSwap)
	}
}

func TestMultiColOfferTableSkipsUnitSubHeaderRow(t *testing.T) {
	text := "구분 | 액면가액 | 공개매수가격 | 공개매수예정수량\n(단위: 원, 주) | | |\n기명식 | 500 | 50,000 | 1,000,000"
	res := extractMultiColOfferTable(text, false)
	if !res.hasPrice || !res.hasQty || res.price != mustInt128(50_000) || wholeInt64(t, res.qty) != 1_000_000 {
		t.Fatalf("got px=%s qty=%d %v %v", res.price.String(), wholeInt64(t, res.qty), res.hasPrice, res.hasQty)
	}
}

func TestDetectWasCancelledIgnoresNegatedWithdrawalField(t *testing.T) {
	if detectWasCancelled("공개매수결과보고서", "공개매수의 철회 : 해당사항 없음", fixed.Int128{}, fixed.Int128{}) {
		t.Fatal("negated withdrawal field must not cancel")
	}
	if !detectWasCancelled("공개매수결과보고서", "공개매수를 철회합니다.", fixed.Int128{}, fixed.Int128{}) {
		t.Fatal("explicit withdrawal with nothing bought must cancel")
	}
}

func TestWildOpenDARTTenderBoilerplateAndVerticalTables(t *testing.T) {
	isCash, isSwap := detectSettlementMedium("공개매수대금 17,600,000,000원 및 기보유 자기주식 285,013주를 포함한 자기주식 전량 소각을 가정하였으며, 현금 지급합니다.")
	if !isCash || isSwap {
		t.Fatalf("treasury boilerplate must not imply share swap: cash=%v swap=%v", isCash, isSwap)
	}
	isCash, isSwap = detectSettlementMedium("지급방법 : 자기주식 교부")
	if !isSwap {
		t.Fatalf("explicit treasury delivery must imply share swap: cash=%v swap=%v", isCash, isSwap)
	}

	offerText := "주식등의 종류\n매수가격\n매수예정수량\n지급방법\n보통주\n5,500원\n최대 3,200,000주\n현금 지급\n기타 표\n우선주\n-\n"
	offer := extractMultiColOfferTable(offerText, false)
	if !offer.hasPrice || !offer.hasQty || offer.price != mustInt128(5_500) || wholeInt64(t, offer.qty) != 3_200_000 {
		t.Fatalf("vertical offer table failed: px=%s qty=%d %v %v", offer.price.String(), wholeInt64(t, offer.qty), offer.hasPrice, offer.hasQty)
	}
	if detectIsPreferred("공개매수신고서", "059210", &offerTables{body: offerText}) {
		t.Fatal("vertical common offer table with unrelated 우선주 line must not classify as preferred")
	}

	resText := "4. 응모 및 매수현황\n주식등의 종류\n예정주식수\n응모주식수\n매수주식수\n오스템임플란트 주식회사기명식 보통주식\n1,654,916주(발행주식총수의 약 10.62%)\n1,045,663주\n1,045,663주\n"
	res := extractMultiColResultQtys(resText, false)
	if !res.ok || wholeInt64(t, res.target) != 1_654_916 || wholeInt64(t, res.tendered) != 1_045_663 || wholeInt64(t, res.bought) != 1_045_663 {
		t.Fatalf("vertical result table failed: ok=%v t=%d e=%d b=%d", res.ok, wholeInt64(t, res.target), wholeInt64(t, res.tendered), wholeInt64(t, res.bought))
	}
}

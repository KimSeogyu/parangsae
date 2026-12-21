package tender

import (
	"testing"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
)

func TestParseOfferDocPureFixedPoint(t *testing.T) {
	sample := `공개매수신고서 현금 지급 매수가격 15,000원 매수예정수량 1,000,000주 발행주식총수의 25.5% 공개매수기간 2024년 5월 1일 ~ 2024년 5월 20일 결제일 2024년 5월 22일 응모주식수 전부를 매수합니다`
	doc, err := ParseOfferDoc("20240501000001", "20240501", "005930", "테스트", "공개매수신고서", sample)
	if err != nil {
		t.Fatal(err)
	}
	if !doc.IsCash || doc.IsShareSwap {
		t.Fatalf("expected cash offer: %+v", doc)
	}
	if doc.OfferPrice.Ticks() != 15_000*fixed.Scale {
		t.Fatalf("offer price got %d", doc.OfferPrice.Ticks())
	}
	if doc.TargetShares.WholeInt() != 1_000_000 {
		t.Fatalf("target shares got %d", doc.TargetShares.WholeInt())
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
	mkt, _ := fixed.PriceFromInt(14_700)
	disc, err := DiscountBps(doc.OfferPrice, mkt)
	if err != nil || disc.Int64() != 204 {
		t.Fatalf("discount bps got %d err=%v", disc.Int64(), err)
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

	doc, err := ParseOfferDoc("20240813000123", "20240813", "005930", "루트로닉테스트", "공개매수신고서", sample)
	if err != nil {
		t.Fatal(err)
	}
	if doc.OfferPrice.Ticks() != 66_000*fixed.Scale {
		t.Fatalf("OfferPrice got %d want %d (must not capture 500 par value)", doc.OfferPrice.Ticks(), 66_000*fixed.Scale)
	}
	if doc.TargetShares.WholeInt() != 2_450_000 {
		t.Fatalf("TargetShares got %d want 2450000", doc.TargetShares.WholeInt())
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

	noPriceDoc, err := ParseOfferDoc("20240813000124", "20240813", "005930", "액면전용", "공개매수신고서", "1주당 액면가액 500원 최근 사업연도 2023.01.01 ~ 2023.12.31")
	if err != nil {
		t.Fatal(err)
	}
	if !noPriceDoc.OfferPrice.IsZero() {
		t.Fatalf("unanchored 1주당 액면가액 500원 must not populate OfferPrice, got %d", noPriceDoc.OfferPrice.Ticks())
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

	proDoc, err := ParseOfferDoc("20240210000010", "20240210", "041510", "에스엠테스트", "공개매수신고서", proRataSample)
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
	parsed, err := p.Parse("20240926000022", "20240926", "010130", "고려아연테스트", "공개매수정정신고서", minCancelSample)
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
	if minDoc.OfferPrice.Ticks() != 830_000*fixed.Scale || minDoc.TargetShares.WholeInt() != 4_300_000 {
		t.Fatalf("price/qty mismatch: price=%d qty=%d", minDoc.OfferPrice.Ticks(), minDoc.TargetShares.WholeInt())
	}
	if minDoc.StartDate.ISO() != "2024-09-13" || minDoc.EndDate.ISO() != "2024-10-04" {
		t.Fatalf("period got %s..%s", minDoc.StartDate.ISO(), minDoc.EndDate.ISO())
	}
}

func TestIsPreferredDetectionAndStrictCalendarDates(t *testing.T) {
	prefByCode, err := ParseOfferDoc("20240601000001", "20240601", "005935", "삼성우", "공개매수신고서", "매수가격 55,000원")
	if err != nil || !prefByCode.IsPreferred {
		t.Fatalf("expected IsPreferred=true for 005935, got %v err=%v", prefByCode.IsPreferred, err)
	}
	prefByAlphaCode, err := ParseOfferDoc("20240601000002", "20240601", "00088K", "한화3우B", "공개매수신고서", "매수가격 15,000원")
	if err != nil || !prefByAlphaCode.IsPreferred {
		t.Fatalf("expected IsPreferred=true for 00088K, got %v err=%v", prefByAlphaCode.IsPreferred, err)
	}
	prefByText, err := ParseOfferDoc("20240601000003", "20240601", "005930", "테스트", "공개매수신고서", "공개매수 대상 : 종류주식 500,000주 매수가격 40,000원")
	if err != nil || !prefByText.IsPreferred {
		t.Fatalf("expected IsPreferred=true for positive 종류주식 500,000주, got %v err=%v", prefByText.IsPreferred, err)
	}
	negZeroJu, err := ParseOfferDoc("20240601000004", "20240601", "005930", "테스트", "공개매수신고서", "보통주식 1,000,000주\n종류주식 : 0주\n우선주 : -")
	if err != nil || negZeroJu.IsPreferred {
		t.Fatalf("expected IsPreferred=false when 종류주식 0주 and 우선주 -, got %v err=%v", negZeroJu.IsPreferred, err)
	}

	dotRange, err := ParseOfferDoc("20240601000007", "20240601", "005930", "테스트", "[첨부정정]공개매수신고서", "매수기간 : 2024.6.1 ∼ 2024.6.20")
	if err != nil || !dotRange.IsAmendment || dotRange.StartDate.ISO() != "2024-06-01" || dotRange.EndDate.ISO() != "2024-06-20" {
		t.Fatalf("dot range / 첨부정정 mismatch: %+v err=%v", dotRange, err)
	}

	badFeb31, err := ParseOfferDoc("20240201000005", "20240201", "005930", "테스트", "공개매수신고서", "공개매수기간 : 2024년 2월 31일 ~ 2024년 3월 15일 결제일 2024-04-31")
	if err != nil {
		t.Fatal(err)
	}
	if !badFeb31.StartDate.IsZero() || !badFeb31.EndDate.IsZero() || !badFeb31.SettleDate.IsZero() {
		t.Fatalf("invalid calendar dates Feb 31 / Apr 31 must be rejected, got start=%s end=%s settle=%s",
			badFeb31.StartDate.ISO(), badFeb31.EndDate.ISO(), badFeb31.SettleDate.ISO())
	}

	invertedDates, err := ParseOfferDoc("20240501000006", "20240501", "005930", "테스트", "공개매수신고서", "공개매수기간 : 2024-05-20 - 2024-05-01")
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

	parsedRes, err := p.Parse("20240905000456", "20240905", "005930", "루트로닉테스트", "공개매수결과보고서", resultText)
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
	if resDoc.OfferPrice.Ticks() != 66_000*fixed.Scale ||
		resDoc.TargetShares.WholeInt() != 2_450_000 ||
		resDoc.TenderedShares.WholeInt() != 2_310_500 ||
		resDoc.BoughtShares.WholeInt() != 2_310_500 ||
		resDoc.WasCancelled {
		t.Fatalf("unexpected normal ResultDoc values: %+v", resDoc)
	}

	multiColResult := `공개매수결과보고서
매수가격 : 50,000원
주식의 종류 매수예정수량(주) 응모주식수(주) 매수주식수(주)
기명식 보통주식 1,000,000 1,250,000 980,000`
	colDoc, err := ParseResultDoc("20240910000111", "20240910", "005930", "컬럼테스트", "공개매수결과보고서", multiColResult)
	if err != nil {
		t.Fatal(err)
	}
	if colDoc.TargetShares.WholeInt() != 1_000_000 || colDoc.TenderedShares.WholeInt() != 1_250_000 || colDoc.BoughtShares.WholeInt() != 980_000 || colDoc.WasCancelled {
		t.Fatalf("multi-column ResultDoc mismatch: %+v", colDoc)
	}

	withdrawText := `[기재정정]공개매수철회신고서
원신고서 접수번호 : 20240913000011
매수가격 : 1주당 75,000원
매수예정수량 : 1,500,000주
청약주식수 : 420,000주
취득주식수 : 0주
최소매수예정수량 미달로 인하여 본건 공개매수를 철회하며 불성립되었습니다.`

	parsedWithdraw, err := p.Parse("20241007000789", "20241007", "005930", "철회테스트", "[기재정정]공개매수철회신고서", withdrawText)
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
	if wDoc.TenderedShares.WholeInt() != 420_000 || !wDoc.BoughtShares.IsZero() {
		t.Fatalf("expected TenderedShares=420000 BoughtShares=0, got %+v", wDoc)
	}
}

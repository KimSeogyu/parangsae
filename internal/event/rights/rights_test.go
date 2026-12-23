package rights

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestParseRightsOfferingAndTheoreticalExRightsPrice(t *testing.T) {
	sample := `주요사항보고서(유상증자결정) 주주배정후 실권주 일반공모 신주의 종류와 수 보통주식 5,000,000주 예정발행가액 7,000원 신주배정기준일 2024년 06월 14일 1주당 신주배정주식수 0.5 할인율 20.0%`
	doc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240501000099", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "주요사항보고서(유상증자결정)", PlainText: sample})
	if err != nil {
		t.Fatal(err)
	}
	if doc.Method != MethodShareholderAllotment {
		t.Fatalf("method got %s", doc.Method)
	}
	if doc.NewShares.WholeInt() != 5_000_000 || doc.IssuePrice.Ticks() != 7_000*fixed.Scale {
		t.Fatalf("parsed shares/price mismatch: %+v", doc)
	}
	if doc.ExRightsDate.ISO() != "2024-06-13" {
		t.Fatalf("ex-rights date got %s want 2024-06-13", doc.ExRightsDate.ISO())
	}
	if doc.DiscountBps.Int64() != 2000 {
		t.Fatalf("discount bps got %d want 2000", doc.DiscountBps.Int64())
	}
	cum, _ := fixed.PriceFromInt(10_000)
	terp, err := TheoreticalExRightsPrice(cum, doc.IssuePrice, doc.AllotRatioTicks)
	if err != nil {
		t.Fatal(err)
	}
	if terp.Ticks() != 9_000*fixed.Scale {
		t.Fatalf("TERP got %s want 9000", fixed.FormatDecimal(terp.Ticks()))
	}
}

func TestComputeKRXExRightsDateWeekendYearEndAndInvalidCalendar(t *testing.T) {
	sunRecord := timeline.MakeDate(2024, time.June, 30)
	if got := ComputeKRXExRightsDate(sunRecord).ISO(); got != "2024-06-27" {
		t.Fatalf("Sunday 2024-06-30 ex-rights date got %s want 2024-06-27", got)
	}

	yearEndRecord := timeline.MakeDate(2024, time.December, 31)
	if got := ComputeKRXExRightsDate(yearEndRecord).ISO(); got != "2024-12-27" {
		t.Fatalf("Year-end 2024-12-31 ex-rights date got %s want 2024-12-27", got)
	}

	badDateDoc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240201000010", RceptDt: "20240201", StockCode: "005930", CorpName: "테스트", ReportName: "주요사항보고서(유상증자결정)", PlainText: "신주배정기준일 2024-02-31"})
	if err != nil {
		t.Fatal(err)
	}
	if !badDateDoc.RecordDate.IsZero() || !badDateDoc.ExRightsDate.IsZero() {
		t.Fatalf("Feb 31 must be rejected, got record=%s ex=%s", badDateDoc.RecordDate.ISO(), badDateDoc.ExRightsDate.ISO())
	}
}

func TestMultiRowOpenDARTTableConfirmedPriceBeatsPlannedAnd10DecimalRatio(t *testing.T) {
	sample := `[발행조건확정]주요사항보고서(유상증자결정)
정정전 접수번호 : 20240501000099
1. 신주의 종류와 수
보통주식 (주) 5,000,000
기타주식 (주) -
2. 1주당 액면가액 (원) 500
3. 증자전 발행주식총수 (주)
보통주식 (주) 42,000,000
기타주식 (주) -
5. 증자방식 : 주주배정 후 실권주 일반공모
6. 신주 발행가액
예정발행가액
보통주식 (원) 7,000
기타주식 (원) -
확정발행가액
보통주식 (원) 6,850
기타주식 (원) -
7. 기준주가
보통주식 (원) 9,100
8. 신주배정기준일 : 2024년 06월 30일
9. 1주당 신주배정주식수 : 기명식 보통주식 (주1) 0.3456789123
할인율(주2) : 25.0%`

	p := Parser{}
	parsed, err := p.Parse(event.DisclosureInput{RceptNo: "20240624000111", RceptDt: "20240624", StockCode: "005930", CorpName: "멀티로우테스트", ReportName: "[발행조건확정]주요사항보고서(유상증자결정)", PlainText: sample})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Supersedes != "20240501000099" {
		t.Fatalf("Supersedes got %q want 20240501000099", parsed.Supersedes)
	}
	doc, ok := parsed.Detail.(RightsOfferingDoc)
	if !ok {
		t.Fatalf("expected RightsOfferingDoc detail, got %T", parsed.Detail)
	}
	if !doc.IsAmendment || doc.IsWithdrawn || doc.IsPreferred {
		t.Fatalf("unexpected flags: amend=%v withdrawn=%v pref=%v", doc.IsAmendment, doc.IsWithdrawn, doc.IsPreferred)
	}
	if doc.Method != MethodShareholderAllotment {
		t.Fatalf("Method got %s want %s", doc.Method, MethodShareholderAllotment)
	}
	if doc.NewShares.WholeInt() != 5_000_000 {
		t.Fatalf("NewShares got %d want 5000000", doc.NewShares.WholeInt())
	}
	if doc.IssuePrice.Ticks() != 6_850*fixed.Scale {
		t.Fatalf("IssuePrice got %d want %d (확정발행가액 must beat 예정발행가액 and never match 액면가액 500)", doc.IssuePrice.Ticks(), 6_850*fixed.Scale)
	}
	if doc.RecordDate.ISO() != "2024-06-30" || doc.ExRightsDate.ISO() != "2024-06-27" {
		t.Fatalf("dates got record=%s ex=%s want 2024-06-30 / 2024-06-27", doc.RecordDate.ISO(), doc.ExRightsDate.ISO())
	}
	if doc.AllotRatioTicks != 34_567_891 {
		t.Fatalf("AllotRatioTicks got %d want 34567891", doc.AllotRatioTicks)
	}
	if doc.DiscountBps.Int64() != 2500 {
		t.Fatalf("DiscountBps got %d want 2500", doc.DiscountBps.Int64())
	}
}

func TestTwoColumnHeaderOpenDARTTableAndPreferredCodeDetection(t *testing.T) {
	twoColCommon := `[첨부정정]주요사항보고서(유상증자결정)
1. 신주의 종류와 수
보통주식 (주) 기타주식 (주)
3,200,000 -
5. 증자방식 : 주주배정증자
6. 확정발행가액
보통주식 (원) 기타주식 (원)
8,400 -`

	doc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240710000101", RceptDt: "20240710", StockCode: "005930", CorpName: "투컬럼테스트", ReportName: "[첨부정정]주요사항보고서(유상증자결정)", PlainText: twoColCommon})
	if err != nil {
		t.Fatal(err)
	}
	if !doc.IsAmendment || doc.IsPreferred || doc.NewShares.WholeInt() != 3_200_000 || doc.IssuePrice.Ticks() != 8_400*fixed.Scale {
		t.Fatalf("two-column common table mismatch: %+v", doc)
	}

	prefCodeDoc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240710000102", RceptDt: "20240710", StockCode: "005935", CorpName: "삼성우", ReportName: "주요사항보고서(유상증자결정)", PlainText: "증자방식 주주배정"})
	if err != nil || !prefCodeDoc.IsPreferred {
		t.Fatalf("expected IsPreferred=true for 005935, got %+v err=%v", prefCodeDoc, err)
	}
}

func TestPlannedPriceFallbackWhenConfirmedDashAndPreferredTableDetection(t *testing.T) {
	initialTable := `주요사항보고서(유상증자결정)
1. 신주의 종류와 수
보통주식 (주) -
기타주식 (주) 1,200,000
2. 1주당 액면가액 (원) 500
3. 증자전 발행주식총수 (주) 보통주식 (주) 30,000,000
5. 증자방식 : 제3자배정증자
6. 신주 발행가액
예정발행가액 보통주식 (원) - 기타주식 (원) 14,200
확정발행가액 보통주식 (원) - 기타주식 (원) -
확정예정일 2024년 12월 20일
8. 신주배정기준일 2024.12.31`

	doc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20241115000222", RceptDt: "20241115", StockCode: "005930", CorpName: "전환우선주테스트", ReportName: "주요사항보고서(유상증자결정)", PlainText: initialTable})
	if err != nil {
		t.Fatal(err)
	}
	if !doc.IsPreferred {
		t.Fatalf("expected IsPreferred=true when 보통주식 is - and 기타주식 > 0")
	}
	if doc.NewShares.WholeInt() != 1_200_000 {
		t.Fatalf("expected NewShares=1200000 from 기타주식, got %d (must not bleed into 증자전 30,000,000)", doc.NewShares.WholeInt())
	}
	if doc.IssuePrice.Ticks() != 14_200*fixed.Scale {
		t.Fatalf("expected IssuePrice=14200, got %d", doc.IssuePrice.Ticks())
	}
	if doc.ExRightsDate.ISO() != "2024-12-27" {
		t.Fatalf("expected ExRightsDate=2024-12-27 for 2024-12-31 record date, got %s", doc.ExRightsDate.ISO())
	}
}

func TestThirdPartyNotOverriddenByPastShareholderNoteAndWithdrawnRights(t *testing.T) {
	thirdPartyAnchored := `주요사항보고서(유상증자결정)
1. 신주의 수 : 800,000주
2. 1주당 액면가액 : 500원
5. 증자방식 : 제3자배정증자
6. 신주발행가액 : 12,500원
19. 기타 투자판단에 참고할 사항 : 당사는 2022년 과거 주주배정증자 및 주주배정 후 실권주 일반공모를 진행한 이력이 있습니다.`

	doc1, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240701000333", RceptDt: "20240701", StockCode: "035420", CorpName: "제3자테스트", ReportName: "주요사항보고서(유상증자결정)", PlainText: thirdPartyAnchored})
	if err != nil {
		t.Fatal(err)
	}
	if doc1.Method != MethodThirdParty {
		t.Fatalf("anchored 증자방식 expected MethodThirdParty, got %s", doc1.Method)
	}
	if doc1.NewShares.WholeInt() != 800_000 || doc1.IssuePrice.Ticks() != 12_500*fixed.Scale {
		t.Fatalf("inline NewShares/IssuePrice mismatch: %+v", doc1)
	}

	thirdPartyInline := `제3자배정 유상증자 공시 요약 (참고: 과거 주주배정증자 이력 있음)`
	doc2, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240701000334", RceptDt: "20240701", StockCode: "035420", CorpName: "인라인테스트", ReportName: "주요사항보고서(유상증자결정)", PlainText: thirdPartyInline})
	if err != nil {
		t.Fatal(err)
	}
	if doc2.Method != MethodThirdParty {
		t.Fatalf("earliest inline match expected MethodThirdParty, got %s", doc2.Method)
	}

	withdrawnAmend := `[기재정정]주요사항보고서(유상증자결정)
정정사유 : 시장 여건 악화로 인한 유상증자결정을 철회합니다.
증자방식 : 주주배정 후 실권주 일반공모`
	doc3, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240801000444", RceptDt: "20240801", StockCode: "005930", CorpName: "철회테스트", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: withdrawnAmend})
	if err != nil {
		t.Fatal(err)
	}
	if !doc3.IsAmendment || !doc3.IsWithdrawn {
		t.Fatalf("expected IsAmendment=true and IsWithdrawn=true, got amend=%v withdrawn=%v", doc3.IsAmendment, doc3.IsWithdrawn)
	}

	withdrawnTitle, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240802000445", RceptDt: "20240802", StockCode: "005930", CorpName: "철회제목테스트", ReportName: "유상증자결정(철회)", PlainText: "유상증자 철회 안내"})
	if err != nil || !withdrawnTitle.IsWithdrawn {
		t.Fatalf("expected IsWithdrawn=true from reportName 철회, got %+v err=%v", withdrawnTitle, err)
	}
}

func TestRightsParserMatchesExcludesAttachmentOnlyAmendment(t *testing.T) {
	p := Parser{}
	for _, valid := range []string{
		"주요사항보고서(유상증자결정)",
		"[기재정정]주요사항보고서(유상증자결정)",
		"[발행조건확정]주요사항보고서(유상증자결정)",
	} {
		if !p.Matches(valid) {
			t.Fatalf("expected Parser.Matches(%q) == true", valid)
		}
	}
	if p.Matches("[첨부정정]주요사항보고서(유상증자결정)") {
		t.Fatalf("expected Parser.Matches to reject [첨부정정] attachment-only amendment")
	}
}

func TestRightsAmendmentComparisonTableAndStandaloneAfterColumn(t *testing.T) {
	p := Parser{}
	fullAmended := `[기재정정]주요사항보고서(유상증자결정)
최초 제출일 접수번호 : 20240501000099
정정사항
항목 | 정정전 | 정정후
1. 신주의 종류와 수 (보통주식) | 5,000,000주 | 3,500,000주
6. 예정발행가액 (보통주식) | 12,500원 | 10,200원
8. 신주배정기준일 | 2024-06-14 | 2024-07-19
9. 1주당 신주배정주식수 | 0.50 | 0.35

1. 신주의 종류와 수
보통주식 (주) 3,500,000
기타주식 (주) -
2. 1주당 액면가액 (원) 500
5. 증자방식 : 주주배정후 실권주 일반공모
6. 신주 발행가액
예정발행가액
보통주식 (원) 10,200
기타주식 (원) -
8. 신주배정기준일 : 2024-07-19
9. 1주당 신주배정주식수 : 0.35
할인율 : 20.0%`

	parsed, err := p.Parse(event.DisclosureInput{RceptNo: "20240610000123", RceptDt: "20240610", StockCode: "005930", CorpName: "유상정정테스트", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: fullAmended})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Supersedes != "20240501000099" {
		t.Fatalf("Supersedes got %q want 20240501000099", parsed.Supersedes)
	}
	doc, ok := parsed.Detail.(RightsOfferingDoc)
	if !ok {
		t.Fatalf("expected RightsOfferingDoc, got %T", parsed.Detail)
	}
	if doc.NewShares.WholeInt() != 3_500_000 {
		t.Fatalf("NewShares got %d want 3500000", doc.NewShares.WholeInt())
	}
	if doc.IssuePrice.Ticks() != 10_200*fixed.Scale {
		t.Fatalf("IssuePrice got %d want %d", doc.IssuePrice.Ticks(), 10_200*fixed.Scale)
	}
	if doc.RecordDate.ISO() != "2024-07-19" || doc.ExRightsDate.ISO() != "2024-07-18" {
		t.Fatalf("dates got record=%s ex=%s want 2024-07-19 / 2024-07-18", doc.RecordDate.ISO(), doc.ExRightsDate.ISO())
	}
	if doc.AllotRatioTicks != 35_000_000 {
		t.Fatalf("AllotRatioTicks got %d want 35000000", doc.AllotRatioTicks)
	}

	standaloneRights := `[기재정정]주요사항보고서(유상증자결정)
정정사항
항목 | 정정전 | 정정후
1. 신주의 종류와 수 (보통주식) | 5,000,000주 | 3,500,000주
5. 증자방식 | 주주배정증자 | 주주배정증자
6. 예정발행가액 (보통주식) | 12,500원 | 10,200원
8. 신주배정기준일 | 2024-06-14 | 2024-07-19
9. 1주당 신주배정주식수 | 0.50 | 0.35`

	sDoc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240610000124", RceptDt: "20240610", StockCode: "005930", CorpName: "단독유상정정", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: standaloneRights})
	if err != nil {
		t.Fatal(err)
	}
	if sDoc.NewShares.WholeInt() != 3_500_000 ||
		sDoc.IssuePrice.Ticks() != 10_200*fixed.Scale ||
		sDoc.RecordDate.ISO() != "2024-07-19" ||
		sDoc.AllotRatioTicks != 35_000_000 {
		t.Fatalf("standalone rights 정정후 mismatch: %+v", sDoc)
	}

	spaceRights := `[기재정정]주요사항보고서(유상증자결정)
정정사항
항목 정정전 정정후
1. 신주의 종류와 수 보통주식 5,000,000주 보통주식 3,500,000주
6. 예정발행가액 12,500원 10,200원
8. 신주배정기준일 2024-06-14 2024-07-19
9. 1주당 신주배정주식수 0.50 0.35`

	spDoc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240610000125", RceptDt: "20240610", StockCode: "005930", CorpName: "공백유상정정", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: spaceRights})
	if err != nil {
		t.Fatal(err)
	}
	if spDoc.NewShares.WholeInt() != 3_500_000 ||
		spDoc.IssuePrice.Ticks() != 10_200*fixed.Scale ||
		spDoc.RecordDate.ISO() != "2024-07-19" ||
		spDoc.AllotRatioTicks != 35_000_000 {
		t.Fatalf("space-delimited rights 정정후 mismatch: %+v", spDoc)
	}
}

func TestRightsSideBySideIssuePriceAndMultiColumnAllotRatio(t *testing.T) {
	plannedOnlySideBySide := `주요사항보고서(유상증자결정)
1. 신주의 종류와 수 : 보통주식 4,000,000주
5. 증자방식 : 주주배정후 실권주 일반공모
6. 신주 발행가액
구분 | 확정발행가액 (원) | 예정발행가액 (원)
보통주식 | - | 12,500
기타주식 | - | -
9. 1주당 신주배정주식수
구분 | 보통주식 (주) | 기타주식 (주)
배정비율 | 0.25000000 | -`

	d1, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240701000501", RceptDt: "20240701", StockCode: "005930", CorpName: "사이드바이사이드1", ReportName: "주요사항보고서(유상증자결정)", PlainText: plannedOnlySideBySide})
	if err != nil {
		t.Fatal(err)
	}
	if d1.IssuePrice.Ticks() != 12_500*fixed.Scale {
		t.Fatalf("planned fallback side-by-side IssuePrice got %d want %d", d1.IssuePrice.Ticks(), 12_500*fixed.Scale)
	}
	if d1.AllotRatioTicks != 25_000_000 {
		t.Fatalf("multi-col AllotRatioTicks got %d want 25000000", d1.AllotRatioTicks)
	}

	reversedConfirmedWins := `[발행조건확정]주요사항보고서(유상증자결정)
1. 신주의 종류와 수 : 보통주식 4,000,000주
5. 증자방식 : 주주배정후 실권주 일반공모
6. 신주 발행가액
구분 | 예정발행가액 (원) | 확정발행가액 (원)
보통주식 | 12,500 | 11,800
기타주식 | - | -
9. 1주당 신주배정주식수
보통주식 (주) 기타주식 (주)
0.25000000 -`

	d2, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240801000502", RceptDt: "20240801", StockCode: "005930", CorpName: "사이드바이사이드2", ReportName: "[발행조건확정]주요사항보고서(유상증자결정)", PlainText: reversedConfirmedWins})
	if err != nil {
		t.Fatal(err)
	}
	if d2.IssuePrice.Ticks() != 11_800*fixed.Scale {
		t.Fatalf("reversed header confirmed IssuePrice got %d want %d", d2.IssuePrice.Ticks(), 11_800*fixed.Scale)
	}
	if d2.AllotRatioTicks != 25_000_000 {
		t.Fatalf("two-col space AllotRatioTicks got %d want 25000000", d2.AllotRatioTicks)
	}

	wsSideBySide := `[발행조건확정]주요사항보고서(유상증자결정)
6. 신주 발행가액
구분 예정발행가액 (원) 확정발행가액 (원)
보통주식 12,500 11,800`
	d3, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240801000503", RceptDt: "20240801", StockCode: "005930", CorpName: "공백사이드바이사이드", ReportName: "[발행조건확정]주요사항보고서(유상증자결정)", PlainText: wsSideBySide})
	if err != nil {
		t.Fatal(err)
	}
	if d3.IssuePrice.Ticks() != 11_800*fixed.Scale {
		t.Fatalf("whitespace side-by-side IssuePrice got %d want %d", d3.IssuePrice.Ticks(), 11_800*fixed.Scale)
	}

	mijeongAmend := `[발행조건확정]주요사항보고서(유상증자결정)
정정사항
항목 정정전 정정후
1. 신주의 종류와 수 (보통주식) 5,000,000주 3,500,000주
1. 신주의 종류와 수 (기타주식) - -
6. 확정발행가액 미정 10,200원
8. 신주배정기준일 미정 2024-07-19
9. 1주당 신주배정주식수 0.50 0.35`
	d4, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240801000504", RceptDt: "20240801", StockCode: "005930", CorpName: "미정확정가", ReportName: "[발행조건확정]주요사항보고서(유상증자결정)", PlainText: mijeongAmend})
	if err != nil {
		t.Fatal(err)
	}
	if d4.NewShares.WholeInt() != 3_500_000 || d4.IssuePrice.Ticks() != 10_200*fixed.Scale || d4.RecordDate.ISO() != "2024-07-19" || d4.AllotRatioTicks != 35_000_000 {
		t.Fatalf("mijeongAmend mismatch: %+v", d4)
	}
}

func TestASTRAR205RightsSupersedesStrictAnchorsAndInitialExclusion(t *testing.T) {
	p := Parser{}

	initialWithHistorical := `주요사항보고서(유상증자결정)
1. 신주의 종류와 수 : 보통주식 5,000,000주
5. 증자방식 : 주주배정후 실권주 일반공모
6. 예정발행가액 : 7,000원
8. 신주배정기준일 : 2024년 06월 14일
9. 1주당 신주배정주식수 : 0.50
19. 기타 참고사항 : 당사는 과거 20230512000123 유상증자를 진행한 이력이 있습니다.`
	parsedInitial, err := p.Parse(event.DisclosureInput{RceptNo: "20240501000100", RceptDt: "20240501", StockCode: "005930", CorpName: "초기유상테스트", ReportName: "주요사항보고서(유상증자결정)", PlainText: initialWithHistorical})
	if err != nil {
		t.Fatal(err)
	}
	if parsedInitial.Supersedes != "" {
		t.Fatalf("initial 주요사항보고서(유상증자결정) must have empty Supersedes, got %q", parsedInitial.Supersedes)
	}

	amendUnanchored := `[기재정정]주요사항보고서(유상증자결정)
1. 신주의 종류와 수 : 보통주식 5,000,000주
5. 증자방식 : 주주배정후 실권주 일반공모
6. 예정발행가액 : 6,900원
19. 기타 참고사항 : 과거 관리번호 20230512000123 참조`
	parsedAmendUnanchored, err := p.Parse(event.DisclosureInput{RceptNo: "20240515000200", RceptDt: "20240515", StockCode: "005930", CorpName: "비앵커유상정정", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: amendUnanchored})
	if err != nil {
		t.Fatal(err)
	}
	if parsedAmendUnanchored.Supersedes != "" {
		t.Fatalf("unanchored 14-digit token in rights amendment must not populate Supersedes, got %q", parsedAmendUnanchored.Supersedes)
	}

	amendAnchored := `[발행조건확정]주요사항보고서(유상증자결정)
최초 제출 공시서류 접수번호 : 20240501000100
1. 신주의 종류와 수 : 보통주식 5,000,000주
5. 증자방식 : 주주배정후 실권주 일반공모
6. 확정발행가액 : 6,850원
19. 기타 참고사항 : 별도 참고코드 20240510000150`
	parsedAmendAnchored, err := p.Parse(event.DisclosureInput{RceptNo: "20240610000300", RceptDt: "20240610", StockCode: "005930", CorpName: "앵커유상확정", ReportName: "[발행조건확정]주요사항보고서(유상증자결정)", PlainText: amendAnchored})
	if err != nil {
		t.Fatal(err)
	}
	if parsedAmendAnchored.Supersedes != "20240501000100" {
		t.Fatalf("anchored rights amendment expected Supersedes=20240501000100, got %q", parsedAmendAnchored.Supersedes)
	}
}

func TestRightsHypotheticalWithdrawalPhraseIsNotWithdrawal(t *testing.T) {
	text := "정정사유 향후 상황에 따라 유상증자를 철회할 수 있습니다\n신주의 종류와 수 보통주식 1,000,000주 예정발행가액 7,000원"
	doc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240501000002", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if doc.IsWithdrawn {
		t.Fatalf("hypothetical phrase flagged as withdrawn: %+v", doc)
	}
	doc, err = ParseRightsDoc(event.DisclosureInput{RceptNo: "20240501000003", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: "정정사유 이사회 결의에 따라 유상증자를 철회합니다"})
	if err != nil {
		t.Fatal(err)
	}
	if !doc.IsWithdrawn {
		t.Fatalf("actual withdrawal not detected: %+v", doc)
	}
}

func TestRightsTieredIssuePriceHeaders(t *testing.T) {
	text := "증자방식 주주배정 신주의 종류와 수 보통주식 1,000,000주 1차 발행가액 보통주식 10,000원 2차 발행가액 보통주식 8,500원 신주배정기준일 2024년 06월 14일"
	doc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240501000004", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "주요사항보고서(유상증자결정)", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if doc.IssuePrice.Ticks() != 8_500*fixed.Scale {
		t.Fatalf("2차 발행가액 must win: %d", doc.IssuePrice.Ticks())
	}
	text = strings.Replace(text, "2차 발행가액 보통주식 8,500원 ", "", 1)
	doc, err = ParseRightsDoc(event.DisclosureInput{RceptNo: "20240501000005", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "주요사항보고서(유상증자결정)", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if doc.IssuePrice.Ticks() != 10_000*fixed.Scale {
		t.Fatalf("1차 발행가액 fallback: %d", doc.IssuePrice.Ticks())
	}
}

func TestRightsWhitespaceSideBySidePriceSkipsParColumn(t *testing.T) {
	text := "구분 액면가 예정발행가액 확정발행가액\n보통주식 500 10,000 8,500"
	doc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240501000006", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "주요사항보고서(유상증자결정)", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if doc.IssuePrice.Ticks() != 8_500*fixed.Scale {
		t.Fatalf("got %d", doc.IssuePrice.Ticks())
	}
}

func TestRightsAmendmentMultilineCellsFoldAfterValue(t *testing.T) {
	text := "정정사항\n항목 정정전 정정후\n예정발행가액 10,000원\n8,000원"
	doc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240501000007", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if doc.IssuePrice.Ticks() != 8_000*fixed.Scale {
		t.Fatalf("stale 정정전 leaked: %d", doc.IssuePrice.Ticks())
	}
}

func TestRightsAmendmentPipeTableFollowedByReasonProse(t *testing.T) {
	text := "항목 | 정정전 | 정정후\n예정발행가액 | 10,000원 | 8,000원\nI. 정정사유\n당초 예정발행가액 10,000원은 시장 상황을 반영하여 변경함"
	doc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240501000008", RceptDt: "20240501", StockCode: "005930", CorpName: "테스트", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if doc.IssuePrice.Ticks() != 8_000*fixed.Scale {
		t.Fatalf("reason prose overrode 정정후: %d", doc.IssuePrice.Ticks())
	}
}

func TestRightsPreferredDocPrefersOtherClassRow(t *testing.T) {
	text := "신주의 종류와 수\n보통주식 1,000,000주\n기타주식 500,000주\n"
	doc, err := ParseRightsDoc(event.DisclosureInput{RceptNo: "20240501000009", RceptDt: "20240501", StockCode: "005935", CorpName: "테스트우", ReportName: "주요사항보고서(유상증자결정)", PlainText: text})
	if err != nil {
		t.Fatal(err)
	}
	if !doc.IsPreferred || doc.NewShares.WholeInt() != 500_000 {
		t.Fatalf("got preferred=%v shares=%d", doc.IsPreferred, doc.NewShares.WholeInt())
	}
}

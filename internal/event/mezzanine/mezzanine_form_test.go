package mezzanine

import (
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
)

const micoBioMedCB = `주요사항보고서(전환사채권 발행결정)
2.8
(주)미코바이오메드
주요사항보고서 / 거래소 신고의무 사항
금융위원회 / 한국거래소 귀중 | 2024년 12월 30일
전환사채권 발행결정
1. 사채의 종류 | 회차 | 9 | 종류 | 무기명식 이권부 무보증 사모 전환사채
2. 사채의 권면(전자등록)총액 (원) | 3,000,000,000
2-1. 정관상 잔여 발행한도 (원) | 50,000,000,000
2-2. (해외발행) | 권면(전자등록)총액(통화단위) | - | -
9. 전환에 관한 사항 | 전환비율 (%) | 100
전환가액 (원/주) | 1,486
전환가액 결정방법 | (i) 본 사채 발행을 위한 이사회 결의일 전일로부터 소급한 1개월 가중산술평균주가
전환에 따라발행할 주식 | 종류 | 주식회사 미코바이오메드 기명식 보통주
주식수 | 2,018,842
주식총수 대비비율(%) | 4.56
전환가액 조정에 관한 사항 | 조정 후 전환가액 = 조정 전 전환가액 × [{A+(B×C/D)} / (A+B)] A: 기발행주식수 1,000주
시가하락에따른전환가액조정 | 최저 조정가액 (원) | 1,041
최저 조정가액 근거 | 발행당시의 전환가액의 100분의 70에 해당하는 가액
22. 기타 투자판단에 참고할 사항
【미상환 주권 관련 사채권에 관한 사항】
제8회 무기명식 무이권부 사모 영구전환사채 | 10,000,000,000 | 1,513 | 6,609,385
`

const skinNSkinAmendedCB = `주요사항보고서(전환사채권 발행결정)
2.8
스킨앤스킨
정 정 신 고 (보고)
2024년 12월 30일
1. 정정대상 공시서류 :
주요사항보고서(전환사채권 발행결정)
3. 정정사항
항 목 | 정정사유 | 정 정 전 | 정 정 후
9. 전환에 관한 사항 - 전환가액 (원/주) | 내용 변경 | 810 | 606
9. 전환에 관한 사항 - 전환에 따라 발행할 주식 | 내용 변경 | 주식수 : 9,876,543주식총수 대비 비율(%) : 27.1 | 주식수 : 13,201,320주식총수 대비 비율(%) : 36.26
9. 전환에 관한 사항 - 시가하락에 따른 전환가액 조정 | 내용 변경 | 최저 조정가액 (원) : 567 | 최저 조정가액 (원) : 425
9-1. 옵션에 관한 사항주3)사채의 일부(최대 권면총액의 40% 한도 )를 매수인에게 매도하여 줄 것을 청구할 수 있으며 매수인 인수금액은 100,000,000원
신규 발행 사채권 | 8,000,000,000 | 810 | (B) | 9,876,543 | 2025년 12월 30일 ~ 2027년 11월 30일
주요사항보고서 / 거래소 신고의무 사항
금융위원회 / 한국거래소 귀중 | 2024년 12월 30일
전환사채권 발행결정
2. 사채의 권면(전자등록)총액 (원) | 8,000,000,000
전환가액 (원/주) | 606
전환에 따라발행할 주식 | 종류 | 주식회사 스킨앤스킨 기명식 보통주
주식수 | 13,201,320
시가하락에따른전환가액조정 | 최저 조정가액 (원) | 425
22. 기타 투자판단에 참고할 사항
`

const spherePowerCBResale = `주요사항보고서 / 거래소 신고의무 사항
금융위원회 / 한국거래소 귀중 | 2024년 12월 13일
자기 전환사채 매도 결정
1. 사채의 종류 | 회차 | 7 | 종류 | 무기명식 이권부 무보증 사모 전환사채
5. 사채의 권면(전자등록) 총액(원) | 20 ,000,000,000
6. 매도 대상 사채의 만기전 취득내역 | 매도 대상 사채의 권면(전자등록)금액(원) | 7,000,000,000
11. 전환에 관한 사항 | 전환비율(%) | 100
보고일 현재 전환가액(원/주) | 3,886
전환에 따라발행할 주식 | 종류 | 보통주
주식수 | 1,801,338
13. 기타 투자판단에 참고할 사항
`

const ecoproEB = `주요사항보고서 / 거래소 신고의무 사항
금융위원회 / 한국거래소 귀중 | 2024년 12월 26일
교환사채권 발행결정
2. 사채의 권면(전자등록)총액 (원) | 30,000,000,000
교환가액 (원/주) | 73,200
교환대상 | 종류 | 주식회사 에코프로 기명식 보통주식(자기주식)
주식수 | 409,836
19. 기타 투자판단에 참고할 사항
`

const pineDNCBW = `주요사항보고서 / 거래소 신고의무 사항
금융위원회 / 한국거래소 귀중 | 2021 년 7 월 6 일
신주인수권부사채권 발행결정
2. 사채의 권면(전자등록)총액 (원) | 20,000,000,000
행사가액 (원/주) | 1,065
신주인수권행사에 따라발행할 주식 | 종류 | (주)파인디앤씨 기명식 보통주
주식수 | 6,000,000
시가하락에따른행사가액조정 | 최저 조정가액 (원) | 1,065
22. 기타 투자판단에 참고할 사항
`

func parseBondDoc(t *testing.T, rceptNo, reportName, plainText string) (event.ParsedDisclosure, Doc) {
	t.Helper()
	pd, err := Parser{}.Parse(event.DisclosureInput{RceptNo: rceptNo, RceptDt: rceptNo[:8], StockCode: "214610", ReportName: reportName, PlainText: plainText})
	if err != nil {
		t.Fatal(err)
	}
	return pd, pd.Detail.(Doc)
}

func TestMezzanineBondTermsFromFilingForms(t *testing.T) {
	type terms struct {
		principal, price, shares, floor int64
	}
	cases := []struct {
		name, rceptNo, reportName, plainText string
		bond                                 BondKind
		kind                                 EventKind
		want                                 terms
	}{
		{"cb_issue_table_rows", "20241231000001", "주요사항보고서(전환사채권발행결정)", micoBioMedCB, BondCB, EventIssue, terms{3_000_000_000, 1_486, 2_018_842, 1_041}},
		{"cb_issue_one_cell_per_line", "20241231000001", "주요사항보고서(전환사채권발행결정)", strings.ReplaceAll(micoBioMedCB, " | ", "\n"), BondCB, EventIssue, terms{3_000_000_000, 1_486, 2_018_842, 1_041}},
		{"cb_amendment_reads_restated_body", "20241230000326", "[기재정정]주요사항보고서(전환사채권발행결정)", skinNSkinAmendedCB, BondCB, EventIssue, terms{8_000_000_000, 606, 13_201_320, 425}},
		{"cb_resale_with_split_digits", "20241213000658", "주요사항보고서(자기전환사채매도결정)", spherePowerCBResale, BondCB, EventResale, terms{20_000_000_000, 3_886, 1_801_338, 0}},
		{"eb_issue", "20241226000355", "주요사항보고서(교환사채권발행결정)", ecoproEB, BondEB, EventIssue, terms{30_000_000_000, 73_200, 409_836, 0}},
		{"bw_issue", "20241231000310", "[기재정정]주요사항보고서(신주인수권부사채권발행결정)", pineDNCBW, BondBW, EventIssue, terms{20_000_000_000, 1_065, 6_000_000, 1_065}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pd, d := parseBondDoc(t, tc.rceptNo, tc.reportName, tc.plainText)
			if got := (terms{d.PrincipalKRW, d.ConversionPrice, d.NewShares, d.FloorPrice}); got != tc.want {
				t.Fatalf("terms = %+v, want %+v", got, tc.want)
			}
			if d.Bond != tc.bond || d.Kind != tc.kind {
				t.Fatalf("classified as %s %s, want %s %s", d.Bond, d.Kind, tc.bond, tc.kind)
			}
			if pd.Unread != "" {
				t.Fatalf("complete form reported unread fields %q", pd.Unread)
			}
		})
	}
}

func TestMezzanineReportsUnreadBondTermsInsteadOfZero(t *testing.T) {
	const issue = "주요사항보고서(전환사채권발행결정)"
	noPrice := strings.Replace(micoBioMedCB, "전환가액 (원/주) | 1,486\n", "", 1)
	if pd, d := parseBondDoc(t, "20241231000001", issue, noPrice); pd.Unread != "conversion_price" || d.ConversionPrice != 0 {
		t.Fatalf("missing price row: unread=%q price=%d", pd.Unread, d.ConversionPrice)
	}
	garbled := strings.NewReplacer("| 3,000,000,000", "| 별첨 참조", "주식수 | 2,018,842", "주식수 | 별첨 참조").Replace(micoBioMedCB)
	if pd, _ := parseBondDoc(t, "20241231000001", issue, garbled); pd.Unread != "principal,new_shares" {
		t.Fatalf("garbled rows: unread=%q", pd.Unread)
	}
	dashed := strings.Replace(micoBioMedCB, "전환가액 (원/주) | 1,486", "전환가액 (원/주) | -", 1)
	if pd, d := parseBondDoc(t, "20241231000001", issue, dashed); pd.Unread != "" || d.ConversionPrice != 0 {
		t.Fatalf("an explicit dash is a stated zero: unread=%q price=%d", pd.Unread, d.ConversionPrice)
	}
	if pd, _ := parseBondDoc(t, "20241227000604", "주요사항보고서(자기전환사채만기전취득결정)", "취득 사유 | 사채권자와의 합의"); pd.Unread != "" {
		t.Fatalf("retirement filings have no required terms: unread=%q", pd.Unread)
	}
	if pd, _ := parseBondDoc(t, "20260401000001", "전환가액의조정(전환사채)", "조정전 전환가액 10,000원\n조정사유 시가하락"); pd.Unread != "conversion_price" {
		t.Fatalf("refix without the new price: unread=%q", pd.Unread)
	}
}

func TestMezzanineTitleClassification(t *testing.T) {
	kinds := map[string]EventKind{
		"주요사항보고서(자기전환사채매도결정)":       EventResale,
		"[기재정정]주요사항보고서(자기전환사채매도결정)": EventResale,
		"주요사항보고서(자기전환사채만기전취득결정)":    EventRetire,
		"주요사항보고서(전환사채권발행결정)":        EventIssue,
		"주요사항보고서(신주인수권부사채권발행결정)":    EventIssue,
		"전환가액의조정(전환사채)":             EventRefix,
		"[첨부추가]주요사항보고서(교환사채권발행결정)":  EventIssue,
	}
	for title, want := range kinds {
		if _, d := parseBondDoc(t, "20241216000001", title, "본문"); d.Kind != want {
			t.Fatalf("%s classified as %q, want %q", title, d.Kind, want)
		}
	}
	for _, title := range []string{"주요사항보고서(제3자의전환사채매수선택권행사)", "주요사항보고서(전환사채매수선택권행사자지정)"} {
		if (Parser{}).Matches(title) {
			t.Fatalf("%s is a call-option notice, not a bond issue", title)
		}
	}
}

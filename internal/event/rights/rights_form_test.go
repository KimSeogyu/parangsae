package rights

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type offeringForm struct {
	common, method, confirmed, planned, recordDate, ratio string
}

func amendedOffering(coverRows string, f offeringForm, notes string) string {
	price := "6. 신주 발행가액 | 보통주식 (원) | " + f.confirmed + "\n기타주식 (원) | -\n"
	schedule := "8. 제3자배정에 대한 정관의 근거 | 정관 제10조\n"
	if f.recordDate != "" {
		price = "6. 신주 발행가액 | 확정발행가 | 보통주식 (원) | " + f.confirmed + "\n기타주식 (원) | -\n" +
			"예정발행가 | 보통주식 (원) | " + f.planned + " | 확정예정일 | 2025년 02월 21일\n기타주식 (원) | - | 확정예정일 | -\n"
		schedule = "8. 신주배정기준일 | " + f.recordDate + "\n9. 1주당 신주배정주식수 (주) | " + f.ratio + "\n"
	}
	return "주요사항보고서(유상증자결정)\n2.9\n정 정 신 고 (보고)\n1. 정정대상 공시서류 :\n주요사항보고서(유상증자결정)\n3. 정정사항\n항 목 | 정정사유 | 정 정 전 | 정 정 후\n" +
		coverRows +
		"주요사항보고서 / 거래소 신고의무 사항\n금융위원회 / 한국거래소 귀중 | 2024년 11월 14일\n유상증자 결정\n" +
		"1. 신주의 종류와 수 | 보통주식 (주) | " + f.common + "\n기타주식 (주) | -\n2. 1주당 액면가액 (원) | 500\n" +
		"3. 증자전 발행주식총수 (주) | 보통주식 (주) | 74,511,166\n기타주식 (주) | -\n5. 증자방식 | " + f.method + "\n" +
		price + "7. 발행가 산정방법 | 24. 기타 투자판단에 참고할 사항 참조\n" + schedule +
		"24. 기타 투자판단에 참고할 사항\n" + notes
}

func parseOffering(t *testing.T, rceptNo, plainText string) (event.ParsedDisclosure, RightsOfferingDoc) {
	t.Helper()
	pd, err := Parser{}.Parse(event.DisclosureInput{RceptNo: rceptNo, RceptDt: rceptNo[:8], StockCode: "010170", ReportName: "[기재정정]주요사항보고서(유상증자결정)", PlainText: plainText})
	if err != nil {
		t.Fatal(err)
	}
	return pd, pd.Detail.(RightsOfferingDoc)
}

func TestRightsAmendmentUsesPostAmendmentValues(t *testing.T) {
	const shareholders = "주주배정후 실권주 일반공모"
	type terms struct {
		shares, price int64
		record, ex    timeline.Date
	}
	cases := []struct {
		name, rceptNo, cover, notes string
		form                        offeringForm
		want                        terms
	}{
		{
			"seoulliger_issue_price", "20241231000344",
			"1. 신주의 종류와 수(보통주식) | 유상증자 금액 및 참여자 변경 등에 따른 변경 | 14,925,371주 | 36,363,630주\n4. 자금조달의 목적 - 운영자금 (원) | 9,999,998,570원 | 19,999,996,500원\n6. 신주 발행가액(보통주식) | 670원 | 550원\n", "",
			offeringForm{common: "36,363,630", method: "제3자배정증자", confirmed: "550"},
			terms{shares: 36_363_630, price: 550},
		},
		{
			"taihan_fiber_planned_price", "20241226000133",
			"4. 자금조달의 목적 | 1차발행가액확정에 따른정정\n시설자금 (원) | -\n6. 신주 발행가액\n예정발행가 | 보통주식 (원) | 656\n기타주식 (원) | -\n예정발행가 | 보통주식 (원) | 563\n기타주식 (원) | -\n", "",
			offeringForm{common: "35,000,000", method: shareholders, confirmed: "-", planned: "563", recordDate: "2024년 12월 30일", ratio: "0.46972825"},
			terms{shares: 35_000_000, price: 563, record: timeline.MakeDate(2024, time.December, 30), ex: timeline.MakeDate(2024, time.December, 27)},
		},
		{
			"alchera_planned_price", "20241220000170",
			"6. 신주발행가액-예정발행가-보통주식(원) | 예정발행가-보통주식(원) : 1,030원 | 예정발행가-보통주식(원) : 1,135원\n", "",
			offeringForm{common: "15,000,000", method: "주주배정증자", confirmed: "-", planned: "1,135", recordDate: "2024년 12월 24일", ratio: "0.60643998"},
			terms{shares: 15_000_000, price: 1_135, record: timeline.MakeDate(2024, time.December, 24), ex: timeline.MakeDate(2024, time.December, 23)},
		},
		{
			"xplus_share_count", "20241217000458",
			"1. 신주의 종류와 수 | 제3자배정 대상자 변경에 따른 발행주식수 변경 | 보통주식 (주)17,304,189 | 보통주식 (주)14,025,500\n", "",
			offeringForm{common: "14,025,500", method: "제3자배정증자", confirmed: "549"},
			terms{shares: 14_025_500, price: 549},
		},
		{
			"hyundai_motor_securities_record_date", "20241224000481",
			"※ 금번 주요사항보고서 정정은 유상증자 일정 변경 및 자진기재 정정에 따른 것입니다.\n6. 신주발행가액 확정예정일 | 유상증자 일정 변경에 따른기재정정 | 2025년 02월 07일 | 2025년 02월 21일\n8. 신주배정기준일 | 유상증자 일정 변경에 따른기재정정 | 2025년 01월 03일 | 2025년 01월 15일\n", "",
			offeringForm{common: "30,120,482", method: shareholders, confirmed: "-", planned: "6,640", recordDate: "2025년 01월 15일", ratio: "0.6994770004"},
			terms{shares: 30_120_482, price: 6_640, record: timeline.MakeDate(2025, time.January, 15), ex: timeline.MakeDate(2025, time.January, 14)},
		},
		{
			"mastern_confirmed_price", "20241217000259",
			"1. 신주의 종류와 주식수 - 보통주식(주) | 청약 결과에 따른 정정 | 6,141,249 | 3,925,307\n", "기 준 주 가 | 2,171 | = 총 거래대금 / 총 거래량\n예 정 발 행 가 액 | 1,954 | 호가단위미만은 호가단위 절상\n",
			offeringForm{common: "3,925,307", method: "주주우선공모증자", confirmed: "1,486", planned: "-", recordDate: "2024년 11월 13일", ratio: "0.23104774"},
			terms{shares: 3_925_307, price: 1_486, record: timeline.MakeDate(2024, time.November, 13), ex: timeline.MakeDate(2024, time.November, 12)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := amendedOffering(tc.cover, tc.form, tc.notes)
			for layout, plain := range map[string]string{"rows": text, "one_cell_per_line": strings.ReplaceAll(text, " | ", "\n")} {
				pd, d := parseOffering(t, tc.rceptNo, plain)
				if got := (terms{d.NewShares.Ticks() / fixed.Scale, d.IssuePrice.Ticks() / fixed.Scale, d.RecordDate, d.ExRightsDate}); got != tc.want {
					t.Fatalf("%s: terms = %+v, want %+v", layout, got, tc.want)
				}
				if d.IsWithdrawn || pd.Unread != "" {
					t.Fatalf("%s: withdrawn=%v unread=%q", layout, d.IsWithdrawn, pd.Unread)
				}
			}
		})
	}
}

func TestRightsAmendmentDiscountComesFromRestatedBody(t *testing.T) {
	form := offeringForm{common: "11,976,047", method: "제3자배정증자", confirmed: "501"}
	text := amendedOffering("20. 기타 투자판단에 참고할 사항1) 신주의 발행가액 | 기입오류 | ~ 할인율 10% 적용하여 발행가액을 산정하였습니다. | ~ 할인율 6% 적용하여 발행가액을 산정하였습니다.\n", form, "1) 신주의 발행가액 : 할인율 6% 적용하여 발행가액을 산정하였습니다.\n")
	for layout, plain := range map[string]string{"rows": text, "one_cell_per_line": strings.ReplaceAll(text, " | ", "\n")} {
		if _, d := parseOffering(t, "20241217000054", plain); d.DiscountBps.Int64() != 600 {
			t.Fatalf("%s: discount = %d bps, want 600", layout, d.DiscountBps.Int64())
		}
	}
}

func TestRightsAmendmentWithdrawalIsReadFromTheCover(t *testing.T) {
	dashed := offeringForm{common: "-", method: "제3자배정증자", confirmed: "-"}
	covers := map[string]string{
		"20241219000513": "유상증자 결정 | 인수회사((주)드림캐슬종합건설)의 유상증자 납입 철회에 따른 철회 | 유상증자 결정 | 유상증자 철회\n",
		"20241216000318": "유상증자 결정 | 최대주주 변경을 수반하는 주식 양수도 계약 해제로 인한 발행 조건 미충족 | 유상증자 결정 | 유상증자 결정 철회\n",
	}
	for rceptNo, cover := range covers {
		if pd, d := parseOffering(t, rceptNo, amendedOffering(cover, dashed, "")); !d.IsWithdrawn || pd.Unread != "" {
			t.Fatalf("%s: withdrawn=%v unread=%q, want a readable withdrawal", rceptNo, d.IsWithdrawn, pd.Unread)
		}
	}
	active := offeringForm{common: "12,371,135", method: "제3자배정증자", confirmed: "970"}
	if _, d := parseOffering(t, "20241217000433", amendedOffering("9. 납입일 | 납입자 변경 | 2024년 12월 17일 | 2025년 01월 17일\n", active, "당사에 투자 철회 및 납입자 변경 요청하였습니다.\n")); d.IsWithdrawn {
		t.Fatal("an investor withdrawal that changes the subscriber is not an offering withdrawal")
	}
}

func TestRightsReportsUnreadDecisionTerms(t *testing.T) {
	complete := offeringForm{common: "30,120,482", method: "주주배정후 실권주 일반공모", confirmed: "-", planned: "6,640", recordDate: "2025년 01월 15일", ratio: "0.69"}
	garbledDate, noDate, noMethod := complete, complete, complete
	garbledDate.recordDate = "추후 공시"
	noDate.recordDate = "-"
	noMethod.method = "별첨 참조"
	noShares, noPrice, undecided := complete, complete, complete
	noShares.common = "별첨 참조"
	noPrice.planned = "별첨 참조"
	undecided.common, undecided.planned = "-", "미정"
	thirdParty := offeringForm{common: "12,371,135", method: "제3자배정증자", confirmed: "별첨 참조"}
	thirdPartyUndecided := thirdParty
	thirdPartyUndecided.confirmed = "-"
	cases := []struct {
		name string
		form offeringForm
		want string
	}{
		{"complete", complete, ""},
		{"unreadable_record_date", garbledDate, "record_date"},
		{"record_date_stated_as_none", noDate, ""},
		{"unreadable_method", noMethod, "method"},
		{"unreadable_share_count", noShares, "new_shares"},
		{"unreadable_planned_price", noPrice, "issue_price"},
		{"size_and_price_stated_as_undecided", undecided, ""},
		{"unreadable_third_party_price", thirdParty, "issue_price"},
		{"third_party_price_stated_as_none", thirdPartyUndecided, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := amendedOffering("", tc.form, "")
			for layout, plain := range map[string]string{"rows": text, "one_cell_per_line": strings.ReplaceAll(text, " | ", "\n")} {
				if pd, _ := parseOffering(t, "20241224000481", plain); pd.Unread != tc.want {
					t.Fatalf("%s: unread = %q, want %q", layout, pd.Unread, tc.want)
				}
			}
		})
	}
}

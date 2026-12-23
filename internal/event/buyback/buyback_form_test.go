package buyback

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const buybackCover = "주요사항보고서 / 거래소 신고의무 사항\n금융위원회 / 한국거래소 귀중 | 2024 년 12 월 27 일\n"

const buybackAppendix = `11. 기타 투자판단에 참고할 사항
【자기주식 취득금액 한도】
2. 직전 사업연도말 이후 자기주식 취득금액 | 42,451,236
5. 신탁계약의 계약금액 | 3,527,539,761
6. 직전 사업연도말 이후 자기주식 처분시 처분주식의 취득원가 (이동평균법 적용) | 2,436,782,838
`

func parseBuyback(t *testing.T, rceptNo, reportName, plainText string) (event.ParsedDisclosure, Doc) {
	t.Helper()
	pd, err := Parser{}.Parse(event.DisclosureInput{RceptNo: rceptNo, RceptDt: rceptNo[:8], StockCode: "068270", ReportName: reportName, PlainText: plainText})
	if err != nil {
		t.Fatal(err)
	}
	return pd, pd.Detail.(Doc)
}

func TestBuybackFormAmountsAndPeriods(t *testing.T) {
	day := timeline.MakeDate
	type terms struct {
		action        ActionKind
		shares, other int64
		amount        int64
		start, end    timeline.Date
	}
	cases := []struct {
		name, rceptNo, reportName, plainText string
		want                                 terms
	}{
		{
			"celltrion_acquire", "20241227000212", "주요사항보고서(자기주식취득결정)",
			buybackCover + "자기주식 취득 결정\n1. 취득예정주식(주) | 보통주식 | 546,747\n기타주식 | -\n2. 취득예정금액(원) | 보통주식 | 100,000,026,300\n기타주식 | -\n3. 취득예상기간 | 시작일 | 2024년 12월 30일\n종료일 | 2025년 03월 28일\n4. 보유예상기간 | 시작일 | -\n" + buybackAppendix,
			terms{ActionAcquire, 546_747, 0, 100_000_026_300, day(2024, time.December, 30), day(2025, time.March, 28)},
		},
		{
			"seobu_tnd_amendment_reads_restated_body", "20241220000633", "[기재정정]주요사항보고서(자기주식취득결정)",
			"3. 정정사항\n항 목 | 정정사유 | 정 정 전 | 정 정 후\n3. 취득예상기간 | 기재정정 | 시작일 : 2024년 12월 23일 종료일 : 2025년 03월 22일 | 시작일 : 2024년 12월 21일 종료일 : 2025년 03월 20일\n" + buybackCover + "자기주식 취득 결정\n1. 취득예정주식(주) | 보통주식 | 1,000,000\n기타주식 | -\n2. 취득예정금액(원) | 보통주식 | 5,310,000,000\n기타주식 | -\n3. 취득예상기간 | 시작일 | 2024.12.21\n종료일 | 2025.03.20\n" + buybackAppendix,
			terms{ActionAcquire, 1_000_000, 0, 5_310_000_000, day(2024, time.December, 21), day(2025, time.March, 20)},
		},
		{
			"gaon_cable_amended_disposal_skips_cover_prose", "20241219000379", "[기재정정]주요사항보고서(자기주식처분결정)",
			"3. 정정사항\n항 목 | 정정사유 | 정 정 전 | 정 정 후\n11. 기타 투자판단에 참고할 사항(상기 3.처분예정금액) | 내용추가 | - 상기 3) \"처분예정금액\"은 처분예정주식의 수에 처분대상가격을 곱하여 산정한 금액\n" + buybackCover + "자기주식 처분 결정\n1. 처분예정주식(주) | 보통주식 | 229,298\n기타주식 | -\n3. 처분예정금액(원) | 보통주식 | 7,750,272,400\n기타주식 | -\n4. 처분예정기간 | 시작일 | 2024년 12월 23일\n종료일 | 2025년 02월 19일\n" + buybackAppendix,
			terms{ActionDispose, 229_298, 0, 7_750_272_400, day(2024, time.December, 23), day(2025, time.February, 19)},
		},
		{
			"bioplus_preferred_only_acquire", "20241216000362", "주요사항보고서(자기주식취득결정)",
			buybackCover + "자기주식 취득 결정\n1. 취득예정주식(주) | 보통주식 | -\n기타주식 | 829,012\n2. 취득예정금액(원) | 보통주식 | -\n기타주식 | 6,263,580,280\n3. 취득예상기간 | 시작일 | 2024년 12월 24일\n종료일 | 2024년 12월 24일\n" + buybackAppendix,
			terms{ActionAcquire, 0, 829_012, 0, day(2024, time.December, 24), day(2024, time.December, 24)},
		},
		{
			"maeil_trust_ignores_appendix_cost_row", "20241227000739", "주요사항보고서(자기주식취득신탁계약체결결정)",
			buybackCover + "자기주식취득 신탁계약 체결 결정\n1. 계약금액(원) | 4,000,000,000\n2. 계약기간 | 시작일 | 2024년 12월 27일\n종료일 | 2025년 06월 26일\n" + buybackAppendix,
			terms{ActionTrust, 0, 0, 4_000_000_000, day(2024, time.December, 27), day(2025, time.June, 26)},
		},
		{
			"koreit_trust_extension_reads_new_period", "20241218000439", "[연장결정]주요사항보고서(자기주식취득신탁계약체결결정)",
			"3. 정정사항\n항 목 | 정 정 전 | 정 정 후\n2. 계약기간 | 2023년 04월 24일 ~ 2025년 01월 03일 | 2025년 01월 04일~2027년 01월 03일\n5. 신탁계약의 계약금액 | 3,527,539,761\n" + buybackCover + "자기주식취득 신탁계약 체결 결정\n1. 계약금액(원) | 10,459,446,011\n2. 계약기간 | 시작일 | 2025년 01월 04일\n종료일 | 2027년 01월 03일\n" + buybackAppendix,
			terms{ActionTrustExtend, 0, 0, 10_459_446_011, day(2025, time.January, 4), day(2027, time.January, 3)},
		},
		{
			"unidbtplus_trust_termination", "20261222000326", "주요사항보고서(자기주식취득신탁계약해지결정)",
			buybackCover + "자기주식취득 신탁계약 해지 결정\n1. 계약금액(원) | 해지 전 | 7,500,000,000\n해지 후 | 0\n2. 해지 전 계약기간 | 시작일 | 2026년 06월 22일\n종료일 | 2026년 12월 22일\n8. 해지예정주식(주) | 보통주식 | 2,085,046\n기타주식 | -\n" + buybackAppendix,
			terms{ActionTrustTerminate, 2_085_046, 0, 7_500_000_000, day(2026, time.June, 22), day(2026, time.December, 22)},
		},
		{
			"cancellation_class_rows", "20260401000001", "주식소각결정(자기주식)",
			"주식 소각 결정\n1. 소각할 주식의 종류와 수 | 보통주식 (주) | 1,234,567\n종류주식 (주) | -\n4. 소각예정금액(원) | 80,000,000,000\n",
			terms{ActionCancel, 1_234_567, 0, 80_000_000_000, timeline.Date{}, timeline.Date{}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for layout, plain := range map[string]string{"rows": tc.plainText, "one_cell_per_line": strings.ReplaceAll(tc.plainText, " | ", "\n")} {
				pd, d := parseBuyback(t, tc.rceptNo, tc.reportName, plain)
				if got := (terms{d.Action, d.Shares, d.OtherShares, d.AmountKRW, d.StartDate, d.EndDate}); got != tc.want {
					t.Fatalf("%s: terms = %+v, want %+v", layout, got, tc.want)
				}
				if pd.Unread != "" {
					t.Fatalf("%s: complete form reported unread fields %q", layout, pd.Unread)
				}
			}
		})
	}
}

func TestAmendedTrustExtensionStaysAnExtension(t *testing.T) {
	const contractTitle = "[기재정정]주요사항보고서(자기주식취득신탁계약체결결정)"
	form := func(amount, notes string) string {
		return buybackCover + "자기주식취득 신탁계약 체결 결정\n1. 계약금액(원) | " + amount + "\n2. 계약기간 | 시작일 | 2025년 01월 04일\n종료일 | 2027년 01월 03일\n9. 기타 투자판단에 참고할 사항\n" + notes
	}
	cases := []struct {
		name, rceptNo, reportName, plainText string
		want                                 ActionKind
		amount                               int64
	}{
		{
			"koreit_holdings_correction", "20241219000413", contractTitle,
			"정 정 신 고 (보고)\n2024년 12월 19일\n1. 정정대상 공시서류 : 자기주식취득 신탁계약 연장결정\n2. 정정대상 공시서류의 최초제출일 : 2020년 3월 16일\n3. 정정사항\n항 목 | 정정사유 | 정 정 전 | 정 정 후\n【신탁계약 체결 전 자기주식 보유현황】 | 기재오류 | 신탁계약에 의한 취득-소계(b)-보통주식 | - | 신탁계약에 의한 취득-소계(b)-보통주식 | 37,042,007\n" + form("20,000,000,000", "- 상기 공시사항은 2024년 3월 6일 공시한 자기주식 취득을 위한 신탁계약의 연장에 관한 사항입니다.\n"),
			ActionTrustExtend, 20_000_000_000,
		},
		{
			"koreit_reference_date_correction", "20241219000447", contractTitle,
			"정 정 신 고 (보고)\n2024년 12월 19일\n1. 정정대상 공시서류 : 자기주식취득 신탁계약 연장결정\n2. 정정대상 공시서류의 최초제출일 : 2013년 4월 19일\n3. 정정사항\n항 목 | 정정사유 | 정 정 전 | 정 정 후\n9. 기타 투자판단에 참고할 사항 | 기재오류 | - 상기 공시사항은 2021년 04월 14일 공시한 자기주식취득을 위한 신탁계약의 연장에 관한 사항입니다. | - 상기 공시사항은 2023년 04월 19일 공시한 자기주식취득을 위한 신탁계약의 연장에 관한 사항입니다.\n" + form("10,459,446,011", ""),
			ActionTrustExtend, 10_459_446_011,
		},
		{
			"title_on_the_next_line", "20241219000432", contractTitle,
			"1. 정정대상 공시서류 :\n자기주식취득 신탁계약 연장 결정\n2. 정정대상 공시서류의 최초제출일 : 2023년 1월 5일\n" + form("8,000,000,000", ""),
			ActionTrustExtend, 8_000_000_000,
		},
		{
			"title_in_the_next_cell", "20261221000001", contractTitle,
			"1. 정정대상 공시서류 : | 자기주식취득 신탁계약 연장결정\n2. 정정대상 공시서류의 최초제출일 : | 2026년 01월 05일\n" + form("8,000,000,000", ""),
			ActionTrustExtend, 8_000_000_000,
		},
		{
			"correction_of_a_new_contract", "20241219000999", contractTitle,
			"1. 정정대상 공시서류 : 주요사항보고서(자기주식취득 신탁계약 체결 결정)\n2. 정정대상 공시서류의 최초제출일 : 2024년 12월 18일\n" + form("4,000,000,000", "- 계약 만기 시 신탁계약 연장결정을 할 수 있습니다.\n"),
			ActionTrust, 4_000_000_000,
		},
		{
			"correction_of_a_termination", "20241219000998", "[기재정정]주요사항보고서(자기주식취득신탁계약해지결정)",
			"1. 정정대상 공시서류 : 주요사항보고서(자기주식취득 신탁계약 해지 결정)\n" + form("4,000,000,000", ""),
			ActionTrustTerminate, 4_000_000_000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for layout, plain := range map[string]string{"rows": tc.plainText, "one_cell_per_line": strings.ReplaceAll(tc.plainText, " | ", "\n")} {
				if _, d := parseBuyback(t, tc.rceptNo, tc.reportName, plain); d.Action != tc.want || d.AmountKRW != tc.amount || !d.IsAmendment {
					t.Fatalf("%s: action=%s amount=%d amendment=%v, want %s %d", layout, d.Action, d.AmountKRW, d.IsAmendment, tc.want, tc.amount)
				}
			}
		})
	}
}

func TestBuybackFootnoteDateIsNotAShareCount(t *testing.T) {
	const footnote = "상기 '7. 보유현황'의 '기타취득 주식(주)'는 액면병합(1987.6.21)으로 인하여 취득한 단주입니다.- 당사는 24.06.24 주요사항보고(자기주식취득결정) 이후 주식분할을 실시했습니다.\n"
	for _, reportName := range []string{"주요사항보고서(자기주식취득결정)", "주식소각결정(자기주식)", "주요사항보고서(자기주식취득신탁계약해지결정)"} {
		if _, d := parseBuyback(t, "20241224000440", reportName, footnote); d.Shares != 0 || d.AmountKRW != 0 {
			t.Fatalf("%s read shares=%d amount=%d from a footnote", reportName, d.Shares, d.AmountKRW)
		}
	}
}

func TestBuybackBlankCommonCellsAreNotFilledFromTheOtherClass(t *testing.T) {
	rows := buybackCover + "자기주식 취득 결정\n1. 취득예정주식(주) | 보통주식\n기타주식 | 829,012\n2. 취득예정금액(원) | 보통주식\n기타주식 | 6,263,580,280\n3. 취득예상기간 | 시작일 | 2024년 12월 24일\n종료일 | 2024년 12월 24일\n" + buybackAppendix
	for layout, plain := range map[string]string{"rows": rows, "one_cell_per_line": strings.ReplaceAll(rows, " | ", "\n")} {
		pd, d := parseBuyback(t, "20241216000362", "주요사항보고서(자기주식취득결정)", plain)
		if d.Shares != 0 || d.AmountKRW != 0 || pd.Unread != "shares,amount" {
			t.Fatalf("%s: shares=%d amount=%d unread=%q, want an unread common purchase", layout, d.Shares, d.AmountKRW, pd.Unread)
		}
	}
}

func TestBuybackReportsUnreadTermsInsteadOfZero(t *testing.T) {
	cases := []struct {
		reportName, plainText, want string
	}{
		{"주요사항보고서(자기주식취득결정)", buybackCover + "1. 취득예정주식(주) | 보통주식 | 별첨 참조\n2. 취득예정금액(원) | 보통주식 | 별첨 참조\n" + buybackAppendix, "shares,amount"},
		{"주요사항보고서(자기주식취득결정)", buybackCover + "1. 취득예정주식(주) | 보통주식 | -\n2. 취득예정금액(원) | 보통주식 | -\n" + buybackAppendix, ""},
		{"주요사항보고서(자기주식취득결정)", buybackCover + "1. 취득예정주식(주) | 보통주식 | 별첨 참조\n2. 취득예정금액(원) | 보통주식 | -\n" + buybackAppendix, "shares"},
		{"주요사항보고서(자기주식취득결정)", buybackCover + "1. 취득예정주식(주) | 보통주식 | -\n2. 취득예정금액(원) | 보통주식 | 별첨 참조\n" + buybackAppendix, "amount"},
		{"주요사항보고서(자기주식취득결정)", buybackCover + "1. 취득예정주식(주) | 보통주식 | 100,000\n2. 취득예정금액(원) | 보통주식 | 별첨 참조\n" + buybackAppendix, ""},
		{"주요사항보고서(자기주식처분결정)", "본문 누락", "shares,amount"},
		{"주요사항보고서(자기주식취득신탁계약체결결정)", buybackCover + buybackAppendix, "amount"},
		{"주요사항보고서(자기주식취득신탁계약해지결정)", "신탁계약 기간만료에 의한 해지", ""},
		{"[연장결정]주요사항보고서(자기주식취득신탁계약체결결정)", "계약기간 연장", ""},
	}
	for _, tc := range cases {
		if pd, _ := parseBuyback(t, "20241227000212", tc.reportName, tc.plainText); pd.Unread != tc.want {
			t.Fatalf("%s %q: unread=%q, want %q", tc.reportName, tc.plainText, pd.Unread, tc.want)
		}
	}
}

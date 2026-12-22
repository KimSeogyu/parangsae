package opendart

import (
	"strings"
	"testing"
)

func lineageItem(corpCode, stockCode, filer, reportNm, rceptNo, rceptDt string, lines ...string) RawDisclosure {
	return RawDisclosure{
		Item: ListItem{
			CorpCode:  corpCode,
			StockCode: stockCode,
			FlrNm:     filer,
			ReportNm:  reportNm,
			RceptNo:   rceptNo,
			RceptDt:   rceptDt,
		},
		PlainText: strings.Join(lines, "\n"),
	}
}

func linkSupersedes(t *testing.T, items []RawDisclosure) map[string]string {
	t.Helper()
	linked, err := LinkAmendmentChains(items)
	if err != nil {
		t.Fatalf("LinkAmendmentChains: %v", err)
	}
	out := make(map[string]string, len(linked))
	for _, d := range linked {
		out[d.Item.RceptNo] = d.Supersedes
	}
	return out
}

func assertSupersedes(t *testing.T, got map[string]string, want map[string]string) {
	t.Helper()
	for rcept, parent := range want {
		if got[rcept] != parent {
			t.Errorf("%s supersedes %q, want %q", rcept, got[rcept], parent)
		}
	}
}

func rootronicTwoStepTender(amendmentHeader ...string) []RawDisclosure {
	mk := func(reportNm, rceptNo, rceptDt string, lines ...string) RawDisclosure {
		return lineageItem("00549925", "085370", "한앤코23호", reportNm, rceptNo, rceptDt, lines...)
	}
	amendment := append(append([]string{"정 정 신 고 (보고)", "1. 정정대상 공시서류 : 공개매수신고서"}, amendmentHeader...), "3. 정정사항", "공개매수기간 | 2023.07.17. - 2023.08.08.")
	return []RawDisclosure{
		mk("공개매수신고서", "20230609000002", "20230609",
			"공개매수기간 내에 보통주식으로 전환이 완료되어야 응모가 가능합니다.",
			"공개매수기간",
			"2023.06.09. - 2023.07.14.(결제일: 2023.07.18)"),
		mk("공개매수신고서", "20230717000001", "20230717",
			"(iii) 1차 공개매수(청약기간: 2023.06.09~2023.07.14.) 절차에서 응모된 주식",
			"공개매수기간",
			"2023.07.17. - 2023.08.08.(결제일: 2023.08.10.)"),
		mk("공개매수결과보고서", "20230718000244", "20230718",
			"4. 응모 및 매수현황",
			"5. 공개매수기간",
			"2023년 06월 09일 - 2023년 07월 14일 (36일간, 결제일: 2023년 07월 18일)"),
		mk("[기재정정]공개매수신고서", "20230719000154", "20230719", amendment...),
		mk("공개매수결과보고서", "20230810000563", "20230810",
			"5. 공",
			"개매수기간",
			"2023년 07월 17일 - 2023년 08월 08일 (23일간, 결제일: 2023년 08월 10일)"),
	}
}

func TestTenderResultLinksToTheOfferWhosePeriodItReports(t *testing.T) {
	want := map[string]string{
		"20230609000002": "",
		"20230717000001": "",
		"20230718000244": "20230609000002",
		"20230719000154": "20230717000001",
		"20230810000563": "20230719000154",
	}
	t.Run("amendment declares original filing date", func(t *testing.T) {
		assertSupersedes(t, linkSupersedes(t, rootronicTwoStepTender("2. 정정대상 공시서류의 최초제출일 : 2023년 07월 17일")), want)
	})
	t.Run("amendment without original filing date line", func(t *testing.T) {
		assertSupersedes(t, linkSupersedes(t, rootronicTwoStepTender()), want)
	})
}

func TestTenderSecondOfferFiledBeforeFirstResultStaysOpen(t *testing.T) {
	mk := func(reportNm, rceptNo, rceptDt string, lines ...string) RawDisclosure {
		return lineageItem("00561866", "115390", "ConsumerAdvantageLimited", reportNm, rceptNo, rceptDt, lines...)
	}
	got := linkSupersedes(t, []RawDisclosure{
		mk("공개매수신고서", "20240418000003", "20240418", "공개매수기간 | 2024.04.18 ~ 2024.05.14"),
		mk("공개매수신고서", "20240516000002", "20240516", "공개매수기간 | 2024.05.16 ~ 2024.06.05"),
		mk("공개매수결과보고서", "20240517000420", "20240517", "5. 공개매수기간 | 2024년 04월 18일 - 2024년 05월 14일 (27일간, 결제일: 2024년 05월 17일)"),
		mk("공개매수결과보고서", "20240610000291", "20240610", "5. 공개매수기간 | 2024년 05월 16일 - 2024년 06월 05일 (21일간, 결제일: 2024년 06월 10일)"),
	})
	assertSupersedes(t, got, map[string]string{
		"20240517000420": "20240418000003",
		"20240610000291": "20240516000002",
	})
}

func TestB001AmendmentLinksByOriginalFilingDate(t *testing.T) {
	mk := func(reportNm, rceptNo string, lines ...string) RawDisclosure {
		return lineageItem("00130383", "006730", "서부T&D", reportNm, rceptNo, "20241220", lines...)
	}
	got := linkSupersedes(t, []RawDisclosure{
		mk("주요사항보고서(자기주식취득결정)", "20241220000536",
			"주요사항보고서(자기주식 취득 결정)",
			"금융위원회 / 한국거래소 귀중 | 2024 년 12 월 20 일"),
		mk("주요사항보고서(자기주식처분결정)", "20241220000600",
			"주요사항보고서(자기주식 처분 결정)",
			"금융위원회 / 한국거래소 귀중 | 2024 년 12 월 20 일"),
		mk("[기재정정]주요사항보고서(자기주식취득결정)", "20241220000633",
			"주요사항보고서(자기주식 취득 결정)",
			"정 정 신 고 (보고)",
			"2024년 12월 20일",
			"1. 정정대상 공시서류 : 자기주식 취득 결정",
			"2. 정정대상 공시서류의 최초제출일 : 2024년 12월 20일",
			"3. 정정사항",
			"항 목 | 정정사유 | 정 정 전 | 정 정 후"),
	})
	assertSupersedes(t, got, map[string]string{
		"20241220000536": "",
		"20241220000600": "",
		"20241220000633": "20241220000536",
	})
}

func TestTrustExtensionCorrectionLinksToExtensionOfSameContract(t *testing.T) {
	mk := func(reportNm, rceptNo, rceptDt string, lines ...string) RawDisclosure {
		return lineageItem("00233653", "034830", "한국토지신탁", reportNm, rceptNo, rceptDt, lines...)
	}
	extension := func(rceptNo, original string) RawDisclosure {
		return mk("[연장결정]주요사항보고서(자기주식취득신탁계약체결결정)", rceptNo, "20241219",
			"자기주식취득 신탁계약 연장결정",
			"1. 정정대상 신고서의 최초제출일 : "+original,
			"2. 정정사유 : 계약만기에 따른 자기주식취득 신탁계약 연장 결정")
	}
	correction := func(rceptNo, original string) RawDisclosure {
		return mk("[기재정정]주요사항보고서(자기주식취득신탁계약체결결정)", rceptNo, "20241219",
			"1. 정정대상 공시서류 : 자기주식취득 신탁계약 연장결정",
			"2. 정정대상 공시서류의 최초제출일 : "+original,
			"3. 정정사항")
	}
	got := linkSupersedes(t, []RawDisclosure{
		extension("20241218000432", "2020년 3월 16일"),
		extension("20241218000435", "2010년 4월 22일"),
		extension("20241218000439", "2023년 4월 19일"),
		correction("20241219000413", "2020년 3월 16일"),
		correction("20241219000427", "2010년 4월 22일"),
		correction("20241219000447", "2013년 4월 19일"),
	})
	assertSupersedes(t, got, map[string]string{
		"20241218000432": "",
		"20241218000435": "",
		"20241218000439": "",
		"20241219000413": "20241218000432",
		"20241219000427": "20241218000435",
		"20241219000447": "",
	})
}

func TestRightsAmendmentChainsSeparateOfferings(t *testing.T) {
	sonid := func(rceptNo, rceptDt, original, shares, payBefore, payAfter string) RawDisclosure {
		return lineageItem("00363510", "060230", "제이케이시냅스", "[기재정정]주요사항보고서(유상증자결정)", rceptNo, rceptDt,
			"주요사항보고서(유상증자결정)",
			"소니드(주)",
			"정 정 신 고 (보고)",
			"1. 정정대상 공시서류 :",
			"주요사항보고서(유상증자결정)",
			"2. 정정대상 공시서류의 최초제출일 :",
			original,
			"3. 정정사항",
			"항 목 | 정정사유 | 정 정 전 | 정 정 후",
			"9. 납입일 | 납입일 변경 | "+payBefore+" | "+payAfter,
			"유상증자 결정",
			"1. 신주의 종류와 수 | 보통주식 (주) | "+shares,
			"9. 납입일 | "+payAfter)
	}
	got := linkSupersedes(t, []RawDisclosure{
		sonid("20241220000470", "20241220", "2024년 07월 23일", "5,928,854", "2024년 12월 20일", "2024년 12월 27일"),
		sonid("20241220000517", "20241220", "2024년 03월 15일", "2371542", "2024년 12월 20일", "2024년 12월 27일"),
		sonid("20241227000784", "20241230", "2024년 07월 23일", "5,928,854", "2024년 12월 27일", "2025년 01월 31일"),
		sonid("20241227000786", "20241230", "2024년 03월 15일", "2,371,542", "2024년 12월 27일", "2025년 01월 31일"),
		lineageItem("01228515", "270520", "앱튼", "주요사항보고서(유상증자결정)", "20261221000395", "20261222",
			"주요사항보고서(유상증자결정)",
			"금융위원회 / 한국거래소 귀중 | 2026 년 12 월 21 일",
			"1. 신주의 종류와 수 | 보통주식 (주) | 4,928,390"),
		lineageItem("01228515", "270520", "앱튼", "[기재정정]주요사항보고서(유상증자결정)", "20261221000397", "20261222",
			"정 정 신 고 (보고)",
			"1. 정정대상 공시서류 : | 주요사항보고서(유상증자결정)",
			"2. 정정대상 공시서류의 최초제출일 : | 2025년 09월 03일",
			"3. 정정사항",
			"1. 신주의 종류와 수 보통주식 | 제3자배정자 및 발행금액 변경 | 16,900,000 | 8,424,599",
			"1. 신주의 종류와 수 | 보통주식 (주) | 8,424,599"),
	})
	assertSupersedes(t, got, map[string]string{
		"20241220000470": "",
		"20241220000517": "",
		"20241227000784": "20241220000470",
		"20241227000786": "20241220000517",
		"20261221000395": "",
		"20261221000397": "",
	})
}

func TestDeclaredOriginalFilingDateAcceptsDARTLayouts(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"2. 정정대상 공시서류의 최초제출일 : 2024년 12월 20일\n3. 정정사항", "2024-12-20"},
		{"2. 정정대상 공시서류의 최초제출일 :\n2024년 03월 15일\n3. 정정사항", "2024-03-15"},
		{"2. 정정대상 공시서류의 최초제출일 : 2024년 04월\n29일\n3. 정정사항", "2024-04-29"},
		{"2. 정정대상 공시서류의 최초제출일 : | 2025년 09월 03일", "2025-09-03"},
		{"2. 정정대상 공시서류의 최초제출일 :\n2024 년 11 월 26 일", "2024-11-26"},
		{"1. 정정대상 신고서의 최초제출일 : 2023.08.02.", "2023-08-02"},
		{"주1) | 공개매수신고서 최초 제출일 전 영업일인 9/12 기준\n2. 정정대상 공시서류의 최초제출일 : 2024.12.13", "2024-12-13"},
	}
	for _, tc := range cases {
		got, ok := declaredOriginalFilingDate(tc.text)
		if !ok || got.ISO() != tc.want {
			t.Errorf("declaredOriginalFilingDate(%q) = %s, %v; want %s", tc.text, got.ISO(), ok, tc.want)
		}
	}
	for _, text := range []string{
		"공개매수신고서 최초 제출일 전 영업일인 2024년 9월 12일 기준",
		"2. 정정대상 공시서류의 최초제출일 : -\n2024년 12월 20일 이사회",
	} {
		if got, ok := declaredOriginalFilingDate(text); ok {
			t.Errorf("declaredOriginalFilingDate(%q) = %s, want no date", text, got.ISO())
		}
	}
}

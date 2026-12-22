package opendart

import (
	"strings"
	"testing"
)

type offeringDoc struct {
	reportNm    string
	rceptNo     string
	rceptDt     string
	declared    string
	corrections []string
	body        []string
}

func (o offeringDoc) lines() []string {
	var lines []string
	if o.declared != "" {
		lines = append(lines,
			"정 정 신 고 (보고)",
			"1. 정정대상 공시서류 : "+strings.TrimPrefix(o.reportNm, "[기재정정]"),
			"2. 정정대상 공시서류의 최초제출일 : "+o.declared,
			"3. 정정사항",
			"항 목 | 정정사유 | 정 정 전 | 정 정 후")
		lines = append(lines, o.corrections...)
	}
	return append(lines, o.body...)
}

func offeringBatch(corpCode, stockCode, filer string, docs ...offeringDoc) []RawDisclosure {
	out := make([]RawDisclosure, 0, len(docs))
	for _, d := range docs {
		out = append(out, lineageItem(corpCode, stockCode, filer, d.reportNm, d.rceptNo, d.rceptDt, d.lines()...))
	}
	return out
}

func rightsBody(shares, payment string) []string {
	return []string{
		"유상증자 결정",
		"1. 신주의 종류와 수 | 보통주식 (주) | " + shares,
		"기타주식 (주) | -",
		"5. 증자방식 | 제3자배정증자",
		"9. 납입일 | " + payment,
	}
}

func bondBody(series string) []string {
	return []string{
		"전환사채권 발행결정",
		"1. 사채의 종류 | 회차 | " + series + " | 종류 | 무기명식 이권부 무보증 사모 전환사채",
		"2. 사채의 권면(전자등록)총액 (원) | 7,000,000,000",
	}
}

func TestBondAmendmentLinksOnlyToTheSameSeries(t *testing.T) {
	const cb = "주요사항보고서(전환사채권발행결정)"
	got := linkSupersedes(t, offeringBatch("00364254", "085810", "알티캐스트",
		offeringDoc{reportNm: cb, rceptNo: "20241216000003", rceptDt: "20241216", body: bondBody("7")},
		offeringDoc{reportNm: cb, rceptNo: "20241216000004", rceptDt: "20241216", body: bondBody("8")},
		offeringDoc{reportNm: "[기재정정]" + cb, rceptNo: "20241223000433", rceptDt: "20241223", declared: "2024.12.13",
			corrections: []string{"12. 납입일 | 납일일 변경에 따른 일정 변경 | 2024년 12월 27일 | 2024년 12월 24일"},
			body:        bondBody("7")},
	))
	assertSupersedes(t, got, map[string]string{
		"20241216000003": "",
		"20241216000004": "",
		"20241223000433": "20241216000003",
	})
}

func TestOrphanBondAmendmentsOfDifferentSeriesStayUnlinked(t *testing.T) {
	const bw = "[기재정정]주요사항보고서(신주인수권부사채권발행결정)"
	amend := func(rceptNo, series string) offeringDoc {
		return offeringDoc{reportNm: bw, rceptNo: rceptNo, rceptDt: "20241230", declared: "2024.08.19",
			corrections: []string{"12. 납입일 | | 2024년 12월 30일 | 2025년 2월 13일"},
			body:        bondBody(series)}
	}
	got := linkSupersedes(t, offeringBatch("00157432", "043220", "티에스넥스젠",
		amend("20241230000358", "13"),
		amend("20241230000380", "14"),
		amend("20241230000407", "15"),
	))
	assertSupersedes(t, got, map[string]string{
		"20241230000358": "",
		"20241230000380": "",
		"20241230000407": "",
	})
}

func TestBondAmendmentWithUnreadableSeriesStaysUnlinked(t *testing.T) {
	const cb = "주요사항보고서(전환사채권발행결정)"
	got := linkSupersedes(t, offeringBatch("00364254", "085810", "알티캐스트",
		offeringDoc{reportNm: cb, rceptNo: "20241216000003", rceptDt: "20241216", body: bondBody("7")},
		offeringDoc{reportNm: "[기재정정]" + cb, rceptNo: "20241223000433", rceptDt: "20241223", declared: "2024.12.13", body: bondBody("제칠")},
	))
	assertSupersedes(t, got, map[string]string{"20241223000433": ""})
}

func TestBondAmendmentWithoutSeriesRowStaysUnlinked(t *testing.T) {
	const cb = "주요사항보고서(전환사채권발행결정)"
	got := linkSupersedes(t, offeringBatch("00364254", "085810", "알티캐스트",
		offeringDoc{reportNm: cb, rceptNo: "20241216000003", rceptDt: "20241216", body: bondBody("7")},
		offeringDoc{reportNm: "[기재정정]" + cb, rceptNo: "20241223000433", rceptDt: "20241223", declared: "2024.12.13",
			body: []string{"전환사채권 발행결정", "2. 사채의 권면(전자등록)총액 (원) | 15,000,000,000"}},
	))
	assertSupersedes(t, got, map[string]string{"20241223000433": ""})
}

func TestRightsAmendmentLinksToTheSameDayOfferingWithItsShareCount(t *testing.T) {
	const rights = "주요사항보고서(유상증자결정)"
	got := linkSupersedes(t, offeringBatch("00364254", "085810", "알티캐스트",
		offeringDoc{reportNm: rights, rceptNo: "20241216000001", rceptDt: "20241216", body: rightsBody("17,974,808", "2024년 12월 24일")},
		offeringDoc{reportNm: rights, rceptNo: "20241216000002", rceptDt: "20241216", body: rightsBody("12,721,306", "2024년 12월 24일")},
		offeringDoc{reportNm: "[기재정정]" + rights, rceptNo: "20241226000218", rceptDt: "20241226", declared: "2024-12-13",
			corrections: []string{"12. 신주의 상장 예정일 | 행정절차에 따른 신주 교부일 지연 | 2025년 01월 06일 | 2025년 01월 13일"},
			body:        rightsBody("17,974,808", "2024년 12월 24일")},
	))
	assertSupersedes(t, got, map[string]string{
		"20241216000001": "",
		"20241216000002": "",
		"20241226000218": "20241216000001",
	})
}

func TestRightsOrphanAmendmentsChainByPreAmendmentShareCount(t *testing.T) {
	const rights = "[기재정정]주요사항보고서(유상증자결정)"
	got := linkSupersedes(t, offeringBatch("00168021", "091440", "한울소재과학",
		offeringDoc{reportNm: rights, rceptNo: "20241220000639", rceptDt: "20241220", declared: "2024년 11월 08일",
			corrections: []string{"1. 신주의 종류와 수 - 보통주식(주) - 기타주식(주) | 제3자배정 대상자 요청에 따른 정정 | 2,431,119- | 1,944,903-"},
			body:        rightsBody("1,944,903", "2024년 12월 30일")},
		offeringDoc{reportNm: rights, rceptNo: "20241220000648", rceptDt: "20241220", declared: "2024년 11월 08일",
			corrections: []string{
				"1. 신주의 종류와 수 - 보통주식(주) - 기타주식(주) | 제3자배정 대상자 요청에 따른 정정 | 1,890,870- | 1,512,697-",
				"9. 납입일 | 2024년 12월 23일 | 2024년 12월 30일",
			},
			body: rightsBody("1,512,697", "2024년 12월 30일")},
		offeringDoc{reportNm: rights, rceptNo: "20241230000584", rceptDt: "20241230", declared: "2024년 11월 08일",
			corrections: []string{"20. 기타 투자판단에 참고할 사항 (2) 신주의 청약에 관한 사항 1) 신주의 청약일 | 제3자배정 대상자 변경에 따른 정정 | 2024년 12월 20일 | 2024년 12월 30일"},
			body:        rightsBody("1,944,903", "2024년 12월 30일")},
		offeringDoc{reportNm: rights, rceptNo: "20241230000590", rceptDt: "20241230", declared: "2024년 11월 08일",
			corrections: []string{"20. 기타투자판단에참고할사항 (2) 신주의 청약에 관한 사항 1) 신주의 청약일 | 제3자배정 대상자 변경에 따른 정정 | 2024년 12월 20일 | 2024년 12월 30일"},
			body:        rightsBody("1,512,697", "2024년 12월 30일")},
	))
	assertSupersedes(t, got, map[string]string{
		"20241220000639": "",
		"20241220000648": "",
		"20241230000584": "20241220000639",
		"20241230000590": "20241220000648",
	})
}

func TestRightsTranchesWithEqualShareCountsSplitOnPaymentDate(t *testing.T) {
	const rights = "[기재정정]주요사항보고서(유상증자결정)"
	tranche := func(rceptNo, rceptDt, shares, payBefore string) offeringDoc {
		return offeringDoc{reportNm: rights, rceptNo: rceptNo, rceptDt: rceptDt, declared: "2024.12.06",
			corrections: []string{"9. 납입일 | 납입일 변경에 따른 일정변경 | " + payBefore + " | 2025.02.14"},
			body:        rightsBody(shares, "2025.02.14")}
	}
	got := linkSupersedes(t, offeringBatch("01136916", "244460", "올리패스",
		tranche("20241226000404", "20241226", "1,773,049", "2024.12.26"),
		tranche("20241227000484", "20241227", "886,524", "2024.12.27"),
		tranche("20241227000494", "20241227", "886,524", "2024.12.30"),
	))
	assertSupersedes(t, got, map[string]string{
		"20241226000404": "",
		"20241227000484": "",
		"20241227000494": "",
	})
}

func TestRightsPaymentDateMatchToleratesMistypedYear(t *testing.T) {
	const rights = "주요사항보고서(유상증자결정)"
	got := linkSupersedes(t, offeringBatch("00137997", "006740", "블루산업개발",
		offeringDoc{reportNm: rights, rceptNo: "20241220000734", rceptDt: "20241220", body: rightsBody("3,629,760", "2024년 12월 27일")},
		offeringDoc{reportNm: "[기재정정]" + rights, rceptNo: "20241223000448", rceptDt: "20241223", declared: "2024년 12월 20일",
			corrections: []string{"20. 기타 투자판단에 참고할 사항 | 정정 | - | 추가"},
			body:        rightsBody("3,629,760", "2024년 12월 27일")},
		offeringDoc{reportNm: "[기재정정]" + rights, rceptNo: "20241224000612", rceptDt: "20241224", declared: "2024년 12월 20일",
			corrections: []string{"9. 납입일 | 신주발행금지가처분 결정으로 인한 정정 | 2025년 12월 27일 | -"},
			body:        rightsBody("3,629,760", "-")},
	))
	assertSupersedes(t, got, map[string]string{
		"20241223000448": "20241220000734",
		"20241224000612": "20241223000448",
	})
}

func TestRightsWithdrawalWithBlankedBodyLinksByOriginalFilingDate(t *testing.T) {
	const rights = "[기재정정]주요사항보고서(유상증자결정)"
	got := linkSupersedes(t, offeringBatch("00525934", "065560", "녹원씨엔아이",
		offeringDoc{reportNm: rights, rceptNo: "20241220000320", rceptDt: "20241220", declared: "2024년 12월 10일",
			corrections: []string{"12. 신주의 상장 예정일 | 신주발행금지가처분 소송 사실 확인에 따른 정정 | 2025년 01월 06일 | -"},
			body:        rightsBody("4,000,000", "2024년 12월 26일")},
		offeringDoc{reportNm: rights, rceptNo: "20241226000416", rceptDt: "20241226", declared: "2024년 12월 10일",
			corrections: []string{"유상증자 결정 | 신주발행금지 가처분 결정으로 인한 정정 | 유상증자 결정 | 유상증자 철회"},
			body:        rightsBody("-", "-")},
	))
	assertSupersedes(t, got, map[string]string{"20241226000416": "20241220000320"})
}

func TestRightsAmendmentWithUnreadableShareCountStaysUnlinked(t *testing.T) {
	const rights = "주요사항보고서(유상증자결정)"
	got := linkSupersedes(t, offeringBatch("01228515", "270520", "앱튼",
		offeringDoc{reportNm: rights, rceptNo: "20261221000395", rceptDt: "20261221", body: rightsBody("4,928,390", "2027년 01월 05일")},
		offeringDoc{reportNm: "[기재정정]" + rights, rceptNo: "20261222000100", rceptDt: "20261222", declared: "2026년 12월 21일",
			corrections: []string{"1. 신주의 종류와 수 | 발행주식수 변경 | 주1) 정정전 | 주2) 정정후"},
			body:        rightsBody("4,000,000", "2027년 01월 05일")},
	))
	assertSupersedes(t, got, map[string]string{"20261222000100": ""})
}

package opendart

import (
	"testing"
)

const (
	rightsReport = "주요사항보고서(유상증자결정)"
	bondReport   = "주요사항보고서(전환사채권발행결정)"
)

func TestAmendmentLinksToOriginalDisclosedAfterItsSubmissionDate(t *testing.T) {
	rights := rightsBody("5,000,000", "2024년 12월 24일")
	for _, tc := range []struct {
		name, reportNm      string
		original, disclosed string
		amendment, declared string
		body                []string
	}{
		{"000300 rights submitted before Chuseok", rightsReport, "20240913000834", "20240919", "20240923000395", "2024년 09월 13일", rights},
		{"000300 bond submitted before Chuseok", bondReport, "20240913000851", "20240919", "20240923000336", "2024년 09월 13일", bondBody("30")},
		{"four-day gap over a Monday holiday", rightsReport, "20240229002437", "20240304", "20240320000395", "2024년 02월 29일", rights},
		{"ordinary weekend", rightsReport, "20241213000834", "20241216", "20241223000395", "2024년 12월 13일", rights},
		{"disclosure date declared", rightsReport, "20240913000834", "20240919", "20240923000395", "2024년 09월 19일", rights},
		{"number issued after the holiday declares the prior trading day", rightsReport, "20240919000003", "20240919", "20240926000429", "2024년 09월 13일", rights},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := linkSupersedes(t, offeringBatch("00113261", "000300", "DH오토넥스",
				offeringDoc{reportNm: tc.reportNm, rceptNo: tc.original, rceptDt: tc.disclosed, body: tc.body},
				offeringDoc{reportNm: "[기재정정]" + tc.reportNm, rceptNo: tc.amendment, rceptDt: tc.amendment[:8], declared: tc.declared, body: tc.body},
			))
			assertSupersedes(t, got, map[string]string{tc.original: "", tc.amendment: tc.original})
		})
	}
}

func TestAmendmentDeclaringADateOutsideTheOriginalFilingWindowStaysUnlinked(t *testing.T) {
	body := rightsBody("5,000,000", "2024년 12월 24일")
	for _, tc := range []struct{ name, declared string }{
		{"before the trading day preceding submission", "2024년 09월 11일"},
		{"after disclosure", "2024년 09월 20일"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := linkSupersedes(t, offeringBatch("00113261", "000300", "DH오토넥스",
				offeringDoc{reportNm: rightsReport, rceptNo: "20240913000834", rceptDt: "20240919", body: body},
				offeringDoc{reportNm: "[기재정정]" + rightsReport, rceptNo: "20240923000395", rceptDt: "20240923", declared: tc.declared, body: body},
			))
			assertSupersedes(t, got, map[string]string{"20240923000395": ""})
		})
	}
}

func TestSameDayOriginalsDisclosedAfterAHolidaySplitOnShareCount(t *testing.T) {
	batch := func(first, second, amended string) []RawDisclosure {
		return offeringBatch("00113261", "000300", "DH오토넥스",
			offeringDoc{reportNm: rightsReport, rceptNo: "20240913000829", rceptDt: "20240919", body: rightsBody(first, "2024년 12월 24일")},
			offeringDoc{reportNm: rightsReport, rceptNo: "20240913000834", rceptDt: "20240919", body: rightsBody(second, "2024년 12월 24일")},
			offeringDoc{reportNm: "[기재정정]" + rightsReport, rceptNo: "20240923000395", rceptDt: "20240923", declared: "2024년 09월 13일", body: rightsBody(amended, "2024년 12월 24일")},
		)
	}
	t.Run("distinct share counts", func(t *testing.T) {
		assertSupersedes(t, linkSupersedes(t, batch("5,000,000", "7,000,000", "7,000,000")), map[string]string{"20240923000395": "20240913000834"})
	})
	t.Run("equal share counts", func(t *testing.T) {
		assertSupersedes(t, linkSupersedes(t, batch("5,000,000", "5,000,000", "5,000,000")), map[string]string{"20240923000395": ""})
	})
}

func TestLinkAmendmentChainsRejectsRceptNoWithoutASubmissionDate(t *testing.T) {
	_, err := LinkAmendmentChains(offeringBatch("00113261", "000300", "DH오토넥스",
		offeringDoc{reportNm: rightsReport, rceptNo: "20241399000834", rceptDt: "20240919", body: rightsBody("5,000,000", "2024년 12월 24일")},
	))
	if err == nil {
		t.Fatal("an rcept_no whose submission date does not exist must be reported")
	}
}

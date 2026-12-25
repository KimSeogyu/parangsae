package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func rightsDecisionText(recordDate string, correction ...string) string {
	return strings.Join(append(correction,
		"유상증자 결정",
		"1. 신주의 종류와 수 | 보통주식 (주) | 5,000,000",
		"5. 증자방식 | 주주배정증자",
		"8. 신주배정기준일 | "+recordDate,
		"9. 납입일 | 2024년 12월 24일",
	), "\n")
}

func postponedRightsBuyDates(t *testing.T, disclosedOn string) []string {
	t.Helper()
	const nm = "주요사항보고서(유상증자결정)"
	item := func(reportNm, rceptNo, rceptDt string) opendart.ListItem {
		return opendart.ListItem{CorpCode: "00113261", StockCode: "000300", FlrNm: "DH오토넥스", ReportNm: reportNm, RceptNo: rceptNo, RceptDt: rceptDt}
	}
	linked, err := opendart.LinkAmendmentChains([]opendart.RawDisclosure{
		{Item: item(nm, "20240913000834", disclosedOn), PlainText: rightsDecisionText("2024년 10월 18일")},
		{Item: item("[기재정정]"+nm, "20240926000429", "20240926"), PlainText: rightsDecisionText("2024년 11월 22일",
			"정 정 신 고 (보고)",
			"1. 정정대상 공시서류 : "+nm,
			"2. 정정대상 공시서류의 최초제출일 : 2024년 09월 13일",
			"3. 정정사항",
			"항 목 | 정정사유 | 정 정 전 | 정 정 후",
			"8. 신주배정기준일 | 일정 변경 | 2024년 10월 18일 | 2024년 11월 22일",
		)},
	})
	if err != nil {
		t.Fatal(err)
	}
	var w wp9Facts
	w.flatBars(wp9Sessions(timeline.MakeDate(2024, time.September, 2), 70), "000300", spec.MarketEquity, 5_000)
	for _, ld := range linked {
		p, err := rights.Parser{}.Parse(event.DisclosureInput{
			RceptNo: ld.Item.RceptNo, RceptDt: ld.Item.RceptNo[:8], StockCode: "000300",
			ReportName: ld.Item.ReportNm, PlainText: ld.PlainText,
		})
		if err != nil {
			t.Fatal(err)
		}
		w.disclosure(ld.AvailableTs, "000300", ld.Item.RceptNo, ld.Supersedes, p.Detail)
	}
	_, tel := wp9Run(t, &w, newRightsExchangeStrat())
	return wp9ISO(wp9FillDates(tel, "000300", spec.SideBuy))
}

func TestPostponedRightsOfferingTradesOnlyTheAmendedExRightsDate(t *testing.T) {
	t.Parallel()
	for name, disclosedOn := range map[string]string{
		"disclosed on the submission date":  "20240913",
		"disclosed after the Chuseok break": "20240919",
	} {
		if buys := postponedRightsBuyDates(t, disclosedOn); !slices.Equal(buys, []string{"2024-11-22"}) {
			t.Errorf("%s: buys=%v, want only 2024-11-22", name, buys)
		}
	}
}

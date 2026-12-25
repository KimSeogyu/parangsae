package governance

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestGovernanceParserDividendAGMAudit(t *testing.T) {
	p := Parser{}
	div, err := p.Parse(event.DisclosureInput{RceptNo: "20260201000001", RceptDt: "20260201", StockCode: "005930", CorpName: "삼성전자", ReportName: "현금ㆍ현물배당결정", PlainText: "1주당 배당금 1,500원\n배당기준일 2026-03-31"})
	if err != nil {
		t.Fatal(err)
	}
	d1 := div.Detail.(Doc)
	if div.Family != event.FamilyGovernance || div.AvailableTs != 0 || d1.DisclosureFamily() != event.FamilyGovernance || d1.Kind != EventDividend || d1.DPS != 1500 || d1.RecordDate != timeline.MakeDate(2026, time.March, 31) {
		t.Fatalf("unexpected dividend doc: %+v", d1)
	}

	agm, err := p.Parse(event.DisclosureInput{RceptNo: "20260210000002", RceptDt: "20260210", StockCode: "005930", CorpName: "삼성전자", ReportName: "주주총회소집결의", PlainText: "집중투표제 도입 및 주주제안 안건 상정"})
	if err != nil {
		t.Fatal(err)
	}
	d2 := agm.Detail.(Doc)
	if d2.Kind != EventAGM || !d2.HasCumulativeVoting || !d2.HasShareholderProposal {
		t.Fatalf("unexpected AGM doc: %+v", d2)
	}

	aud, err := p.Parse(event.DisclosureInput{RceptNo: "20260320000003", RceptDt: "20260320", StockCode: "005930", CorpName: "삼성전자", ReportName: "감사보고서제출", PlainText: "감사의견: 의견거절"})
	if err != nil {
		t.Fatal(err)
	}
	if aud.Detail.(Doc).AuditOpinion != "disclaimer" {
		t.Fatalf("unexpected audit doc: %+v", aud.Detail)
	}
}

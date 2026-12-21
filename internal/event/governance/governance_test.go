package governance

import (
	"testing"
	"time"

	"parangsae/internal/event"
	"parangsae/internal/timeline"
)

func TestGovernanceParserDividendAGMAudit(t *testing.T) {
	p := Parser{}
	div, err := p.Parse(
		"20260201000001", "20260201", "005930", "삼성전자",
		"현금ㆍ현물배당결정",
		"1주당 배당금 1,500원\n배당기준일 2026-03-31",
	)
	if err != nil {
		t.Fatal(err)
	}
	d1 := div.Detail.(Doc)
	if div.Family != event.FamilyGovernance || d1.Kind != EventDividend || d1.DPS != 1500 || d1.RecordDate != timeline.MakeDate(2026, time.March, 31) {
		t.Fatalf("unexpected dividend doc: %+v", d1)
	}

	agm, err := p.Parse(
		"20260210000002", "20260210", "005930", "삼성전자",
		"주주총회소집결의",
		"집중투표제 도입 및 주주제안 안건 상정",
	)
	if err != nil {
		t.Fatal(err)
	}
	d2 := agm.Detail.(Doc)
	if d2.Kind != EventAGM || !d2.HasCumulativeVoting || !d2.HasShareholderProposal {
		t.Fatalf("unexpected AGM doc: %+v", d2)
	}

	aud, err := p.Parse(
		"20260320000003", "20260320", "005930", "삼성전자",
		"감사보고서제출",
		"감사의견: 의견거절",
	)
	if err != nil {
		t.Fatal(err)
	}
	if aud.Detail.(Doc).AuditOpinion != "disclaimer" {
		t.Fatalf("unexpected audit doc: %+v", aud.Detail)
	}
}

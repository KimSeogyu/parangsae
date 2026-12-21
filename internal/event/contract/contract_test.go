package contract

import (
	"testing"

	"parangsae/internal/event"
)

func TestContractParserAwardAndTermination(t *testing.T) {
	p := Parser{}
	pd, err := p.Parse(
		"20260402000001", "20260402", "012450", "한화에어로스페이스",
		"단일판매ㆍ공급계약체결",
		"단위: 백만원\n계약금액 150,000\n최근매출액 1,000,000\n매출액대비 15.0%\n계약기간 2026-04-01 ~ 2028-12-31",
	)
	if err != nil {
		t.Fatal(err)
	}
	doc := pd.Detail.(Doc)
	if pd.Family != event.FamilyContract || doc.ContractAmountKRW != 150_000_000_000 || !doc.HasPrevSales || doc.SalesRatioBps.Int64() != 1500 || doc.IsTerminated {
		t.Fatalf("unexpected contract doc: %+v", doc)
	}

	term, err := p.Parse(
		"20260420000002", "20260420", "012450", "한화에어로스페이스",
		"[기재정정]단일판매ㆍ공급계약체결",
		"최초 접수번호 20260402000001\n계약금액 150,000백만원\n정정사유: 계약해지",
	)
	if err != nil {
		t.Fatal(err)
	}
	td := term.Detail.(Doc)
	if !td.IsTerminated || !td.IsAmendment || term.Supersedes != "20260402000001" {
		t.Fatalf("unexpected termination doc: %+v sup=%s", td, term.Supersedes)
	}
}

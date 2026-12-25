package contract

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
)

func TestContractParserAwardAndTermination(t *testing.T) {
	p := Parser{}
	pd, err := p.Parse(event.DisclosureInput{RceptNo: "20260402000001", RceptDt: "20260402", StockCode: "012450", CorpName: "한화에어로스페이스", ReportName: "단일판매ㆍ공급계약체결", PlainText: "단위: 백만원\n계약금액 150,000\n최근매출액 1,000,000\n매출액대비 15.0%\n계약기간 2026-04-01 ~ 2028-12-31"})
	if err != nil {
		t.Fatal(err)
	}
	doc := pd.Detail.(Doc)
	if pd.Family != event.FamilyContract || pd.AvailableTs != 0 || doc.DisclosureFamily() != event.FamilyContract || doc.ContractAmountKRW != 150_000_000_000 || !doc.HasPrevSales || doc.SalesRatioBps.Int64() != 1500 || doc.IsTerminated {
		t.Fatalf("unexpected contract doc: %+v", doc)
	}

	large, err := p.Parse(event.DisclosureInput{RceptNo: "20260403000003", RceptDt: "20260403", StockCode: "012450", CorpName: "한화에어로스페이스", ReportName: "단일판매ㆍ공급계약체결", PlainText: "단위: 백만원\n계약금액 250,000\n최근매출액 100,000"})
	if err != nil {
		t.Fatal(err)
	}
	if ld := large.Detail.(Doc); ld.SalesRatioBps.Int64() != 25000 {
		t.Fatalf("expected >100%% sales ratio 25000 bps, got %d", ld.SalesRatioBps.Int64())
	}

	term, err := p.Parse(event.DisclosureInput{RceptNo: "20260420000002", RceptDt: "20260420", StockCode: "012450", CorpName: "한화에어로스페이스", ReportName: "[기재정정]단일판매ㆍ공급계약체결", PlainText: "최초 접수번호 20260402000001\n계약금액 150,000백만원\n정정사유: 계약해지"})
	if err != nil {
		t.Fatal(err)
	}
	td := term.Detail.(Doc)
	if !td.IsTerminated || !td.IsAmendment || term.Supersedes != "20260402000001" {
		t.Fatalf("unexpected termination doc: %+v sup=%s", td, term.Supersedes)
	}
}

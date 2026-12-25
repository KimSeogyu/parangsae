package ownership

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
)

func TestOwnershipParserMajor5AndInsider(t *testing.T) {
	p := Parser{}
	m5, err := p.Parse(event.DisclosureInput{RceptNo: "20260405000001", RceptDt: "20260405", StockCode: "000660", CorpName: "SK하이닉스", ReportName: "주식등의대량보유상황보고서(일반)", PlainText: "보고자: 테스트펀드\n직전보고비율 4.90%\n이번보고비율 6.15%\n보유목적: 경영권 영향\n장내매수 120,000주"})
	if err != nil {
		t.Fatal(err)
	}
	d1 := m5.Detail.(Doc)
	if m5.Family != event.FamilyOwnership || m5.AvailableTs != 0 || d1.DisclosureFamily() != event.FamilyOwnership || d1.Kind != KindMajor5 || d1.Purpose != PurposeManagement || d1.PrevRatioBps.Int64() != 490 || d1.CurrRatioBps.Int64() != 615 || d1.DeltaShares != 120_000 || !d1.IsOnMarketBuy {
		t.Fatalf("unexpected major5 doc: %+v", d1)
	}

	ins, err := p.Parse(event.DisclosureInput{RceptNo: "20260406000002", RceptDt: "20260406", StockCode: "000660", CorpName: "SK하이닉스", ReportName: "임원ㆍ주요주주특정증권등소유상황보고서", PlainText: "보고자: 홍길동\n장내매수 10,000주\n장내매도 25,000주"})
	if err != nil {
		t.Fatal(err)
	}
	d2 := ins.Detail.(Doc)
	if d2.Kind != KindInsider || d2.Purpose != PurposeUnknown || d2.DeltaShares != -15_000 || !d2.IsOnMarketBuy {
		t.Fatalf("unexpected insider doc: %+v", d2)
	}
}

package mezzanine

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event"
)

func TestMezzanineParserRefixUpwardAndDownward(t *testing.T) {
	p := Parser{}
	down, err := p.Parse(event.DisclosureInput{RceptNo: "20260401000001", RceptDt: "20260401", StockCode: "010101", CorpName: "테스트사", ReportName: "전환가액의조정(전환사채)", PlainText: "조정전 전환가액 10,000원\n조정후 전환가액 7,000원\n최저조정가액비율 70%\n전환가능주식수 1,000,000주\n상장예정일 2026-05-01"})
	if err != nil {
		t.Fatal(err)
	}
	d1 := down.Detail.(Doc)
	if down.Family != event.FamilyMezzanine || d1.Bond != BondCB || d1.Kind != EventRefix || d1.PrevPrice != 10_000 || d1.ConversionPrice != 7_000 || d1.FloorRefixBps.Int64() != 7000 || d1.IsUpwardRefix {
		t.Fatalf("unexpected downward refix doc: %+v", d1)
	}

	up, err := p.Parse(event.DisclosureInput{RceptNo: "20260402000002", RceptDt: "20260402", StockCode: "010101", CorpName: "테스트사", ReportName: "전환가액의조정(전환사채)", PlainText: "조정전 전환가액 7,000원\n조정후 전환가액 8,500원"})
	if err != nil {
		t.Fatal(err)
	}
	if !up.Detail.(Doc).IsUpwardRefix {
		t.Fatalf("expected IsUpwardRefix=true: %+v", up.Detail)
	}
}

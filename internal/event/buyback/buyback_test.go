package buyback

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBuybackParserActionsAndAmendments(t *testing.T) {
	p := Parser{}
	pd, err := p.Parse(event.DisclosureInput{RceptNo: "20260401000001", RceptDt: "20260401", StockCode: "005930", CorpName: "삼성전자", ReportName: "주요사항보고서(자기주식취득결정)", PlainText: "단위: 원\n취득예정주식수 1,000,000주\n취득예정금액 1조 2,300억원\n취득예정기간 2026-04-02 ~ 2026-07-01"})
	if err != nil {
		t.Fatal(err)
	}
	doc, ok := pd.Detail.(Doc)
	if !ok || pd.AvailableTs != 0 || doc.DisclosureFamily() != event.FamilyBuyback || doc.Action != ActionAcquire || doc.Shares != 1_000_000 || doc.AmountKRW != 1_230_000_000_000 {
		t.Fatalf("unexpected buyback acquire doc: pd=%+v doc=%+v", pd, doc)
	}
	if doc.StartDate != timeline.MakeDate(2026, time.April, 2) || doc.EndDate != timeline.MakeDate(2026, time.July, 1) {
		t.Fatalf("unexpected dates: %+v", doc)
	}

	disp, err := p.Parse(event.DisclosureInput{RceptNo: "20260410000002", RceptDt: "20260410", StockCode: "005930", CorpName: "삼성전자", ReportName: "[기재정정]주요사항보고서(자기주식처분결정)", PlainText: "최초 접수번호 20260401000001\n처분예정주식수 500,000주\n처분예정금액 500억원\n교환사채 발행 대상 제3자 처분"})
	if err != nil {
		t.Fatal(err)
	}
	dd := disp.Detail.(Doc)
	if dd.Action != ActionDispose || !dd.IsThirdPartyOrEB || !dd.IsAmendment || disp.Supersedes != "20260401000001" {
		t.Fatalf("unexpected dispose amendment: doc=%+v sup=%s", dd, disp.Supersedes)
	}
	cancel, err := p.Parse(event.DisclosureInput{RceptNo: "20260501000003", RceptDt: "20260501", StockCode: "005930", CorpName: "삼성전자", ReportName: "주식소각결정(자기주식)", PlainText: "소각할 주식수 100만주\n소각예정금액 800억원\n소각예정일 2026년 5월 15일"})
	if err != nil {
		t.Fatal(err)
	}
	cd := cancel.Detail.(Doc)
	if cd.Action != ActionCancel || cd.Shares != 1_000_000 || cd.AmountKRW != 80_000_000_000 || cancel.Family != event.FamilyBuyback {
		t.Fatalf("unexpected cancel doc: %+v", cd)
	}
	if _, ok := event.ParseWonKRW("(1,200)억원", "원"); !ok {
		t.Fatalf("expected negative parenthesized won to parse")
	}

	wildText := "자기주식 취득 결정\n1. 취득예정주식(주)\n보통주식\n546,747\n기타주식\n-\n2. 취득예정금액(원)\n보통주식\n100,000,026,300\n기타주식\n-\n"
	wpd, err := p.Parse(event.DisclosureInput{RceptNo: "20241227000212", RceptDt: "20241227", StockCode: "068270", CorpName: "셀트리온", ReportName: "주요사항보고서(자기주식취득결정)", PlainText: wildText})
	if err != nil {
		t.Fatal(err)
	}
	wdoc := wpd.Detail.(Doc)
	if wdoc.Action != ActionAcquire || wdoc.Shares != 546_747 || wdoc.AmountKRW != 100_000_026_300 {
		t.Fatalf("wild vertical buyback parse failed: %+v", wdoc)
	}
}

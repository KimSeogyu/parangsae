package opendart

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestNormalizeXMLToTextPreservesCellDelimiters(t *testing.T) {
	raw := `<TABLE><TR><TH>주식의 종류</TH><TH>공개매수가격</TH><TH>예정수량</TH></TR>` +
		`<TR><TD>보통주식</TD><TD><P>50,000</P><P>원</P></TD><TD>1,000,000</TD></TR>` +
		`<TR><TD>비고</TD><TD></TD></TR></TABLE>`
	want := "주식의 종류 | 공개매수가격 | 예정수량\n보통주식 | 50,000 원 | 1,000,000\n비고"
	if got := NormalizeXMLToText([]byte(raw)); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestJointFilerSuffixAndExplicitParentLinking(t *testing.T) {
	mk := func(rcept, rceptDt, filer, report, text string) RawDisclosure {
		return RawDisclosure{
			Item: ListItem{
				CorpCode: "00126380", StockCode: "005930", FlrNm: filer,
				ReportNm: report, RceptNo: rcept, RceptDt: rceptDt,
			},
			PlainText: text,
		}
	}
	for _, tc := range []struct {
		name  string
		filer string
	}{
		{"joint suffix", "(주)알파 외 1인"},
		{"lead filer change", "베타 외 1인"},
	} {
		out, err := LinkAmendmentChains([]RawDisclosure{
			mk("20240501000001", "20240501", "주식회사 알파", "공개매수신고서", "최초 공개매수신고서"),
			mk("20240510000002", "20240510", tc.filer, "공개매수철회신고서", "최초 신고서 접수번호 20240501000001 철회"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if out[1].Supersedes != "20240501000001" {
			t.Fatalf("%s: supersedes got %q", tc.name, out[1].Supersedes)
		}
	}
}

func TestParseStockSplitDocProjectsAmendmentAfterColumn(t *testing.T) {
	text := strings.Join([]string{
		"[기재정정]주요사항보고서(주식분할결정)",
		"정정사항",
		"항목 | 정정전 | 정정후",
		"신주권상장예정일 | 2024년 05월 10일 | 2024년 06월 20일",
		"1. 주식분할 내용",
		"2. 발행주식총수 보통주식 (주) 분할전 10,000,000",
		"분할후 50,000,000",
		"3. 분할일정",
		"신주권상장예정일 2024년 05월 10일",
	}, "\n")
	ev, ok := ParseStockSplitDoc(StockSplitDocRequest{
		RceptNo: "20240401000200", RceptDate: timeline.MakeDate(2024, time.April, 1),
		CorpCode: "00126380", StockCode: "005930", ReportNm: "[기재정정]주요사항보고서(주식분할결정)", PlainText: text,
	})
	if !ok || ev.EffectiveDate.ISO() != "2024-06-20" || ev.Num != 50_000_000 || ev.Den != 10_000_000 {
		t.Fatalf("got ok=%v ev=%+v", ok, ev)
	}
}

func TestExtractSplitShareCountsKeepsBeforeLabelWhenCommonFollowsIt(t *testing.T) {
	text := strings.Join([]string{
		"발행주식총수",
		"분할전 보통주식 10,000,000",
		"분할후 보통주식 50,000,000",
		"신주권상장예정일 2024년 06월 20일",
	}, "\n")
	before, after, equal := extractSplitShareCounts(text)
	if equal || before != 10_000_000 || after != 50_000_000 {
		t.Fatalf("got %d %d %v", before, after, equal)
	}
}

func activeCorpActions(t *testing.T, cands ...dartCorpActionCandidate) []CorpActionEvent {
	t.Helper()
	out, err := dedupCorpActionCandidates(cands)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDifferentBoardDateNeverSupersedes(t *testing.T) {
	prev := dartCorpActionCandidate{
		source: sourceFric, bddd: timeline.MakeDate(2024, time.January, 10), hasBddd: true,
		event: CorpActionEvent{
			RceptNo: "20240110000001", RceptDate: timeline.MakeDate(2024, time.January, 10),
			Kind: ActionSplit, EffectiveDate: timeline.MakeDate(2024, time.February, 20), Num: 2, Den: 1,
		},
	}
	withdrawal := dartCorpActionCandidate{
		source: sourceFric, bddd: timeline.MakeDate(2024, time.March, 5), hasBddd: true, isAmend: true, withdrawn: true,
		event: CorpActionEvent{
			RceptNo: "20240305000002", RceptDate: timeline.MakeDate(2024, time.March, 5), Kind: ActionSplit,
		},
	}
	out := activeCorpActions(t, prev, withdrawal)
	if len(out) != 1 || out[0].RceptNo != "20240110000001" {
		t.Fatalf("withdrawal with distinct bddd must not cancel completed action: %+v", out)
	}
	other := dartCorpActionCandidate{
		source: sourceFric, bddd: timeline.MakeDate(2024, time.March, 5), hasBddd: true, isAmend: true,
		event: CorpActionEvent{
			RceptNo: "20240305000003", RceptDate: timeline.MakeDate(2024, time.March, 5),
			Kind: ActionSplit, EffectiveDate: timeline.MakeDate(2024, time.April, 20), Num: 3, Den: 1,
		},
	}
	out = activeCorpActions(t, prev, other)
	if len(out) != 2 {
		t.Fatalf("distinct bddd decisions must both survive: %+v", out)
	}
	rightsA := dartCorpActionCandidate{
		source: sourcePiic, bddd: timeline.MakeDate(2024, time.March, 1), hasBddd: true, preShares: 10_000_000,
		event: CorpActionEvent{RceptNo: "20240301000001", RceptDate: timeline.MakeDate(2024, time.March, 1), Kind: ActionRightsIssue, EffectiveDate: timeline.MakeDate(2024, time.May, 1), Num: 2_000_000, Den: 10_000_000},
	}
	rightsB := dartCorpActionCandidate{
		source: sourcePiic, bddd: timeline.MakeDate(2024, time.April, 1), hasBddd: true, preShares: 10_000_000,
		event: CorpActionEvent{RceptNo: "20240401000001", RceptDate: timeline.MakeDate(2024, time.April, 1), Kind: ActionRightsIssue, EffectiveDate: timeline.MakeDate(2024, time.July, 1), Num: 3_000_000, Den: 10_000_000},
	}
	outRights := activeCorpActions(t, rightsA, rightsB)
	if len(outRights) != 2 {
		t.Fatalf("distinct bddd pre-effective rights issues with different share counts must both survive: %+v", outRights)
	}
}

func TestFetchCorpActionsRatioRowsWithSingleShareCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fricDecsn.json":
			_, _ = w.Write([]byte(`{"status":"000","list":[
				{"rcept_no":"20240610000100","nstk_ostk_cnt":"-","bfic_tisstk_ostk":"10,000,000","nstk_ascnt_ps_ostk":"0.5","nstk_asstd":"2024-06-30","bddd":"20240610"}
			]}`))
		case "/api/piicDecsn.json":
			_, _ = w.Write([]byte(`{"status":"000","list":[
				{"rcept_no":"20240901000100","ic_mthn":"주주배정후 실권주 일반공모","nstk_ostk_cnt":"","bfic_tisstk_ostk":"10,000,000","nstk_ascnt_ps_ostk":"0.4","nstk_asstd":"2024-10-15","bddd":"20240901"}
			]}`))
		case "/api/list.json":
			_, _ = w.Write([]byte(`{"status":"013","message":"no data"}`))
		default:
			_, _ = w.Write([]byte(`{"status":"013","message":"no data"}`))
		}
	}))
	defer srv.Close()
	c := New("ACTION_KEY", srv.URL)
	evs, err := c.FetchCorpActions(context.Background(), CorpActionsRequest{CorpCode: "00126380", StockCode: "005930", FromDate: timeline.MakeDate(2024, time.January, 1), ToDate: timeline.MakeDate(2024, time.December, 31)})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("expected 2 events, got %+v", evs)
	}
	if evs[0].Kind != ActionSplit || evs[0].Num != fixed.Scale+fixed.Scale/2 || evs[0].Den != fixed.Scale {
		t.Fatalf("bonus ratio event: %+v", evs[0])
	}
	if evs[1].Kind != ActionRightsIssue || evs[1].Num != fixed.Scale*4/10 || evs[1].Den != fixed.Scale {
		t.Fatalf("rights ratio event: %+v", evs[1])
	}
}

func TestNormalizeXMLToTextTableEdgeCases(t *testing.T) {
	leadEmpty := `<TABLE><TR><TH>구분</TH><TH>공개매수가격</TH><TH>공개매수예정수량</TH></TR>` +
		`<TR><TD></TD><TD>50,000</TD><TD>1,000,000</TD></TR></TABLE>`
	wantLead := "구분 | 공개매수가격 | 공개매수예정수량\n| 50,000 | 1,000,000"
	if got := NormalizeXMLToText([]byte(leadEmpty)); got != wantLead {
		t.Fatalf("leading empty cell: got %q want %q", got, wantLead)
	}
	if cells := splitPipeCells("| 50,000 | 1,000,000"); len(cells) != 3 || cells[0] != "" || cells[1] != "50,000" || cells[2] != "1,000,000" {
		t.Fatalf("splitPipeCells shifted leading empty cell: %+v", cells)
	}

	unclosed := `<TABLE><TR><TD>A<TD>B</TR><TR><TD>C<TD>D</TR></TABLE><P>Line1</P><P>Line2</P>`
	linesUnclosed := strings.Split(NormalizeXMLToText([]byte(unclosed)), "\n")
	if len(linesUnclosed) != 4 || linesUnclosed[0] != "A | B" || linesUnclosed[1] != "C | D" || linesUnclosed[2] != "Line1" || linesUnclosed[3] != "Line2" {
		t.Fatalf("unclosed TD collapsed doc: %q", NormalizeXMLToText([]byte(unclosed)))
	}

	nested := `<TABLE><TR><TD><TABLE><TR><TH>항목</TH><TH>정정전</TH><TH>정정후</TH></TR>` +
		`<TR><TD>공개매수가격</TD><TD>50,000원</TD><TD>60,000원</TD></TR></TABLE></TD></TR></TABLE>`
	linesNested := strings.Split(NormalizeXMLToText([]byte(nested)), "\n")
	if len(linesNested) != 2 || linesNested[0] != "항목 | 정정전 | 정정후" || linesNested[1] != "공개매수가격 | 50,000원 | 60,000원" {
		t.Fatalf("nested table collapsed rows: %q", NormalizeXMLToText([]byte(nested)))
	}
}

func TestParseStockSplitDocHandlesTETUAndSpaceAmendmentTable(t *testing.T) {
	xmlRaw := `<TABLE><TR><TE>항목</TE><TU>정정전</TU><TU>정정후</TU></TR>` +
		`<TR><TE>신주권상장예정일</TE><TE>2024년 05월 10일</TE><TE>2024년 06월 20일</TE></TR></TABLE>` +
		`<P>1. 주식분할 내용</P><P>2. 발행주식총수 보통주식 (주) 분할전 10,000,000 분할후 50,000,000</P>` +
		`<P>3. 분할일정 신주권상장예정일 2024년 05월 10일</P>`
	ev, ok := ParseStockSplitDoc(StockSplitDocRequest{
		RceptNo: "20240401000200", RceptDate: timeline.MakeDate(2024, time.April, 1),
		CorpCode: "00126380", StockCode: "005930", ReportNm: "[기재정정]주요사항보고서(주식분할결정)", PlainText: NormalizeXMLToText([]byte(xmlRaw)),
	})
	if !ok || ev.EffectiveDate.ISO() != "2024-06-20" {
		t.Fatalf("TE/TU split amend got ok=%v ev=%+v", ok, ev)
	}

	spaceText := strings.Join([]string{
		"[기재정정]주요사항보고서(주식분할결정)",
		"항목 정정전 정정후",
		"신주권상장예정일 2024년 05월 10일 2024년 06월 20일",
		"2. 발행주식총수 보통주식 (주) 분할전 10,000,000 분할후 50,000,000",
		"3. 분할일정 신주권상장예정일 2024년 05월 10일",
	}, "\n")
	ev2, ok2 := ParseStockSplitDoc(StockSplitDocRequest{
		RceptNo: "20240401000200", RceptDate: timeline.MakeDate(2024, time.April, 1),
		CorpCode: "00126380", StockCode: "005930", ReportNm: "[기재정정]주요사항보고서(주식분할결정)", PlainText: spaceText,
	})
	if !ok2 || ev2.EffectiveDate.ISO() != "2024-06-20" {
		t.Fatalf("space-delimited split amend got ok=%v ev=%+v", ok2, ev2)
	}

	spaceLeadText := strings.Join([]string{
		"정정사항",
		"항목 정정전 정정후",
		"1주당 가액 5,000원 1,000원",
		"신주권상장예정일 2024년 05월 10일 2024년 06월 20일",
		"1. 주식분할 내용",
		"2. 발행주식총수 보통주식 (주) 분할전 10,000,000 분할후 50,000,000",
		"3. 분할일정",
		"신주권상장예정일 2024년 05월 10일",
	}, "\n")
	ev3, ok3 := ParseStockSplitDoc(StockSplitDocRequest{
		RceptNo: "20240401000200", RceptDate: timeline.MakeDate(2024, time.April, 1),
		CorpCode: "00126380", StockCode: "005930", ReportNm: "[기재정정]주요사항보고서(주식분할결정)", PlainText: spaceLeadText,
	})
	if !ok3 || ev3.EffectiveDate.ISO() != "2024-06-20" || ev3.Num != 50_000_000 || ev3.Den != 10_000_000 {
		t.Fatalf("space-delimited split amend with leading non-date row got ok=%v ev=%+v", ok3, ev3)
	}
}

func TestDistinctBoardDateSameRatioInitialRightsBothSurvive(t *testing.T) {
	rightsA := dartCorpActionCandidate{
		source: sourcePiic, bddd: timeline.MakeDate(2024, time.March, 1), hasBddd: true, preShares: 10_000_000,
		event: CorpActionEvent{RceptNo: "20240301000001", RceptDate: timeline.MakeDate(2024, time.March, 1), Kind: ActionRightsIssue, EffectiveDate: timeline.MakeDate(2024, time.May, 1), Num: 10_000_000, Den: 10_000_000},
	}
	rightsB := dartCorpActionCandidate{
		source: sourcePiic, bddd: timeline.MakeDate(2024, time.April, 1), hasBddd: true, preShares: 10_000_000,
		event: CorpActionEvent{RceptNo: "20240401000001", RceptDate: timeline.MakeDate(2024, time.April, 1), Kind: ActionRightsIssue, EffectiveDate: timeline.MakeDate(2024, time.July, 1), Num: 10_000_000, Den: 10_000_000},
	}
	out := activeCorpActions(t, rightsA, rightsB)
	if len(out) != 2 {
		t.Fatalf("distinct bddd same-ratio initial rights must both survive, got %+v", out)
	}
}

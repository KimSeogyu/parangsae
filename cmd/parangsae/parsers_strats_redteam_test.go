package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/event/contract"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/ownership"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/fchart"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/ingest/series"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestRTExploit01_LinkAmendmentChainsCrossCorpCrossFamilyAndOrphan(t *testing.T) {
	t.Parallel()
	crossCorp := []opendart.RawDisclosure{
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수신고서", RceptNo: "20240501000001", RceptDt: "20240501", FlrNm: "에스엠"}, PlainText: "공개매수신고서"},
		{Item: opendart.ListItem{CorpCode: "00164779", StockCode: "000660", ReportNm: "공개매수정정신고서", RceptNo: "20240502000002", RceptDt: "20240502", FlrNm: "하이브"}, Supersedes: "20240501000001", PlainText: "정정신고서"},
	}
	if _, err := opendart.LinkAmendmentChains(crossCorp); err == nil {
		t.Fatal("expected explicit cross-corp Supersedes to be rejected")
	}

	crossFamily := []opendart.RawDisclosure{
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수신고서", RceptNo: "20240501000001", RceptDt: "20240501", FlrNm: "에스엠"}, PlainText: "공개매수신고서"},
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "유상증자결정(기재정정)", RceptNo: "20240503000003", RceptDt: "20240503"}, Supersedes: "20240501000001", PlainText: "정정"},
	}
	if _, err := opendart.LinkAmendmentChains(crossFamily); err == nil {
		t.Fatal("expected explicit cross-family Supersedes to be rejected")
	}

	orphanExplicit := []opendart.RawDisclosure{
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수정정신고서", RceptNo: "20240502000002", RceptDt: "20240502", FlrNm: "에스엠"}, Supersedes: "20240501000001", PlainText: "정정신고서"},
	}
	if _, err := opendart.LinkAmendmentChains(orphanExplicit); err == nil {
		t.Fatal("expected explicit orphan Supersedes to be rejected")
	}

	orphanImplicit := []opendart.RawDisclosure{
		{Item: opendart.ListItem{CorpCode: "00164779", StockCode: "000660", ReportNm: "유상증자결정(기재정정)", RceptNo: "20240503000003", RceptDt: "20240503"}, PlainText: "최초 접수번호: 20240501000001"},
	}
	linked, err := opendart.LinkAmendmentChains(orphanImplicit)
	if err != nil {
		t.Fatal(err)
	}
	if linked[0].Supersedes != "" {
		t.Fatalf("expected implicit orphan parent citation to remain unlinked, got %q", linked[0].Supersedes)
	}
}

func TestRTExploit02_LinkAmendmentChainsRivalBidderJointFiler(t *testing.T) {
	t.Parallel()
	items := []opendart.RawDisclosure{
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수신고서", RceptNo: "20240501000001", RceptDt: "20240501", FlrNm: "카카오외1인"}, PlainText: "카카오 공개매수신고서"},
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수정정신고서", RceptNo: "20240502000002", RceptDt: "20240502", FlrNm: "하이브"}, PlainText: "최초 접수번호: 20240501000001"},
	}
	linked, err := opendart.LinkAmendmentChains(items)
	if err != nil {
		t.Fatal(err)
	}
	if linked[1].Supersedes != "" {
		t.Fatalf("rival bidder hijacked joint filer offer: got Supersedes=%q", linked[1].Supersedes)
	}

	rivalConsortium := []opendart.RawDisclosure{
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수신고서", RceptNo: "20240501000001", RceptDt: "20240501", FlrNm: "카카오외1인"}, PlainText: "카카오 공개매수신고서"},
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수정정신고서", RceptNo: "20240502000002", RceptDt: "20240502", FlrNm: "하이브외1인"}, PlainText: "최초 접수번호: 20240501000001"},
	}
	linkedRival, err := opendart.LinkAmendmentChains(rivalConsortium)
	if err != nil {
		t.Fatal(err)
	}
	if linkedRival[1].Supersedes != "" {
		t.Fatalf("unrelated rival consortium hijacked joint filer offer: got Supersedes=%q", linkedRival[1].Supersedes)
	}

	sameLead := []opendart.RawDisclosure{
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수신고서", RceptNo: "20240501000001", RceptDt: "20240501", FlrNm: "카카오외1인"}, PlainText: "카카오 공개매수신고서"},
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수정정신고서", RceptNo: "20240502000002", RceptDt: "20240502", FlrNm: "(주)카카오"}, PlainText: "최초 접수번호: 20240501000001"},
	}
	linkedSame, err := opendart.LinkAmendmentChains(sameLead)
	if err != nil {
		t.Fatal(err)
	}
	if linkedSame[1].Supersedes != "20240501000001" {
		t.Fatalf("expected same lead filer to link, got %q", linkedSame[1].Supersedes)
	}
}

func TestRTExploit03_LinkAmendmentChainsRetroactiveAvailableTs(t *testing.T) {
	t.Parallel()
	retroTs := int64(timeline.MakeDate(2020, time.January, 2).KSTMarketOpenMicros())
	items := []opendart.RawDisclosure{{
		Item:        opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "공개매수신고서", RceptNo: "20240501000001", RceptDt: "20240501", FlrNm: "매수자"},
		AvailableTs: retroTs,
		PlainText:   "공개매수신고서",
	}}
	if _, err := opendart.LinkAmendmentChains(items); !errors.Is(err, timeline.ErrAcausalTimestamp) {
		t.Fatalf("expected ErrAcausalTimestamp on retroactive AvailableTs, got %v", err)
	}
}

func TestRTExploit04_DecodeKoreanXMLValidUTF8MentioningEUCKR(t *testing.T) {
	t.Parallel()
	raw := []byte(`<?xml version="1.0" encoding="utf-8"?><!-- converted from euc-kr --><doc>공개매수신고서</doc>`)
	got := opendart.DecodeKoreanXML(raw)
	if !strings.Contains(got, "공개매수신고서") {
		t.Fatalf("valid UTF-8 XML corrupted: %q", got)
	}
}

func TestRTExploit05_NormalizeXMLUnclosedCommentAndAttrGt(t *testing.T) {
	t.Parallel()
	unclosedComment := opendart.NormalizeXMLToText([]byte(`앞부분<!-- unclosed<p>공개매수가격 50000원</p>`))
	if !strings.Contains(unclosedComment, "공개매수가격 50000원") {
		t.Fatalf("unclosed comment truncated text: %q", unclosedComment)
	}
	unclosedTag := opendart.NormalizeXMLToText([]byte(`앞부분<broken 공개매수가격 50000원`))
	if !strings.Contains(unclosedTag, "공개매수가격 50000원") {
		t.Fatalf("unclosed tag truncated text: %q", unclosedTag)
	}
	attrGt := opendart.NormalizeXMLToText([]byte(`<a title="1 > 0">공개매수가격 50000원</a>`))
	if attrGt != "공개매수가격 50000원" {
		t.Fatalf("attribute > breakout leaked into text: %q", attrGt)
	}
}

func TestRTExploit06_StockSplitNegatedWithdrawalProse(t *testing.T) {
	t.Parallel()
	text := strings.Join([]string{
		"주요사항보고서(주식분할결정)",
		"발행주식총수 보통주식 분할전 10,000,000 분할후 50,000,000",
		"신주권상장예정일 2024년 06월 20일",
		"본 주식분할결정은 철회하지 않습니다. 철회 계획 없음.",
	}, "\n")
	ev, ok := opendart.ParseStockSplitDoc(opendart.StockSplitDocRequest{
		RceptNo:   "20240401000100",
		RceptDate: timeline.MakeDate(2024, time.April, 1),
		CorpCode:  "00126380",
		StockCode: "005930",
		ReportNm:  "주요사항보고서(주식분할결정)",
		PlainText: text,
	})
	if !ok || ev.Num != 50_000_000 || ev.Den != 10_000_000 {
		t.Fatalf("negated withdrawal dropped valid split: ok=%v ev=%+v", ok, ev)
	}
}

func TestRTExploit08_FChartCommentedItemAndZeroVolOHLCBounds(t *testing.T) {
	t.Parallel()
	commented := `<chartdata symbol="005930"><!-- <item data="20240102|10000|10500|9500|10200|1000" /> --><item data="20240103|10200|10600|10100|10500|2000" /></chartdata>`
	bars, _, err := fchart.ParseFChartXMLReport(commented, "005930", spec.BoardKOSPI, fchart.DateWindow{})
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 1 || bars[0].Date.ISO() != "2024-01-03" {
		t.Fatalf("commented <item> was parsed as live bar: %+v", bars)
	}
	invertedZeroVol := `<chartdata symbol="005930"><item data="20240102|1000|500|99999|1000|0" /></chartdata>`
	if _, _, err := fchart.ParseFChartXMLReport(invertedZeroVol, "005930", spec.BoardKOSPI, fchart.DateWindow{}); !errors.Is(err, fchart.ErrMalformedItem) {
		t.Fatalf("expected ErrMalformedItem on inverted zero-vol OHLC, got %v", err)
	}
}

type repeatZeroReader struct {
	rem int64
}

func (r *repeatZeroReader) Read(p []byte) (int, error) {
	if r.rem <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > r.rem {
		n = r.rem
	}
	for i := int64(0); i < n; i++ {
		p[i] = 'a'
	}
	r.rem -= n
	return int(n), nil
}

func TestRTExploit09_SeriesDuplicateConflictUnitMismatchAndSizeCap(t *testing.T) {
	t.Parallel()
	dupCSV := "date,series,symbol,unit,value,available_ts,revision_id\n" +
		"2026-01-02,FLOW_FOREIGN_NET_KRW,005930,KRW,100,2026-01-02T18:00:00+09:00,eod\n" +
		"2026-01-02,FLOW_FOREIGN_NET_KRW,005930,KRW,999,2026-01-02T18:00:00+09:00,eod\n"
	if _, err := series.ParseCSV(strings.NewReader(dupCSV)); err == nil {
		t.Fatal("expected conflicting duplicate series row to be rejected")
	}

	unitMismatchCSV := "date,series,symbol,unit,value,available_ts,revision_id\n" +
		"2026-01-02,FLOW_FOREIGN_NET_KRW,005930,BPS,100,2026-01-02T18:00:00+09:00,eod\n"
	if _, err := series.ParseCSV(strings.NewReader(unitMismatchCSV)); err == nil {
		t.Fatal("expected BPS unit on *_KRW series to be rejected")
	}

	if _, err := series.ParseCSV(&repeatZeroReader{rem: series.MaxCSVBytes + 16}); err == nil {
		t.Fatal("expected oversized CSV exceeding MaxCSVBytes to be rejected")
	}
}

func TestRTExploit10_EventWonUnitLeakForeignCurrencyNextLineDateDashAndNegations(t *testing.T) {
	t.Parallel()
	cp := contract.Parser{}
	pd1, err := cp.Parse(event.DisclosureInput{RceptNo: "20250102000001", RceptDt: "20250102", StockCode: "005930", CorpName: "삼성전자", ReportName: "단일판매ㆍ공급계약체결", PlainText: "(단위: 백만원)\n계약금액(원): 10,000,000\n최근매출액: 100,000,000,000원\n계약해지 사유 없음"})
	if err != nil {
		t.Fatal(err)
	}
	d1 := pd1.Detail.(contract.Doc)
	if d1.ContractAmountKRW != 10_000_000 {
		t.Fatalf("expected ContractAmountKRW=10000000, got %d", d1.ContractAmountKRW)
	}
	if d1.IsTerminated {
		t.Fatal("expected negated termination prose not to set IsTerminated")
	}

	pd2, err := cp.Parse(event.DisclosureInput{RceptNo: "20250102000002", RceptDt: "20250102", StockCode: "005930", CorpName: "삼성전자", ReportName: "단일판매ㆍ공급계약체결", PlainText: "계약금액: USD 50,000,000"})
	if err != nil {
		t.Fatal(err)
	}
	if pd2.Detail.(contract.Doc).ContractAmountKRW != 0 {
		t.Fatalf("expected USD amount rejected as KRW, got %d", pd2.Detail.(contract.Doc).ContractAmountKRW)
	}

	pd3, err := cp.Parse(event.DisclosureInput{RceptNo: "20250102000003", RceptDt: "20250102", StockCode: "005930", CorpName: "삼성전자", ReportName: "단일판매ㆍ공급계약체결", PlainText: "계약금액: 2025.01.01-1조 2억원"})
	if err != nil {
		t.Fatal(err)
	}
	if got := pd3.Detail.(contract.Doc).ContractAmountKRW; got != 1_000_200_000_000 {
		t.Fatalf("expected positive 1_000_200_000_000 for date-dash compound amount, got %d", got)
	}

	bp := buyback.Parser{}
	pb, err := bp.Parse(event.DisclosureInput{RceptNo: "20250102000004", RceptDt: "20250102", StockCode: "005930", CorpName: "삼성전자", ReportName: "주요사항보고서(자기주식처분결정)", PlainText: "처분예정주식수 10,000주\n처분예정금액 5억원\n교환사채 발행 없음, 제3자 배정 해당없음"})
	if err != nil {
		t.Fatal(err)
	}
	if pb.Detail.(buyback.Doc).IsThirdPartyOrEB {
		t.Fatal("expected negated EB/third-party prose not to set IsThirdPartyOrEB")
	}
}

func TestRTExploit11_GovernanceAuditOpinionAndCommonVsPreferredDPS(t *testing.T) {
	t.Parallel()
	gp := governance.Parser{}
	aud, err := gp.Parse(event.DisclosureInput{RceptNo: "20250320000001", RceptDt: "20250320", StockCode: "005930", CorpName: "삼성전자", ReportName: "감사보고서제출", PlainText: "감사의견: 적정 (의견거절, 부적정, 한정 사유 없음)"})
	if err != nil {
		t.Fatal(err)
	}
	if got := aud.Detail.(governance.Doc).AuditOpinion; got != "unqualified" {
		t.Fatalf("expected unqualified opinion, got %q", got)
	}

	divCommon, err := gp.Parse(event.DisclosureInput{RceptNo: "20250201000002", RceptDt: "20250201", StockCode: "005930", CorpName: "삼성전자", ReportName: "현금ㆍ현물배당결정", PlainText: "1주당 배당금: 우선주 550원, 보통주 500원\n배당기준일 2025-03-31"})
	if err != nil {
		t.Fatal(err)
	}
	if got := divCommon.Detail.(governance.Doc).DPS; got != 500 {
		t.Fatalf("expected common DPS=500, got %d", got)
	}

	divPref, err := gp.Parse(event.DisclosureInput{RceptNo: "20250201000003", RceptDt: "20250201", StockCode: "005935", CorpName: "삼성전자우", ReportName: "현금ㆍ현물배당결정", PlainText: "1주당 배당금: 우선주 550원, 보통주 500원\n배당기준일 2025-03-31"})
	if err != nil {
		t.Fatal(err)
	}
	if got := divPref.Detail.(governance.Doc).DPS; got != 550 {
		t.Fatalf("expected preferred DPS=550, got %d", got)
	}
}

func TestRTExploit12_OwnershipCheckedAddYearNotSharesAndParenNeg(t *testing.T) {
	t.Parallel()
	op := ownership.Parser{}
	pdYear, err := op.Parse(event.DisclosureInput{RceptNo: "20250102000001", RceptDt: "20250102", StockCode: "005930", CorpName: "삼성전자", ReportName: "임원ㆍ주요주주특정증권등소유상황보고서", PlainText: "보고자: 홍길동\n장내매수 2025년 1월 2일 1,000주"})
	if err != nil {
		t.Fatal(err)
	}
	if got := pdYear.Detail.(ownership.Doc).DeltaShares; got != 1000 {
		t.Fatalf("expected 1000 shares (not calendar year 2025), got %d", got)
	}

	pdParen, err := op.Parse(event.DisclosureInput{RceptNo: "20250102000002", RceptDt: "20250102", StockCode: "005930", CorpName: "삼성전자", ReportName: "임원ㆍ주요주주특정증권등소유상황보고서", PlainText: "보고자: 홍길동\n장내매도 (100)주"})
	if err != nil {
		t.Fatal(err)
	}
	if got := pdParen.Detail.(ownership.Doc).DeltaShares; got != -100 {
		t.Fatalf("expected -100 shares for (100)주, got %d", got)
	}

	_, err = op.Parse(event.DisclosureInput{RceptNo: "20250102000003", RceptDt: "20250102", StockCode: "005930", CorpName: "삼성전자", ReportName: "임원ㆍ주요주주특정증권등소유상황보고서", PlainText: "보고자: 홍길동\n장내매수 9,223,372,036,854,775,800주\n장내매수 100주"})
	if !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected fixed.ErrOverflow on int64 overflow, got %v", err)
	}
}

func TestRTExploit13_MezzaninePipeTableAndRightsTenderNegatedWithdrawal(t *testing.T) {
	t.Parallel()
	mp := mezzanine.Parser{}
	pm, err := mp.Parse(event.DisclosureInput{RceptNo: "20250401000001", RceptDt: "20250401", StockCode: "010101", CorpName: "테스트", ReportName: "전환가액의조정(전환사채)", PlainText: "| 구분 | 조정전 | 조정후 |\n| 전환가액 | 10,000원 | 7,000원 |"})
	if err != nil {
		t.Fatal(err)
	}
	md := pm.Detail.(mezzanine.Doc)
	if md.PrevPrice != 10_000 || md.ConversionPrice != 7_000 || md.IsUpwardRefix {
		t.Fatalf("unexpected mezzanine pipe table parse: %+v", md)
	}

	rd, err := rights.ParseRightsDoc(event.DisclosureInput{
		RceptNo:    "20250401000002",
		RceptDt:    "20250401",
		StockCode:  "005930",
		CorpName:   "테스트",
		ReportName: "[기재정정]주요사항보고서(유상증자결정)",
		PlainText:  "신주의 종류와 수 보통주식 1,000,000주\n예정발행가액 7,000원\n유상증자 철회 계획 없음",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rd.IsWithdrawn {
		t.Fatal("expected negated rights withdrawal prose not to set IsWithdrawn")
	}

	td, err := tender.ParseResultDoc(event.DisclosureInput{
		RceptNo:    "20250401000003",
		RceptDt:    "20250401",
		StockCode:  "005930",
		CorpName:   "테스트",
		ReportName: "공개매수결과보고서",
		PlainText:  "공개매수예정수량 100,000주\n최소 매수예정수량 미달 시 불성립 조건 없음",
	})
	if err != nil {
		t.Fatal(err)
	}
	if td.WasCancelled {
		t.Fatal("expected negated tender cancellation prose not to set WasCancelled")
	}
}

func TestRTExploit14_CrossCorpCrossFamilySupersedes(t *testing.T) {
	t.Parallel()
	raw := []opendart.RawDisclosure{
		{Item: opendart.ListItem{CorpCode: "00126380", StockCode: "005930", ReportNm: "자기주식 취득 결정", RceptNo: "20240502000001", RceptDt: "20240502"}, PlainText: "취득예정주식수: 100,000주\n취득예정금액: 5,000,000,000원"},
		{Item: opendart.ListItem{CorpCode: "00164779", StockCode: "000660", ReportNm: "공개매수정정신고서", RceptNo: "20240503000002", RceptDt: "20240503"}, Supersedes: "20240502000001", PlainText: "공개매수가격: 150,000원\n공개매수예정수량: 100,000주"},
	}
	if _, err := opendart.LinkAmendmentChains(raw); err == nil {
		t.Fatal("expected cross-corp/cross-family Supersedes rejected")
	}
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	docs := []event.ParsedDisclosure{
		{Family: event.FamilyBuyback, RceptNo: "20240502000001", StockCode: "005930", EventDate: d1, AvailableTs: int64(d1.KSTMarketCloseMicros())},
		{Family: event.FamilyTender, RceptNo: "20240503000002", Supersedes: "20240502000001", StockCode: "000660", EventDate: d2, AvailableTs: int64(d2.KSTMarketCloseMicros())},
	}
	if err := codec.ValidateSupersedesChain(docs); err == nil {
		t.Fatal("expected ValidateSupersedesChain to reject cross-corp/cross-family Supersedes")
	}
}

func TestRTExploit15_SeriesValidationAndAcausalTimestamp(t *testing.T) {
	t.Parallel()
	ts := int64(timeline.MakeDate(2024, time.May, 2).KSTMarketCloseMicros())
	if _, err := timeline.NewStream([]timeline.Fact{
		timeline.NewBarFact(timeline.Timestamps{SourceEvent: ts + 1, SourceAvailable: ts}, 1, timeline.BarPayload{Close: wp9Px(1000)}),
	}); !errors.Is(err, timeline.ErrAcausalTimestamp) {
		t.Fatalf("expected ErrAcausalTimestamp, got %v", err)
	}
	if err := timeline.ValidateSeriesPayload(timeline.SeriesPayload{
		Date: timeline.MakeDate(2024, time.May, 2), Series: "FLOW_FOREIGN_NET_KRW", Symbol: "005930",
		Unit: timeline.UnitKRW, Value: wp9Px(1000), RevisionID: "eod", AvailableTs: 0,
	}); !errors.Is(err, timeline.ErrInvalidSeriesPayload) {
		t.Fatalf("expected ErrInvalidSeriesPayload for non-positive AvailableTs, got %v", err)
	}
}

func makeRTZipBytes(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestRTExploit16_CollectFChartCorpActionsHoldoutClamp(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var queriedEnds []string

	dartSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			_, _ = w.Write([]byte(`{"status":"013","message":"no data"}`))
		case "/api/corpCode.xml":
			var buf bytes.Buffer
			buf.WriteString(`<?xml version="1.0" encoding="UTF-8"?><result><list><corp_code>00126380</corp_code><corp_name>삼성전자</corp_name><stock_code>005930</stock_code><modify_date>20240101</modify_date></list></result>`)
			_, _ = w.Write(makeRTZipBytes(t, "CORPCODE.xml", buf.Bytes()))
		case "/api/fricDecsn.json", "/api/crDecsn.json", "/api/piicDecsn.json":
			endDe := r.URL.Query().Get("end_de")
			mu.Lock()
			queriedEnds = append(queriedEnds, r.URL.Path+":"+endDe)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"status":"013","message":"no data"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer dartSrv.Close()

	fcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<chartdata symbol="005930"><item data="20241227|50000|51000|49500|50500|100000"/></chartdata>`))
	}))
	defer fcSrv.Close()

	outDir := t.TempDir()
	env := collectEnv{
		store: secrets.LoadFrom(nil, func(k string) string {
			if k == "OPENDART_API_KEY" {
				return "TEST_DART_KEY"
			}
			return ""
		}),
		dartBaseURL:   dartSrv.URL,
		fchartBaseURL: fcSrv.URL,
	}
	err := runCollectWithEnv([]string{
		"--from=20240101",
		"--to=20241231",
		"--detail-ty=",
		"--symbols=005930:KOSPI",
		"--fchart",
		"--corp-actions",
		"--out-dir=" + outDir,
		"--manifest-out=" + filepath.Join(outDir, "manifest.json"),
		"--cache-dir=" + t.TempDir(),
	}, env, nil)
	if err != nil && !errors.Is(err, ErrExplicitSymbolWithoutVerifiedBars) {
		t.Fatal(err)
	}
	mu.Lock()
	ends := append([]string(nil), queriedEnds...)
	mu.Unlock()
	if len(ends) == 0 {
		t.Fatal("expected OpenDART corporate-action queries before holdout/bar gate")
	}
	for _, q := range ends {
		parts := strings.Split(q, ":")
		if len(parts) == 2 && parts[1] > "20241231" {
			t.Fatalf("collect queried OpenDART past holdout cutoff without holdout: %v", ends)
		}
	}
}

func TestRTExploit17_ETFCTATrailingStopNoReentryBelowPeak(t *testing.T) {
	t.Parallel()
	prices := []int64{
		10000, 10050, 10100, 10150, 10200, 10250, 10300, 10350, 10400, 10450,
		10500, 10600, 10700, 10800, 10900, 11000, 11200, 11400, 11600, 11800,
		12000, 12200, 10800, 10900, 11000, 11100, 11200, 11300, 11400, 11500,
	}
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), len(prices))
	var w wp9Facts
	for i, px := range prices {
		prev := px
		if i > 0 {
			prev = prices[i-1]
		}
		w.bar(dates[i], "069500", spec.MarketETF, prev, px, prev, true)
	}
	_, tel := wp9Run(t, &w, newETFCTAStrat(3, 10, 5, 800))
	buys, sells := 0, 0
	for _, f := range tel.Fills {
		if f.Side == spec.SideBuy {
			buys++
		} else {
			sells++
		}
	}
	if buys != 1 || sells != 1 {
		t.Fatalf("expected 1 buy and 1 trailing-stop sell with zero re-entry below 12200 peak, got buys=%d sells=%d fills=%+v", buys, sells, tel.Fills)
	}
}

func TestRTExploit18_BuybackCliffIgnoresStalePreEntryThirdPartyEB(t *testing.T) {
	t.Parallel()
	oldDate := timeline.MakeDate(2022, time.January, 3)
	dates := wp9Sessions(timeline.MakeDate(2024, time.May, 2), 6)
	var w wp9Facts
	w.disclosure(int64(oldDate.KSTMarketCloseMicros()), "005930", "20220103000001", "", buyback.Doc{
		RceptNo: "20220103000001", StockCode: "005930", Action: buyback.ActionDispose, IsThirdPartyOrEB: true,
	})
	w.flatBars(dates, "005930", spec.MarketEquity, 50_000)
	w.disclosure(int64(dates[0].KSTMarketCloseMicros()), "005930", "20240502000001", "", buyback.Doc{
		RceptNo: "20240502000001", StockCode: "005930", Action: buyback.ActionAcquire, Shares: 100_000, AmountKRW: 5_000_000_000,
	})
	_, tel := wp9Run(t, &w, newBuybackCliffStrat(20))
	if len(tel.Fills) != 1 || tel.Fills[0].Side != spec.SideBuy {
		t.Fatalf("stale 2022 IsThirdPartyOrEB force-exited fresh 2024 entry: fills=%+v", tel.Fills)
	}
}

func TestRTExploit19_FlowSmartMoneyNoChurnOnStaleStreak(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 38)
	var w wp9Facts
	w.flatBars(dates, "005930", spec.MarketEquity, 50_000)
	for i := 0; i < 3; i++ {
		d := dates[i]
		av := int64(d.KSTMarketCloseMicros())
		w.seriesSym(d, av, "FLOW_FOREIGN_NET_KRW", "005930", timeline.UnitKRW, wp9Px(10_000_000_000))
		w.seriesSym(d, av, "FLOW_PENSION_NET_KRW", "005930", timeline.UnitKRW, wp9Px(5_000_000_000))
	}
	_, tel := wp9Run(t, &w, newFlowSmartMoneyStrat(3, 2, 5))
	if len(tel.Fills) != 2 {
		t.Fatalf("expected exactly 2 fills (1 buy + 1 sell) with zero churn on stale flow streak, got %d fills", len(tel.Fills))
	}
}

func TestRTExploit20_TenderExchangeVerifiedBarAndSameLineageExit(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	end1 := timeline.MakeDate(2024, time.May, 10)
	endRival := timeline.MakeDate(2024, time.June, 10)

	var unvW wp9Facts
	unvW.bar(d1, "005930", spec.MarketEquity, 50_000, 50_000, 50_000, false)
	unvW.disclosure(int64(d1.KSTMarketCloseMicros()), "005930", "20240502000001", "", tender.OfferDoc{
		RceptNo: "20240502000001", StockCode: "005930", OfferPrice: wp9Px(60_000),
		EndDate: end1, IsCash: true, Condition: tender.ConditionUnconditionalFull,
	})
	unvW.bar(d2, "005930", spec.MarketEquity, 50_000, 50_000, 50_000, false)
	if _, tel := wp9Run(t, &unvW, newTenderExchangeStrat(200)); len(tel.Fills) != 0 {
		t.Fatalf("tenderExchangeStrat entered on unverified bar: %+v", tel.Fills)
	}

	dates := wp9Sessions(d1, 8)
	var linW wp9Facts
	linW.flatBars(dates, "005930", spec.MarketEquity, 50_000)
	linW.disclosure(int64(dates[0].KSTMarketCloseMicros()), "005930", "20240502000001", "", tender.OfferDoc{
		RceptNo: "20240502000001", StockCode: "005930", OfferPrice: wp9Px(60_000),
		EndDate: end1, IsCash: true, Condition: tender.ConditionUnconditionalFull,
	})
	linW.disclosure(int64(dates[1].KSTMarketCloseMicros()), "005930", "20240503000002", "", tender.OfferDoc{
		RceptNo: "20240503000002", StockCode: "005930", OfferPrice: wp9Px(1),
		EndDate: endRival, IsCash: true, Condition: tender.ConditionUnconditionalFull,
	})
	_, tel := wp9Run(t, &linW, newTenderExchangeStrat(200))
	if len(tel.Fills) != 2 || tel.Fills[1].Side != spec.SideSell || tel.Fills[1].Date.After(end1) {
		t.Fatalf("competing 1-KRW offer pushed exit past Offer 1 close %s: fills=%+v", end1.ISO(), tel.Fills)
	}
}

func TestRTExploit21_SkippedAmendmentChainNoDoubleEntry(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.May, 2), 10)
	var w wp9Facts
	w.flatBars(dates, "005930", spec.MarketEquity, 50_000)
	w.disclosure(int64(dates[0].KSTMarketCloseMicros()), "005930", "20240502000001", "", buyback.Doc{
		RceptNo: "20240502000001", StockCode: "005930", Action: buyback.ActionAcquire, Shares: 100_000, AmountKRW: 5_000_000_000,
	})
	tsB := int64(dates[4].KSTMarketCloseMicros()) - 10_000_000
	tsC := int64(dates[4].KSTMarketCloseMicros()) - 5_000_000
	w.disclosure(tsB, "005930", "20240508000002", "20240502000001", buyback.Doc{
		RceptNo: "20240508000002", StockCode: "005930", Action: buyback.ActionAcquire, Shares: 100_000, AmountKRW: 5_000_000_000, IsAmendment: true,
	})
	w.disclosure(tsC, "005930", "20240508000003", "20240508000002", buyback.Doc{
		RceptNo: "20240508000003", StockCode: "005930", Action: buyback.ActionAcquire, Shares: 100_000, AmountKRW: 5_000_000_000, IsAmendment: true,
	})
	_, tel := wp9Run(t, &w, newBuybackCliffStrat(2))
	buys := 0
	for _, f := range tel.Fills {
		if f.Side == spec.SideBuy {
			buys++
		}
	}
	if buys != 1 {
		t.Fatalf("skipped amendment chain A<-B<-C caused double entry: buys=%d fills=%+v", buys, tel.Fills)
	}
}

func TestRTExploit22_LongShortPairNoChurnOnFlatTies(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 30)
	var w wp9Facts
	w.flatBars(dates, "000001", spec.MarketEquity, 50_000)
	w.flatBars(dates, "000002", spec.MarketEquity, 50_000)
	_, tel := wp9Run(t, &w, newLongShortPairStrat(5, 3, "NSDS-PAIR"))
	if len(tel.Fills) != 0 {
		t.Fatalf("longShortPairStrat churned %d fills on identical flat 0-bps assets", len(tel.Fills))
	}
}

func TestRTExploit23_CBRefixRejectsUpwardPipeTableRefix(t *testing.T) {
	t.Parallel()
	mp := mezzanine.Parser{}
	pd, err := mp.Parse(event.DisclosureInput{RceptNo: "20240502000001", RceptDt: "20240502", StockCode: "005930", CorpName: "삼성전자", ReportName: "전환가액의조정(전환사채)", PlainText: "| 구분 | 조정전 | 조정후 |\n| 전환가액 | 10,000원 | 15,000원 |\n최저조정가액비율 70%"})
	if err != nil {
		t.Fatal(err)
	}
	md := pd.Detail.(mezzanine.Doc)
	if md.PrevPrice != 10_000 || md.ConversionPrice != 15_000 || !md.IsUpwardRefix {
		t.Fatalf("expected upward refix parsed properly, got %+v", md)
	}

	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	var w wp9Facts
	w.bar(d1, "005930", spec.MarketEquity, 50_000, 50_000, 50_000, true)
	w.disclosure(int64(d1.KSTMarketCloseMicros()), "005930", "20240502000001", "", md)
	w.bar(d2, "005930", spec.MarketEquity, 50_000, 50_000, 50_000, true)
	_, tel := wp9Run(t, &w, newCBRefixStrat(5))
	if len(tel.Fills) != 0 {
		t.Fatalf("cbRefixStrat entered on upward refix: %+v", tel.Fills)
	}
}

func TestRTExploit24_DividendCarryCommonOnlyDPS(t *testing.T) {
	t.Parallel()
	gp := governance.Parser{}
	pd, err := gp.Parse(event.DisclosureInput{RceptNo: "20240315000001", RceptDt: "20240315", StockCode: "005930", CorpName: "삼성전자", ReportName: "현금ㆍ현물배당결정", PlainText: "1주당 배당금: 우선주 2,500원 / 보통주 1,000원\n배당기준일 2024-03-29"})
	if err != nil {
		t.Fatal(err)
	}
	gd := pd.Detail.(governance.Doc)
	if gd.DPS != 1000 {
		t.Fatalf("expected common DPS=1000, got %d", gd.DPS)
	}

	d1 := timeline.MakeDate(2024, time.March, 15)
	d2 := timeline.MakeDate(2024, time.March, 18)
	var w wp9Facts
	w.bar(d1, "005930", spec.MarketEquity, 50_000, 50_000, 50_000, true)
	w.disclosure(int64(d1.KSTMarketCloseMicros()), "005930", "20240315000001", "", gd)
	w.bar(d2, "005930", spec.MarketEquity, 50_000, 50_000, 50_000, true)
	_, tel := wp9Run(t, &w, newDividendCarryStrat(15))
	if len(tel.Fills) != 0 {
		t.Fatalf("dividendCarryStrat entered common stock on preferred DPS: %+v", tel.Fills)
	}
}

func TestR2_01_DisclosureDeepCloneInTimeline(t *testing.T) {
	t.Parallel()
	av := int64(timeline.MakeDate(2026, time.January, 2).KSTMarketCloseMicros())
	ts := timeline.Timestamps{SourceEvent: av, SourceAvailable: av, LocalReceived: av, IngestSeq: 1}
	doc := buyback.Doc{RceptNo: "20260102000001", StockCode: "005930", Action: buyback.ActionAcquire, Shares: 1000, AmountKRW: 50_000_000}
	subKind, raw, err := codec.EncodeDisclosure(doc)
	if err != nil {
		t.Fatal(err)
	}
	origCopy := append([]byte(nil), raw...)
	st, err := timeline.NewStream([]timeline.Fact{
		timeline.NewDisclosureFact(ts, 1, timeline.DisclosureMeta{RceptNo: doc.RceptNo, SubKind: subKind}, raw),
	})
	if err != nil {
		t.Fatal(err)
	}
	raw[0] = 'X'
	dec := timeline.NewDecisionTime(timeline.UtcMicros(av))
	gotSlice := st.CausalSlice(dec)
	gotJSON, ok := gotSlice[0].Value().DisclosureJSON()
	if !ok || !bytes.Equal(gotJSON, origCopy) {
		t.Fatalf("caller mutation leaked into stream: got %q, want %q", gotJSON, origCopy)
	}
	gotJSON[0] = 'Y'
	gotSlice2 := st.CausalSlice(dec)
	gotJSON2, _ := gotSlice2[0].Value().DisclosureJSON()
	if !bytes.Equal(gotJSON2, origCopy) {
		t.Fatalf("accessor mutation leaked into stream: got %q, want %q", gotJSON2, origCopy)
	}
	meta, _ := gotSlice2[0].Value().DisclosureMeta()
	decoded, err := codec.DecodeDisclosure(meta, gotJSON2)
	if err != nil || decoded.(buyback.Doc).Shares != 1000 {
		t.Fatalf("unexpected decoded disclosure: %+v err=%v", decoded, err)
	}
}

func TestR2_10_HasUnnegatedKeywordScansAllOccurrencesInClause(t *testing.T) {
	t.Parallel()
	mixed := "교환사채 신규 발행은 하지 않으나 기존 교환사채 교환대상으로 자사주를 처분함"
	if !event.HasUnnegatedKeyword(mixed, []string{"교환사채"}) {
		t.Fatalf("HasUnnegatedKeyword must detect second affirmative occurrence in same clause")
	}
	allNegated := "교환사채 신규 발행은 하지 않으며 추가 교환사채 발행 계획 없음"
	if event.HasUnnegatedKeyword(allNegated, []string{"교환사채"}) {
		t.Fatalf("HasUnnegatedKeyword must return false when all occurrences are negated")
	}
	pd, err := (buyback.Parser{}).Parse(event.DisclosureInput{
		RceptNo: "20260101000009", RceptDt: "20260101", StockCode: "005930", CorpName: "삼성전자",
		ReportName: "자기주식 처분 결정", PlainText: "처분예정주식수: 10,000주\n처분예정금액: 500,000,000원\n처분목적: " + mixed,
	})
	if err != nil {
		t.Fatal(err)
	}
	doc := pd.Detail.(buyback.Doc)
	if !doc.IsThirdPartyOrEB {
		t.Fatalf("buyback.Parser must flag IsThirdPartyOrEB=true when second EB mention in clause is affirmative")
	}
}

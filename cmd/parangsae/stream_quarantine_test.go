package main

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	quarantineBondText    = "2. 사채의 권면(전자등록)총액 (원) | 3,000,000,000\n전환가액 (원/주) | 1,486\n전환가액 결정방법 | 가중산술평균주가\n전환에 따라발행할 주식 | 종류 | 기명식 보통주\n주식수 | 2,018,842\n"
	quarantineAcquireText = "1. 취득예정주식(주) | 보통주식 | 100,000\n기타주식 | -\n2. 취득예정금액(원) | 보통주식 | 1,500,000,000\n기타주식 | -\n"
	quarantineAcquireName = "주요사항보고서(자기주식취득결정)"
)

func quarantinePayloads(t *testing.T, stream *timeline.Stream) map[string]any {
	t.Helper()
	last, ok := stream.LastAvailable()
	if !ok {
		t.Fatal("empty stream")
	}
	payloads := make(map[string]any)
	for _, cf := range stream.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
		if rec, isDisclosure := cf.Value().Payload.(pit.DisclosureRecord); isDisclosure {
			payloads[rec.RceptNo] = rec.Payload
		}
	}
	return payloads
}

func TestStreamQuarantinesUnreadDisclosuresAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	d := timeline.MakeDate(2024, time.December, 16)
	next := timeline.MakeDate(2024, time.December, 17)
	line := func(fam event.Family, rceptNo, reportName, plain string) string {
		return wp4DisclosureLine(t, d, "005930", fam, rceptNo, "", reportName, plain)
	}
	const bondName = "주요사항보고서(전환사채권발행결정)"
	body := wp4JoinLines(
		wp4BarLine(d, "005930", 15_000, 15_000, 15_000, 15_000),
		line(event.FamilyMezzanine, "20241216000001", bondName, quarantineBondText),
		line(event.FamilyMezzanine, "20241216000002", bondName, strings.Replace(quarantineBondText, "전환가액 (원/주) | 1,486\n", "", 1)),
		line(event.FamilyBuyback, "20241216000003", quarantineAcquireName, quarantineAcquireText),
		line(event.FamilyBuyback, "20241216000004", quarantineAcquireName, "본문 별첨 참조"),
		line(event.FamilyBuyback, "20241216000362", quarantineAcquireName, "1. 취득예정주식(주) | 보통주식 | -\n기타주식 | 829,012\n2. 취득예정금액(원) | 보통주식 | -\n기타주식 | 6,263,580,280\n"),
		line(event.FamilyRights, "20241216000005", "주요사항보고서(유상증자결정)", "깨진 본문 아무 필드도 없음"),
		line(event.FamilyContract, "20241216000006", "단일판매ㆍ공급계약체결", "계약금액: USD 50,000,000"),
		wp4BarLine(next, "005930", 15_000, 15_000, 15_000, 15_000),
	)
	stream, _, err := streamjsonl.Decode(strings.NewReader(body))
	if err != nil {
		t.Fatalf("one unreadable filing must not fail the whole file: %v", err)
	}
	if stream.Len() != 9 {
		t.Fatalf("stream has %d facts, want 9", stream.Len())
	}
	want := []event.QuarantinedDisclosure{
		{Family: event.FamilyMezzanine, RceptNo: "20241216000002", UnreadFields: "conversion_price"},
		{Family: event.FamilyBuyback, RceptNo: "20241216000004", UnreadFields: "shares,amount"},
		{Family: event.FamilyRights, RceptNo: "20241216000005", UnreadFields: "method,new_shares,issue_price"},
		{Family: event.FamilyContract, RceptNo: "20241216000006", UnreadFields: "contract_amount"},
	}
	got := event.QuarantinedIn(stream)
	if len(got) != len(want) {
		t.Fatalf("quarantined %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("quarantined[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	doc, ok := quarantinePayloads(t, stream)["20241216000362"].(buyback.Doc)
	if !ok || doc.Shares != 0 || doc.AmountKRW != 0 || doc.OtherShares != 829_012 {
		t.Fatalf("a stated dash is a true zero and must stay a readable filing, got %+v", doc)
	}
}

func TestBlankCommonCellIsQuarantinedInsteadOfBought(t *testing.T) {
	t.Parallel()
	const blankCommon = "1. 취득예정주식(주) | 보통주식\n기타주식 | 829,012\n2. 취득예정금액(원) | 보통주식\n기타주식 | 6,263,580,280\n"
	dates := wp9Sessions(timeline.MakeDate(2024, time.March, 4), 10)
	for layout, plain := range map[string]string{"rows": blankCommon, "one_cell_per_line": strings.ReplaceAll(blankCommon, " | ", "\n")} {
		lines := []string{wp4DisclosureLine(t, dates[0], "005930", event.FamilyBuyback, "20240304000362", "", quarantineAcquireName, plain)}
		for _, d := range dates {
			lines = append(lines, wp4BarLine(d, "005930", 15_000, 15_000, 15_000, 15_000))
		}
		stream, _, err := streamjsonl.Decode(strings.NewReader(wp4JoinLines(lines...)))
		if err != nil {
			t.Fatal(err)
		}
		if got := event.QuarantinedIn(stream); len(got) != 1 || got[0].UnreadFields != "shares,amount" {
			t.Fatalf("%s: quarantined %+v, want the filing with the blank common cells", layout, got)
		}
		res, err := engine.Run(stream, &buybackCliffStrat{holdDays: 3}, wp9CourtConfig(instrument.MarketKRXKOSPI))
		if err != nil {
			t.Fatal(err)
		}
		if buys := wp9FillDates(res, "005930", ledger.SideBuy); len(buys) != 0 {
			t.Fatalf("%s: a preferred purchase bought the common stock on %v", layout, wp9ISO(buys))
		}
	}
}

func TestStreamQuarantinesUnreadSizesAndPrices(t *testing.T) {
	t.Parallel()
	const offering = "1. 신주의 종류와 수 | 보통주식 (주) | 30,120,482\n기타주식 (주) | -\n5. 증자방식 | 주주배정후 실권주 일반공모\n6. 신주 발행가액 | 확정발행가 | 보통주식 (원) | -\n기타주식 (원) | -\n예정발행가 | 보통주식 (원) | 6,640 | 확정예정일 | 2025년 02월 21일\n기타주식 (원) | - | 확정예정일 | -\n8. 신주배정기준일 | 2025년 01월 15일\n"
	d := timeline.MakeDate(2024, time.December, 24)
	replaced := func(text string, pairs ...string) string { return strings.NewReplacer(pairs...).Replace(text) }
	cases := []struct {
		name, reportName, plain, want string
		fam                           event.Family
	}{
		{"offering_complete", "주요사항보고서(유상증자결정)", offering, "", event.FamilyRights},
		{"offering_values_in_an_attachment", "주요사항보고서(유상증자결정)", replaced(offering, "30,120,482", "별첨 참조", "6,640", "별첨 참조"), "new_shares,issue_price", event.FamilyRights},
		{"offering_labels_renamed", "주요사항보고서(유상증자결정)", replaced(offering, "신주의 종류와 수", "발행할 신주", "예정발행가", "예상발행가"), "new_shares,issue_price", event.FamilyRights},
		{"offering_price_undecided", "주요사항보고서(유상증자결정)", replaced(offering, "6,640", "-"), "", event.FamilyRights},
		{"purchase_shares_in_an_attachment", quarantineAcquireName, replaced(quarantineAcquireText, "100,000", "별첨 참조", "1,500,000,000", "-"), "shares", event.FamilyBuyback},
		{"purchase_amount_in_an_attachment", quarantineAcquireName, replaced(quarantineAcquireText, "100,000", "-", "1,500,000,000", "별첨 참조"), "amount", event.FamilyBuyback},
		{"purchase_sized_by_shares_only", quarantineAcquireName, replaced(quarantineAcquireText, "1,500,000,000", "별첨 참조"), "", event.FamilyBuyback},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream, _, err := streamjsonl.Decode(strings.NewReader(wp4JoinLines(
				wp4BarLine(d, "005930", 15_000, 15_000, 15_000, 15_000),
				wp4DisclosureLine(t, d, "005930", tc.fam, "20241224000481", "", tc.reportName, tc.plain),
			)))
			if err != nil {
				t.Fatal(err)
			}
			got := event.QuarantinedIn(stream)
			if tc.want == "" && len(got) != 0 {
				t.Fatalf("quarantined %+v, want a readable filing", got)
			}
			if tc.want != "" && (len(got) != 1 || got[0].UnreadFields != tc.want) {
				t.Fatalf("quarantined %+v, want unread %q", got, tc.want)
			}
		})
	}
}

func TestQuarantinedAmendmentStillRetiresItsOriginal(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.March, 4), 10)
	filed := dates[0]
	original := wp4DisclosureLine(t, filed, "005930", event.FamilyBuyback, "20240304000001", "", quarantineAcquireName, quarantineAcquireText)
	amended := func(plain string) string {
		return wp4DisclosureLine(t, filed, "005930", event.FamilyBuyback, "20240304000002", "20240304000001", "[기재정정]"+quarantineAcquireName, plain)
	}
	cases := []struct {
		name     string
		filings  []string
		wantBuys int
	}{
		{"original_only", []string{original}, 1},
		{"readable_amendment", []string{original, amended(quarantineAcquireText)}, 1},
		{"unreadable_amendment", []string{original, amended("본문 별첨 참조")}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lines := append([]string(nil), tc.filings...)
			for _, d := range dates {
				lines = append(lines, wp4BarLine(d, "005930", 15_000, 15_000, 15_000, 15_000))
			}
			stream, _, err := streamjsonl.Decode(strings.NewReader(wp4JoinLines(lines...)))
			if err != nil {
				t.Fatal(err)
			}
			res, err := engine.Run(stream, &buybackCliffStrat{holdDays: 3}, wp9CourtConfig(instrument.MarketKRXKOSPI))
			if err != nil {
				t.Fatal(err)
			}
			if buys := wp9FillDates(res, "005930", ledger.SideBuy); len(buys) != tc.wantBuys {
				t.Fatalf("buys = %v, want %d", wp9ISO(buys), tc.wantBuys)
			}
		})
	}
}

func TestCollectWritesAndReportsQuarantinedFilings(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "b001.jsonl")
	filing := func(rceptNo, plain string) opendart.RawDisclosure {
		return opendart.RawDisclosure{
			Item:      opendart.ListItem{CorpCls: "Y", CorpName: "삼성전자", StockCode: "005930", FlrNm: "삼성전자", ReportNm: quarantineAcquireName, RceptNo: rceptNo, RceptDt: rceptNo[:8]},
			PlainText: plain,
		}
	}
	linked, err := opendart.LinkAmendmentChains([]opendart.RawDisclosure{filing("20240304000001", quarantineAcquireText), filing("20240305000002", "본문 별첨 참조")})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	cs := &collectState{
		opt:            collectOptions{streamOut: path, allowMissingDelisted: true},
		logger:         slog.New(slog.NewTextHandler(&logs, nil)),
		endDate:        timeline.MakeDate(2024, time.March, 6),
		linkedDocs:     linked,
		resolvedMarket: map[string]instrument.Market{"005930": instrument.MarketKRXKOSPI},
	}
	if err := cs.writeCollectStream(t.Context()); err != nil {
		t.Fatalf("an unreadable filing must not block the stream: %v", err)
	}
	if out := logs.String(); !strings.Contains(out, "quarantined") || !strings.Contains(out, "count=1") || !strings.Contains(out, "20240305000002") || !strings.Contains(out, "shares,amount") {
		t.Fatalf("collect log does not report the quarantined filing:\n%s", out)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("본문 별첨 참조")) {
		t.Fatal("the raw filing must stay in the stream file")
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	stream, _, err := loadReportedStream(path, quiet)
	if err != nil || len(event.QuarantinedIn(stream)) != 1 {
		t.Fatalf("reloaded stream err=%v", err)
	}
}

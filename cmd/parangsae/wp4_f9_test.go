package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const wp4TenderPlain = "현금 공개매수가격 13,000원 공개매수예정수량 100,000주 응모주식수 전부를 매수 공개매수기간 2024-05-02 ~ 2024-05-20"

func wp4DisclosureLine(t testing.TB, date timeline.Date, symbol string, fam event.Family, rceptNo, supersedes, reportName, plain string) string {
	t.Helper()
	ts := date.KSTMarketOpenMicros() + streamjsonl.EOD1800OffsetMicros
	b, err := json.Marshal(streamjsonl.Record{
		Kind: "disclosure", Date: date,
		EventTs: timeline.NewEventTs(ts), AvailableTs: timeline.NewAvailableTs(ts), ReceivedTs: timeline.NewReceivedTs(ts),
		Symbol: symbol, Market: "KRX_KOSPI",
		Disclosure: &streamjsonl.Disclosure{
			Family: fam, RceptNo: rceptNo, Supersedes: supersedes,
			ReportName: reportName, PlainText: plain, TimeSource: "estimated_eod_1800_kst",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWP4DecodeStreamNamesEarliestViolatingChildDeterministically(t *testing.T) {
	t.Parallel()
	parentDay := timeline.MakeDate(2024, time.May, 2)
	childDay := timeline.MakeDate(2024, time.May, 3)
	cases := []struct {
		name         string
		parentSymbol string
		parentFamily event.Family
		parentReport string
		parentPlain  string
		want         string
	}{
		{
			name:         "cross_symbol",
			parentSymbol: "000660",
			parentFamily: event.FamilyTender,
			parentReport: "공개매수신고서",
			parentPlain:  wp4TenderPlain,
			want:         "line 3: disclosure 20240503000009 (005930) cannot supersede cross-symbol 20240502000001 (000660)",
		},
		{
			name:         "cross_family",
			parentSymbol: "005930",
			parentFamily: event.FamilyBuyback,
			parentReport: "자기주식 취득 결정",
			parentPlain:  "취득예정주식수: 100,000주\n취득예정금액: 5,000,000,000원",
			want:         "line 3: disclosure 20240503000009 (tender) cannot supersede cross-family 20240502000001 (buyback)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Join([]string{
				wp4DisclosureLine(t, childDay, "005930", event.FamilyTender, "20240503000009", "20240502000001", "[기재정정]공개매수신고서", wp4TenderPlain),
				wp4DisclosureLine(t, childDay, "005930", event.FamilyTender, "20240503000002", "20240502000001", "[기재정정]공개매수신고서", wp4TenderPlain),
				wp4DisclosureLine(t, parentDay, tc.parentSymbol, tc.parentFamily, "20240502000001", "", tc.parentReport, tc.parentPlain),
			}, "\n") + "\n"
			for i := 0; i < 64; i++ {
				_, _, err := streamjsonl.Decode(strings.NewReader(body))
				if err == nil || err.Error() != tc.want {
					t.Fatalf("iteration %d: got %v, want %q", i, err, tc.want)
				}
			}
		})
	}
}

func wp4SupersedesPairsStream(b testing.TB, pairs int) string {
	day := timeline.MakeDate(2024, time.May, 2)
	var sb strings.Builder
	for i := 0; i < pairs; i++ {
		parent := fmt.Sprintf("20240502%06d", 2*i+1)
		child := fmt.Sprintf("20240502%06d", 2*i+2)
		sym := fmt.Sprintf("%06d", 100000+i)
		sb.WriteString(wp4DisclosureLine(b, day, sym, event.FamilyTender, parent, "", "공개매수신고서", wp4TenderPlain))
		sb.WriteByte('\n')
		sb.WriteString(wp4DisclosureLine(b, day, sym, event.FamilyTender, child, parent, "[기재정정]공개매수신고서", wp4TenderPlain))
		sb.WriteByte('\n')
	}
	return sb.String()
}

func BenchmarkWP4DecodeStream5000SupersedingDisclosures(b *testing.B) {
	body := wp4SupersedesPairsStream(b, 2500)
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := streamjsonl.Decode(strings.NewReader(body)); err != nil {
			b.Fatal(err)
		}
	}
}

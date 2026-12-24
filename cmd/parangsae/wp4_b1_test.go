package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp4AfterHoursFilings() []opendart.RawDisclosure {
	return []opendart.RawDisclosure{
		{
			Item: opendart.ListItem{
				CorpCls: "K", CorpName: "제이스코홀딩스", StockCode: "023440", FlrNm: "제이스코홀딩스",
				ReportNm: "[기재정정]주요사항보고서(유상증자결정)", RceptNo: "20241213000657", RceptDt: "20241216",
			},
			PlainText: "신주의 종류와 수 보통주식 1,000,000주\n예정발행가액 7,000원",
		},
		{
			Item: opendart.ListItem{
				CorpCls: "K", CorpName: "KS인더스트리", StockCode: "101000", FlrNm: "KS인더스트리",
				ReportNm: "[기재정정]주요사항보고서(전환사채권발행결정)", RceptNo: "20261221000389", RceptDt: "20261222",
			},
			PlainText: "사채의 권면총액 3,000,000,000원\n전환가액 1,000원",
		},
		{
			Item: opendart.ListItem{
				CorpCls: "K", CorpName: "비트맥스", StockCode: "377030", FlrNm: "비트맥스",
				ReportNm: "주요사항보고서(자기전환사채만기전취득결정)", RceptNo: "20261221000400", RceptDt: "20261222",
			},
			PlainText: "취득 사채의 권면총액 2,000,000,000원",
		},
	}
}

func wp4CollectShapedDisclosureRecords(t *testing.T, raws []opendart.RawDisclosure) []streamjsonl.Record {
	t.Helper()
	linked, err := opendart.LinkAmendmentChains(raws)
	if err != nil {
		t.Fatalf("LinkAmendmentChains: %v", err)
	}
	var recs []streamjsonl.Record
	for _, ld := range linked {
		fdt, err := parseFilingDate(ld.Item)
		if err != nil {
			t.Fatal(err)
		}
		fam, ok := streamjsonl.DisclosureFamily(ld.Item.ReportNm)
		if !ok {
			t.Fatalf("no event family for %q", ld.Item.ReportNm)
		}
		recs = append(recs, streamjsonl.Record{
			Kind:        "disclosure",
			Date:        fdt,
			EventTs:     ld.EventTs,
			AvailableTs: ld.AvailableTs,
			ReceivedTs:  timeline.NewReceivedTs(ld.AvailableTs.Micros()),
			Symbol:      ld.Item.StockCode,
			Market:      "KRX_KOSDAQ",
			Disclosure: &streamjsonl.Disclosure{
				Family:     fam,
				RceptNo:    ld.Item.RceptNo,
				Supersedes: ld.Supersedes,
				CorpCode:   ld.Item.CorpCode,
				CorpName:   ld.Item.CorpName,
				ReportName: ld.Item.ReportNm,
				PlainText:  ld.PlainText,
				TimeSource: ld.TimeSource,
			},
		})
	}
	return recs
}

func wp4FilingEOD(t *testing.T, compact string) timeline.UtcMicros {
	t.Helper()
	d, err := timeline.ParseDate(compact)
	if err != nil {
		t.Fatal(err)
	}
	return d.KSTMarketOpenMicros() + streamjsonl.EOD1800OffsetMicros
}

func wp4ReadStreamRecords(t *testing.T, path string) []streamjsonl.Record {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []streamjsonl.Record
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<24)
	for sc.Scan() {
		var rec streamjsonl.Record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatal(err)
		}
		out = append(out, rec)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWP4StreamWriteAcceptsAfterHoursFilingsAtSubmissionDate(t *testing.T) {
	t.Parallel()
	raws := wp4AfterHoursFilings()
	rceptDtByNo := make(map[string]string, len(raws))
	for _, r := range raws {
		rceptDtByNo[r.Item.RceptNo] = r.Item.RceptDt
	}
	path := filepath.Join(t.TempDir(), "after_hours.jsonl")
	if err := WriteStreamJSONL(path, wp4CollectShapedDisclosureRecords(t, raws)); err != nil {
		t.Fatalf("WriteStreamJSONL rejected after-hours filings: %v", err)
	}

	written := wp4ReadStreamRecords(t, path)
	if len(written) != len(raws) {
		t.Fatalf("expected %d written records, got %d", len(raws), len(written))
	}
	for _, rec := range written {
		d := rec.Disclosure
		submitted, err := timeline.ParseDate(d.RceptNo[:8])
		if err != nil {
			t.Fatal(err)
		}
		if rec.Date != submitted {
			t.Fatalf("%s: date %s, want submission date %s", d.RceptNo, rec.Date.ISO(), submitted.ISO())
		}
		if got := timeline.DateFromKSTMicros(rec.EventTs.Micros()); got != submitted {
			t.Fatalf("%s: event_ts on %s, want %s", d.RceptNo, got.ISO(), submitted.ISO())
		}
		wantAvail := wp4FilingEOD(t, rceptDtByNo[d.RceptNo])
		if rec.AvailableTs.Micros() != wantAvail || rec.ReceivedTs.Micros() != wantAvail {
			t.Fatalf("%s: available/received %d/%d, want public filing time %d", d.RceptNo, rec.AvailableTs.Micros(), rec.ReceivedTs.Micros(), wantAvail)
		}
		if d.TimeSource != opendart.TimeSourceEstimatedEOD1800KST {
			t.Fatalf("%s: time_source %q", d.RceptNo, d.TimeSource)
		}
	}

	stream, _, err := LoadStreamJSONL(path)
	if err != nil {
		t.Fatalf("LoadStreamJSONL rejected canonical after-hours stream: %v", err)
	}
	last, ok := stream.LastAvailable()
	if !ok {
		t.Fatal("empty stream")
	}
	facts := stream.CausalSlice(timeline.NewDecisionTime(last.Micros()))
	if len(facts) != len(raws) {
		t.Fatalf("expected %d facts, got %d", len(raws), len(facts))
	}
	for _, cf := range facts {
		f := cf.Value()
		rec, ok := f.Payload.(pit.DisclosureRecord)
		if !ok {
			t.Fatalf("unexpected payload %T", f.Payload)
		}
		wantAvail := wp4FilingEOD(t, rceptDtByNo[rec.RceptNo])
		if f.TS.Available.Micros() != wantAvail || rec.AvailableTs.Micros() != wantAvail {
			t.Fatalf("%s: fact available %d / record available %d, want %d (no lookahead before public filing)", rec.RceptNo, f.TS.Available.Micros(), rec.AvailableTs.Micros(), wantAvail)
		}
		if f.TS.Event.Micros() > f.TS.Available.Micros() {
			t.Fatalf("%s: event_ts after available_ts", rec.RceptNo)
		}
	}
}

func TestWP4StreamWriteKeepsSubmissionDayEventTsOfAfterHoursFiling(t *testing.T) {
	t.Parallel()
	recs := wp4CollectShapedDisclosureRecords(t, wp4AfterHoursFilings()[:1])
	rec := recs[0]
	submitted := timeline.MakeDate(2024, time.December, 13)
	submittedEvent := submitted.KSTMarketOpenMicros() + 8*3600*1_000_000
	rec.EventTs = timeline.NewEventTs(submittedEvent)
	path := filepath.Join(t.TempDir(), "submission_day_event.jsonl")
	if err := WriteStreamJSONL(path, []streamjsonl.Record{rec}); err != nil {
		t.Fatalf("WriteStreamJSONL rejected after-hours filing with submission-day event_ts: %v", err)
	}
	written := wp4ReadStreamRecords(t, path)
	if len(written) != 1 {
		t.Fatalf("expected 1 record, got %d", len(written))
	}
	got := written[0]
	if got.Date != submitted || got.EventTs.Micros() != submittedEvent {
		t.Fatalf("got date %s event_ts %d, want %s and unchanged %d", got.Date.ISO(), got.EventTs.Micros(), submitted.ISO(), submittedEvent)
	}
	if want := wp4FilingEOD(t, "20241216"); got.AvailableTs.Micros() != want {
		t.Fatalf("available_ts %d, want public filing time %d", got.AvailableTs.Micros(), want)
	}
	if _, _, err := LoadStreamJSONL(path); err != nil {
		t.Fatalf("LoadStreamJSONL: %v", err)
	}
}

func TestWP4StreamWriteStillRejectsFilingDatedBeforeSubmission(t *testing.T) {
	t.Parallel()
	early := timeline.MakeDate(2024, time.December, 12)
	ts := early.KSTMarketOpenMicros() + streamjsonl.EOD1800OffsetMicros
	rec := streamjsonl.Record{
		Kind: "disclosure", Date: early,
		EventTs: timeline.NewEventTs(ts), AvailableTs: timeline.NewAvailableTs(ts), ReceivedTs: timeline.NewReceivedTs(ts),
		Symbol: "023440", Market: "KRX_KOSDAQ",
		Disclosure: &streamjsonl.Disclosure{
			Family: event.FamilyRights, RceptNo: "20241213000657",
			ReportName: "[기재정정]주요사항보고서(유상증자결정)",
			PlainText:  "신주의 종류와 수 보통주식 1,000,000주\n예정발행가액 7,000원",
		},
	}
	err := WriteStreamJSONL(filepath.Join(t.TempDir(), "early.jsonl"), []streamjsonl.Record{rec})
	if err == nil || !strings.Contains(err.Error(), "mismatches rcept_no prefix") {
		t.Fatalf("expected rcept_no prefix rejection for a date before submission, got %v", err)
	}
}

func TestWP4StreamWriteKeepsRejectingAcausalAfterHoursFiling(t *testing.T) {
	t.Parallel()
	recs := wp4CollectShapedDisclosureRecords(t, wp4AfterHoursFilings()[:1])
	rec := recs[0]
	rec.AvailableTs = timeline.NewAvailableTs(rec.EventTs.Micros() - 3600*1_000_000)
	rec.ReceivedTs = timeline.NewReceivedTs(rec.AvailableTs.Micros())
	err := WriteStreamJSONL(filepath.Join(t.TempDir(), "acausal.jsonl"), []streamjsonl.Record{rec})
	if !errors.Is(err, timeline.ErrAcausalTimestamp) {
		t.Fatalf("expected acausal after-hours filing to stay rejected, got %v", err)
	}
}

func TestWP4StreamDecodeKeepsStrictSubmissionDate(t *testing.T) {
	t.Parallel()
	recs := wp4CollectShapedDisclosureRecords(t, wp4AfterHoursFilings()[:1])
	line, err := json.Marshal(recs[0])
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = streamjsonl.Decode(strings.NewReader(string(line) + "\n"))
	if err == nil || !strings.Contains(err.Error(), "mismatches rcept_no prefix") {
		t.Fatalf("expected decoder to keep rejecting date != rcept_no prefix, got %v", err)
	}
}

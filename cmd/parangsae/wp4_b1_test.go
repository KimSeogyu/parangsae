package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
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

func wp4CollectShapedDisclosureFacts(t *testing.T, raws []opendart.RawDisclosure) (spec.MutableInterner, []timeline.Fact) {
	t.Helper()
	linked, err := opendart.LinkAmendmentChains(raws)
	if err != nil {
		t.Fatalf("LinkAmendmentChains: %v", err)
	}
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		t.Fatal(err)
	}
	interner := spec.NewMutableInternerFrom(nil)
	var facts []timeline.Fact
	for i, ld := range linked {
		parsed, err := codec.ParseDisclosure(event.DisclosureInput{
			RceptNo:    ld.Item.RceptNo,
			RceptDt:    ld.Item.RceptDt,
			StockCode:  ld.Item.StockCode,
			CorpName:   ld.Item.CorpName,
			ReportName: ld.Item.ReportNm,
			PlainText:  ld.PlainText,
		})
		if err != nil {
			t.Fatalf("ParseDisclosure %s: %v", ld.Item.RceptNo, err)
		}
		parsed.Supersedes = ld.Supersedes
		parsed.AvailableTs = ld.AvailableTs
		key := interner.Intern(spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: ld.Item.StockCode}, spec.BoardKOSDAQ)
		f, err := codec.ToDisclosureFact(parsed, key, cal, uint64(i+1))
		if err != nil {
			t.Fatalf("ToDisclosureFact %s: %v", ld.Item.RceptNo, err)
		}
		f.TS.SourceEvent = ld.EventTs
		f.TS.SourceAvailable = ld.AvailableTs
		f.TS.LocalReceived = ld.AvailableTs
		facts = append(facts, f)
	}
	return interner, facts
}

func wp4FilingEOD(t *testing.T, compact string) int64 {
	t.Helper()
	d, err := timeline.ParseDate(compact)
	if err != nil {
		t.Fatal(err)
	}
	return int64(d.KSTMarketOpenMicros()) + spec.KRXEOD1800OffsetMicros
}

func TestWP4DatasetAcceptsAfterHoursFilingsAtSubmissionDate(t *testing.T) {
	t.Parallel()
	raws := wp4AfterHoursFilings()
	rceptDtByNo := make(map[string]string, len(raws))
	for _, r := range raws {
		rceptDtByNo[r.Item.RceptNo] = r.Item.RceptDt
	}
	interner, facts := wp4CollectShapedDisclosureFacts(t, raws)
	manifestPath := wp5WriteParquetManifest(t, filepath.Join(t.TempDir(), "ds"), "dev", spec.AssetKRXEquity, "1d", "", "", interner, facts)
	written, _ := wp5ReadManifestFacts(t, manifestPath)
	if len(written) != len(raws) {
		t.Fatalf("expected %d written facts, got %d", len(raws), len(written))
	}
	for _, f := range written {
		meta, ok := f.DisclosureMeta()
		if !ok {
			t.Fatalf("expected disclosure metadata, got %+v", f)
		}
		wantDate, err := timeline.ParseDate(rceptDtByNo[meta.RceptNo])
		if err != nil {
			t.Fatal(err)
		}
		if got := timeline.DateFromKSTMicros(timeline.UtcMicros(f.TS.SourceEvent)); got != wantDate {
			t.Fatalf("%s: event_ts on %s, want public filing date %s", meta.RceptNo, got.ISO(), wantDate.ISO())
		}
		wantAvail := wp4FilingEOD(t, rceptDtByNo[meta.RceptNo])
		if f.TS.SourceAvailable != wantAvail || f.TS.LocalReceived != wantAvail {
			t.Fatalf("%s: available/received %d/%d, want public filing time %d", meta.RceptNo, f.TS.SourceAvailable, f.TS.LocalReceived, wantAvail)
		}
		if f.TS.SourceEvent > f.TS.SourceAvailable {
			t.Fatalf("%s: event_ts after available_ts", meta.RceptNo)
		}
	}
}

func TestWP4DatasetKeepsSubmissionDayEventTsOfAfterHoursFiling(t *testing.T) {
	t.Parallel()
	interner, facts := wp4CollectShapedDisclosureFacts(t, wp4AfterHoursFilings()[:1])
	submitted := timeline.MakeDate(2024, time.December, 13)
	submittedEvent := int64(submitted.KSTMarketOpenMicros()) + 8*3600*1_000_000
	facts[0].TS.SourceEvent = submittedEvent
	manifestPath := wp5WriteParquetManifest(t, filepath.Join(t.TempDir(), "ds"), "dev", spec.AssetKRXEquity, "1d", "", "", interner, facts)
	written, _ := wp5ReadManifestFacts(t, manifestPath)
	if len(written) != 1 {
		t.Fatalf("expected 1 fact, got %d", len(written))
	}
	if written[0].TS.SourceEvent != submittedEvent {
		t.Fatalf("got event_ts %d, want unchanged %d", written[0].TS.SourceEvent, submittedEvent)
	}
	if want := wp4FilingEOD(t, "20241216"); written[0].TS.SourceAvailable != want {
		t.Fatalf("available_ts %d, want public filing time %d", written[0].TS.SourceAvailable, want)
	}
}

func TestWP4LinkAmendmentChainsRejectsFilingDatedBeforeSubmission(t *testing.T) {
	t.Parallel()
	early := wp4AfterHoursFilings()[:1]
	early[0].EventTs = int64(timeline.MakeDate(2024, time.December, 12).KSTMarketOpenMicros())
	_, err := opendart.LinkAmendmentChains(early)
	if !errors.Is(err, timeline.ErrAcausalTimestamp) || !strings.Contains(err.Error(), "2024-12-16") {
		t.Fatalf("expected acausal rejection for event_ts before filing date, got %v", err)
	}
}

func TestWP4DatasetRejectsAcausalAfterHoursFiling(t *testing.T) {
	t.Parallel()
	interner, facts := wp4CollectShapedDisclosureFacts(t, wp4AfterHoursFilings()[:1])
	f := facts[0]
	f.TS.SourceAvailable = f.TS.SourceEvent - 3600*1_000_000
	f.TS.LocalReceived = f.TS.SourceAvailable
	if _, err := timeline.NewStream([]timeline.Fact{f}); !errors.Is(err, timeline.ErrAcausalTimestamp) {
		t.Fatalf("expected timeline.NewStream to reject acausal fact, got %v", err)
	}
	bw, err := parquet.NewBucketWriter(filepath.Join(t.TempDir(), "ds"), filepath.Join(t.TempDir(), "m.json"), parquet.WriteMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", Interner: interner,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bw.Close() }()
	if err := bw.Add(f); err == nil || !strings.Contains(err.Error(), "invalid timestamps") {
		t.Fatalf("expected acausal after-hours filing to stay rejected by Parquet writer, got %v", err)
	}
}

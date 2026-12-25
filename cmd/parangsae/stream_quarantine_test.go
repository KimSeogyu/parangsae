package main

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	quarantineBondText    = "2. 사채의 권면(전자등록)총액 (원) | 3,000,000,000\n전환가액 (원/주) | 1,486\n전환가액 결정방법 | 가중산술평균주가\n전환에 따라발행할 주식 | 종류 | 기명식 보통주\n주식수 | 2,018,842\n"
	quarantineAcquireText = "1. 취득예정주식(주) | 보통주식 | 100,000\n기타주식 | -\n2. 취득예정금액(원) | 보통주식 | 1,500,000,000\n기타주식 | -\n"
	quarantineAcquireName = "주요사항보고서(자기주식취득결정)"
)

func quarantineParquetDisclosures(t *testing.T, w *wp9Facts) ([]forward.QuarantinedDisclosureMeta, map[string]event.DisclosureDetail) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ds")
	_, meta := w.build(spec.AssetKRXEquity, "dev")
	mf := wp5WriteParquetManifest(t, dir, "dev", spec.AssetKRXEquity, "1d", "", "", meta.Interner, w.facts)
	facts, _ := wp5ReadManifestFacts(t, mf)
	var metas []forward.QuarantinedDisclosureMeta
	payloads := make(map[string]event.DisclosureDetail)
	for _, f := range facts {
		if f.Kind != timeline.FactDisclosure {
			continue
		}
		dm, _ := f.DisclosureMeta()
		raw, _ := f.DisclosureJSON()
		det, err := codec.DecodeDisclosure(dm, raw)
		if err != nil {
			t.Fatalf("DecodeDisclosure %s: %v", dm.RceptNo, err)
		}
		payloads[dm.RceptNo] = det
		if q, ok := det.(event.QuarantinedDisclosure); ok {
			metas = append(metas, forward.QuarantinedDisclosureMeta{RceptNo: q.RceptNo, Family: string(q.Family), UnreadFields: q.UnreadFields})
		}
	}
	return metas, payloads
}

func addParsedDisclosure(t *testing.T, w *wp9Facts, d timeline.Date, sym, rceptNo, supersedes, reportName, plain string) {
	t.Helper()
	parsed, err := codec.ParseDisclosure(event.DisclosureInput{
		RceptNo: rceptNo, RceptDt: d.Compact(), StockCode: sym, ReportName: reportName, PlainText: plain,
	})
	if err != nil {
		t.Fatalf("ParseDisclosure %s: %v", rceptNo, err)
	}
	parsed.Supersedes = supersedes
	availUs := d.KSTMarketOpenMicros() + timeline.UtcMicros(spec.KRXEOD1800OffsetMicros)
	w.disclosure(int64(availUs), sym, rceptNo, supersedes, parsed.StreamPayload())
}

func TestStreamQuarantinesUnreadDisclosuresAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	d := timeline.MakeDate(2024, time.December, 16)
	next := timeline.MakeDate(2024, time.December, 17)
	const bondName = "주요사항보고서(전환사채권발행결정)"
	var w wp9Facts
	w.bar(d, "005930", spec.MarketEquity, 15_000, 15_000, 15_000, true)
	addParsedDisclosure(t, &w, d, "005930", "20241216000001", "", bondName, quarantineBondText)
	addParsedDisclosure(t, &w, d, "005930", "20241216000002", "", bondName, strings.Replace(quarantineBondText, "전환가액 (원/주) | 1,486\n", "", 1))
	addParsedDisclosure(t, &w, d, "005930", "20241216000003", "", quarantineAcquireName, quarantineAcquireText)
	addParsedDisclosure(t, &w, d, "005930", "20241216000004", "", quarantineAcquireName, "본문 별첨 참조")
	addParsedDisclosure(t, &w, d, "005930", "20241216000362", "", quarantineAcquireName, "1. 취득예정주식(주) | 보통주식 | -\n기타주식 | 829,012\n2. 취득예정금액(원) | 보통주식 | -\n기타주식 | 6,263,580,280\n")
	addParsedDisclosure(t, &w, d, "005930", "20241216000005", "", "주요사항보고서(유상증자결정)", "깨진 본문 아무 필드도 없음")
	addParsedDisclosure(t, &w, d, "005930", "20241216000006", "", "단일판매ㆍ공급계약체결", "계약금액: USD 50,000,000")
	w.bar(next, "005930", spec.MarketEquity, 15_000, 15_000, 15_000, true)

	got, payloads := quarantineParquetDisclosures(t, &w)
	want := []struct {
		fam    string
		rcept  string
		unread []string
	}{
		{string(event.FamilyMezzanine), "20241216000002", []string{"conversion_price"}},
		{string(event.FamilyBuyback), "20241216000004", []string{"amount", "shares"}},
		{string(event.FamilyRights), "20241216000005", []string{"issue_price", "method", "new_shares"}},
		{string(event.FamilyContract), "20241216000006", []string{"contract_amount"}},
	}
	if len(got) != len(want) {
		t.Fatalf("quarantined %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Family != want[i].fam || got[i].RceptNo != want[i].rcept || !slices.Equal(got[i].UnreadFields, want[i].unread) {
			t.Fatalf("quarantined[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	doc, ok := payloads["20241216000362"].(buyback.Doc)
	if !ok || doc.Shares != 0 || doc.AmountKRW != 0 || doc.OtherShares != 829_012 {
		t.Fatalf("a stated dash is a true zero and must stay readable, got %+v", doc)
	}
}

func TestBlankCommonCellIsQuarantinedInsteadOfBought(t *testing.T) {
	t.Parallel()
	const blankCommon = "1. 취득예정주식(주) | 보통주식\n기타주식 | 829,012\n2. 취득예정금액(원) | 보통주식\n기타주식 | 6,263,580,280\n"
	dates := wp9Sessions(timeline.MakeDate(2024, time.March, 4), 10)
	for layout, plain := range map[string]string{"rows": blankCommon, "one_cell_per_line": strings.ReplaceAll(blankCommon, " | ", "\n")} {
		var w wp9Facts
		addParsedDisclosure(t, &w, dates[0], "005930", "20240304000362", "", quarantineAcquireName, plain)
		w.flatBars(dates, "005930", spec.MarketEquity, 15_000)
		got, _ := quarantineParquetDisclosures(t, &w)
		if len(got) != 1 || !slices.Equal(got[0].UnreadFields, []string{"amount", "shares"}) {
			t.Fatalf("%s: quarantined %+v, want blank common cells", layout, got)
		}
		_, capRes, err := wp9RunWithTelemetry(t, &w, &buybackCliffStrat{holdDays: 3}, spec.LiquidityVolumeCap, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if buys := wp9FillDates(capRes, "005930", spec.SideBuy); len(buys) != 0 {
			t.Fatalf("%s: a preferred purchase bought the common stock on %v", layout, buys)
		}
	}
}

func TestStreamQuarantinesUnreadSizesAndPrices(t *testing.T) {
	t.Parallel()
	const offering = "1. 신주의 종류와 수 | 보통주식 (주) | 30,120,482\n기타주식 (주) | -\n5. 증자방식 | 주주배정후 실권주 일반공모\n6. 신주 발행가액 | 확정발행가 | 보통주식 (원) | -\n기타주식 (원) | -\n예정발행가 | 보통주식 (원) | 6,640 | 확정예정일 | 2025년 02월 21일\n기타주식 (원) | - | 확정예정일 | -\n8. 신주배정기준일 | 2025년 01월 15일\n"
	d := timeline.MakeDate(2024, time.December, 24)
	replaced := func(text string, pairs ...string) string { return strings.NewReplacer(pairs...).Replace(text) }
	cases := []struct {
		name, reportName, plain string
		want                    []string
	}{
		{"offering_complete", "주요사항보고서(유상증자결정)", offering, nil},
		{"offering_values_in_an_attachment", "주요사항보고서(유상증자결정)", replaced(offering, "30,120,482", "별첨 참조", "6,640", "별첨 참조"), []string{"issue_price", "new_shares"}},
		{"offering_labels_renamed", "주요사항보고서(유상증자결정)", replaced(offering, "신주의 종류와 수", "발행할 신주", "예정발행가", "예상발행가"), []string{"issue_price", "new_shares"}},
		{"offering_price_undecided", "주요사항보고서(유상증자결정)", replaced(offering, "6,640", "-"), nil},
		{"purchase_shares_in_an_attachment", quarantineAcquireName, replaced(quarantineAcquireText, "100,000", "별첨 참조", "1,500,000,000", "-"), []string{"shares"}},
		{"purchase_amount_in_an_attachment", quarantineAcquireName, replaced(quarantineAcquireText, "100,000", "-", "1,500,000,000", "별첨 참조"), []string{"amount"}},
		{"purchase_sized_by_shares_only", quarantineAcquireName, replaced(quarantineAcquireText, "1,500,000,000", "별첨 참조"), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var w wp9Facts
			w.bar(d, "005930", spec.MarketEquity, 15_000, 15_000, 15_000, true)
			addParsedDisclosure(t, &w, d, "005930", "20241224000481", "", tc.reportName, tc.plain)
			got, _ := quarantineParquetDisclosures(t, &w)
			if len(tc.want) == 0 && len(got) != 0 {
				t.Fatalf("quarantined %+v, want readable", got)
			}
			if len(tc.want) > 0 && (len(got) != 1 || !slices.Equal(got[0].UnreadFields, tc.want)) {
				t.Fatalf("quarantined %+v, want unread %v", got, tc.want)
			}
		})
	}
}

func TestQuarantinedAmendmentStillRetiresItsOriginal(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.March, 4), 10)
	filed := dates[0]
	type entrySpec struct {
		rcept, sup, report, plain string
	}
	orig := entrySpec{"20240304000001", "", quarantineAcquireName, quarantineAcquireText}
	cases := []struct {
		name     string
		filings  []entrySpec
		wantBuys int
	}{
		{"original_only", []entrySpec{orig}, 1},
		{"readable_amendment", []entrySpec{orig, {"20240304000002", "20240304000001", "[기재정정]" + quarantineAcquireName, quarantineAcquireText}}, 1},
		{"unreadable_amendment", []entrySpec{orig, {"20240304000002", "20240304000001", "[기재정정]" + quarantineAcquireName, "본문 별첨 참조"}}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var w wp9Facts
			for _, e := range tc.filings {
				addParsedDisclosure(t, &w, filed, "005930", e.rcept, e.sup, e.report, e.plain)
			}
			w.flatBars(dates, "005930", spec.MarketEquity, 15_000)
			_, capRes, err := wp9RunWithTelemetry(t, &w, &buybackCliffStrat{holdDays: 3}, spec.LiquidityVolumeCap, 1000)
			if err != nil {
				t.Fatal(err)
			}
			if buys := wp9FillDates(capRes, "005930", spec.SideBuy); len(buys) != tc.wantBuys {
				t.Fatalf("buys = %v, want %d", buys, tc.wantBuys)
			}
		})
	}
}

func TestCollectWritesAndReportsQuarantinedFilings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mfOut := filepath.Join(dir, "manifest.json")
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
		opt:           collectOptions{outDir: dir, manifestOut: mfOut, split: "dev", interval: "1d", assetClass: string(spec.AssetKRXEquity), allowMissingDelisted: true},
		logger:        slog.New(slog.NewTextHandler(&logs, nil)),
		endDate:       timeline.MakeDate(2024, time.March, 6),
		linkedDocs:    linked,
		resolvedBoard: map[string]spec.Board{"005930": spec.BoardKOSPI},
	}
	if err := cs.writeCollectStream(context.Background()); err != nil {
		t.Fatalf("an unreadable filing must not block the dataset: %v", err)
	}
	if out := logs.String(); !strings.Contains(out, "quarantined") || !strings.Contains(out, "count=1") || !strings.Contains(out, "20240305000002") {
		t.Fatalf("collect log does not report the quarantined filing:\n%s", out)
	}
	fac := parquet.NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()
	meta, err := fac.InspectManifest(mfOut)
	if err != nil || len(meta.QuarantinedDisclosures) != 1 || meta.QuarantinedDisclosures[0].RceptNo != "20240305000002" {
		t.Fatalf("manifest quarantined mismatch: %+v err=%v", meta.QuarantinedDisclosures, err)
	}
	var _ runtime.Strategy = &buybackCliffStrat{}
}

package parquet

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func testMonthTS(month int, day, sec int, seq uint64) timeline.Timestamps {
	t := time.Date(2025, time.Month(month), day, 0, 0, sec, 0, time.UTC)
	us := t.UnixMicro()
	return timeline.Timestamps{SourceEvent: us - 10, SourceAvailable: us, LocalReceived: us + 5, IngestSeq: seq}
}

func mustInt128(s string) fixed.Int128 {
	v, err := fixed.ParseInt128(s)
	if err != nil {
		panic(err)
	}
	return v
}

func mustInt64(n int64) fixed.Int128 {
	v, err := fixed.Int128FromInt(n)
	if err != nil {
		panic(err)
	}
	return v
}

func mustDate(s string) timeline.Date {
	d, err := timeline.ParseDate(s)
	if err != nil {
		panic(err)
	}
	return d
}

func buildAll13KindFacts(t *testing.T) (spec.MutableInterner, []timeline.Fact) {
	t.Helper()
	interner := spec.NewMutableInternerFrom(nil)
	krx := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	btc := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	fx := spec.InstrumentID{VenueID: spec.VenueIDFX, MarketType: spec.MarketFX, NativeSymbol: "USD/KRW"}
	reg := spec.InstrumentID{VenueID: spec.VenueIDRegime, MarketType: spec.MarketRegime, NativeSymbol: "VIX"}
	kKRX := interner.Intern(krx, spec.BoardKOSPI)
	kBTC := interner.Intern(btc, spec.BoardPERP)
	kFX := interner.Intern(fx, spec.BoardFX)
	kReg := interner.Intern(reg, spec.BoardUS)

	ts1 := testMonthTS(1, 2, 1, 1)
	ts2 := testMonthTS(2, 3, 2, 2)
	parentNew := mustInt128("10.0")
	ca := timeline.CorpActionPayload{
		Kind:                    timeline.CorpActionSpinoff,
		EntitlementInstrumentID: krx.String(),
		CashPerShare:            mustInt128("500"),
		Num:                     1,
		Den:                     10,
		TaxBps:                  fixed.MustBps(1540),
		Override: &timeline.CorpActionAllocationOverride{
			ParentNewShares:      &parentNew,
			NewShares:            mustInt128("1.0"),
			CILCash:              mustInt128("100"),
			CILCostBasis:         mustInt128("90"),
			WithholdingTax:       mustInt128("15"),
			GrossCashOverride:    mustInt128("510"),
			ParentCostBasisDelta: mustInt128("-1000"),
			CostBasisDelta:       mustInt128("1000"),
		},
	}

	bar := timeline.NewBarFact(ts1, kKRX, timeline.BarPayload{
		Open: mustInt128("70000"), High: mustInt128("71000"), Low: mustInt128("69500"),
		Close: mustInt128("70500"), Volume: mustInt128("123456"), PrevClose: mustInt128("69800"),
	})
	bar.Flags = timeline.FactFlagBarVerifiedRaw

	facts := []timeline.Fact{
		timeline.NewUniverseStatusFact(ts1, kKRX, timeline.UniverseListed),
		timeline.NewCorpActionFact(ts1, kKRX, ca),
		timeline.NewFXRateFact(ts1, kFX, mustInt128("1350.5")),
		timeline.NewMarkIndexFact(ts1, kBTC, timeline.MarkIndexPayload{
			Mark: mustInt128("95000"), Index: mustInt128("94990"), UnderlyingRefClose: mustInt128("94950"),
		}),
		timeline.NewFundingRateFact(ts1, kBTC, mustInt128("0.0001"), mustInt128("1.25")),
		bar,
		timeline.NewQuoteL1Fact(ts1, kKRX, timeline.QuoteL1Payload{
			BidPrice: mustInt128("70400"), BidQty: mustInt128("10"), AskPrice: mustInt128("70500"), AskQty: mustInt128("20"),
		}),
		timeline.NewTradeTickFact(ts1, kBTC, timeline.TradeTickPayload{
			Price: mustInt128("95010"), Qty: mustInt128("0.25"), AggressorSide: 1, Sequence: 42,
		}),
		timeline.NewBookL2SnapshotFact(ts1, kBTC, 100, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustInt128("95000"), Qty: mustInt128("2.5")}},
			Asks: []timeline.BookLevel{{Price: mustInt128("95005"), Qty: mustInt128("3.5")}},
		}),
		timeline.NewBookL2DeltaFact(ts2, kBTC, 101, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: mustInt128("95001"), Qty: mustInt128("1.5")}},
			Asks: []timeline.BookLevel{{Price: mustInt128("95004"), Qty: mustInt128("0")}},
		}),
		timeline.NewSeriesFact(ts2, kReg, timeline.SeriesPayload{
			Date: mustDate("2025-02-03"), Series: "VIX_CLOSE", Unit: timeline.UnitINDEX, Value: mustInt128("18.42"), RevisionID: "r1", AvailableTs: ts2.SourceAvailable,
		}),
		timeline.NewDisclosureFact(ts2, kKRX, timeline.DisclosureMeta{RceptNo: "202502030001", Supersedes: "202501010001", SubKind: 3}, []byte(`{"amt":"1000"}`)),
		timeline.NewHorizonWatermarkFact(ts2, 1234, true),
	}
	return interner, facts
}

func collectAll(t *testing.T, it forward.FactIterator) []timeline.Fact {
	t.Helper()
	var out []timeline.Fact
	for f, ok := it.Next(); ok; f, ok = it.Next() {
		out = append(out, f)
	}
	if err := it.Err(); err != nil {
		t.Fatalf("iterator err: %v", err)
	}
	if err := it.Close(); err != nil {
		t.Fatalf("iterator close: %v", err)
	}
	return out
}

func assertFactsEqual(t *testing.T, got, want timeline.Fact) {
	t.Helper()
	if got.TS != want.TS || got.Kind != want.Kind || got.InstrumentKey != want.InstrumentKey || got.Flags != want.Flags || got.Slots != want.Slots {
		t.Fatalf("core mismatch:\n got=%+v\nwant=%+v", got, want)
	}
	switch want.Kind {
	case timeline.FactSeries:
		gs, _ := got.SeriesMeta()
		ws, _ := want.SeriesMeta()
		if gs.Series != ws.Series || gs.Unit != ws.Unit || gs.RevisionID != ws.RevisionID {
			t.Fatalf("series mismatch: got=%+v want=%+v", gs, ws)
		}
	case timeline.FactBookL2Snapshot, timeline.FactBookL2Delta:
		gb, _ := got.BookL2()
		wb, _ := want.BookL2()
		if got.BookSequence() != want.BookSequence() || !slices.Equal(gb.Bids, wb.Bids) || !slices.Equal(gb.Asks, wb.Asks) {
			t.Fatalf("book mismatch: got=(%d,%+v) want=(%d,%+v)", got.BookSequence(), gb, want.BookSequence(), wb)
		}
	case timeline.FactDisclosure:
		gm, _ := got.DisclosureMeta()
		wm, _ := want.DisclosureMeta()
		gj, _ := got.DisclosureJSON()
		wj, _ := want.DisclosureJSON()
		if gm != wm || !bytes.Equal(gj, wj) {
			t.Fatalf("disclosure mismatch: got=(%+v,%s) want=(%+v,%s)", gm, gj, wm, wj)
		}
	case timeline.FactCorpAction:
		gc, _ := got.CorpActionData()
		wc, _ := want.CorpActionData()
		if gc.Kind != wc.Kind || gc.EntitlementInstrumentID != wc.EntitlementInstrumentID || gc.CashPerShare != wc.CashPerShare ||
			gc.Num != wc.Num || gc.Den != wc.Den || gc.TaxBps != wc.TaxBps || (gc.Override == nil) != (wc.Override == nil) {
			t.Fatalf("corp action mismatch: got=%+v want=%+v", gc, wc)
		}
		if gc.Override != nil {
			gOv, wOv := *gc.Override, *wc.Override
			if (gOv.ParentNewShares == nil) != (wOv.ParentNewShares == nil) || (gOv.ParentNewShares != nil && *gOv.ParentNewShares != *wOv.ParentNewShares) {
				t.Fatalf("corp action override parent shares mismatch: got=%+v want=%+v", gOv.ParentNewShares, wOv.ParentNewShares)
			}
			gOv.ParentNewShares, wOv.ParentNewShares = nil, nil
			if gOv != wOv {
				t.Fatalf("corp action override mismatch: got=%+v want=%+v", gOv, wOv)
			}
		}
	}
}

func TestParquetAll13KindsRoundTripAndJSONLExport(t *testing.T) {
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "manifest.json")
	interner, wantFacts := buildAll13KindFacts(t)

	memFac := forward.NewMemoryFactIteratorFactory(wantFacts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", Interner: interner,
	})
	src, _, err := memFac.Open("", forward.RangeFilter{})
	if err != nil {
		t.Fatalf("memory open: %v", err)
	}
	meta := WriteMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", Interner: interner,
		QuarantinedDisclosures: []forward.QuarantinedDisclosureMeta{{RceptNo: "202501010099", Family: "unknown", UnreadFields: []string{"x"}}},
	}
	writtenMeta, err := WriteDatasetStream(dir, manifestPath, meta, src)
	if err != nil {
		t.Fatalf("WriteDatasetStream: %v", err)
	}
	if len(writtenMeta.PresentKinds) != 13 || len(writtenMeta.TradableInstrumentKeys) != 2 || len(writtenMeta.SeriesIDs) != 1 || len(writtenMeta.DisclosureRceptNos) != 2 {
		t.Fatalf("unexpected written meta: %+v", writtenMeta)
	}
	if k, ok := writtenMeta.Interner.KeyFor(spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}); !ok || k == 0 {
		t.Fatalf("KeyFor failed: ok=%v k=%d", ok, k)
	}

	fac := NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()
	it, openMeta, err := fac.Open(manifestPath, forward.RangeFilter{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if openMeta.ManifestSHA256 != writtenMeta.ManifestSHA256 {
		t.Fatalf("sha mismatch: %s vs %s", openMeta.ManifestSHA256, writtenMeta.ManifestSHA256)
	}
	gotFacts := collectAll(t, it)
	if len(gotFacts) != len(wantFacts) {
		t.Fatalf("got %d facts, want %d", len(gotFacts), len(wantFacts))
	}
	for i := range wantFacts {
		assertFactsEqual(t, gotFacts[i], wantFacts[i])
	}

	filteredIt, _, err := fac.Open(manifestPath, forward.RangeFilter{
		MinAvailUs: wantFacts[9].TS.SourceAvailable,
		MaxAvailUs: wantFacts[12].TS.SourceAvailable,
		Kinds:      []timeline.FactKind{timeline.FactSeries, timeline.FactHorizonWatermark},
	})
	if err != nil {
		t.Fatalf("filtered Open: %v", err)
	}
	filtered := collectAll(t, filteredIt)
	if len(filtered) != 2 || filtered[0].Kind != timeline.FactSeries || filtered[1].Kind != timeline.FactHorizonWatermark {
		t.Fatalf("unexpected filtered facts: %+v", filtered)
	}

	jsonlPath := filepath.Join(dir, "export", "facts.jsonl")
	if err := ExportJSONLFile(manifestPath, jsonlPath, forward.RangeFilter{}); err != nil {
		t.Fatalf("ExportJSONLFile: %v", err)
	}
	rawJSONL, err := os.ReadFile(jsonlPath)
	if err != nil {
		t.Fatalf("read jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawJSONL)), "\n")
	if len(lines) != len(wantFacts) {
		t.Fatalf("jsonl lines %d, want %d", len(lines), len(wantFacts))
	}
	var rec jsonlFactRecord
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("unmarshal jsonl line: %v", err)
	}
	if rec.Kind == "" {
		t.Fatalf("empty kind in jsonl record")
	}
}

func TestParquetMultiRowGroupAndConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "manifest.json")
	interner := spec.NewMutableInternerFrom(nil)
	k1 := interner.Intern(spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}, spec.BoardKOSPI)

	const total = 17_000
	bw, err := NewBucketWriter(dir, manifestPath, WriteMeta{Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1m", Interner: interner}, false)
	if err != nil {
		t.Fatalf("NewBucketWriter: %v", err)
	}
	baseUs := testMonthTS(3, 1, 0, 1).SourceAvailable
	for i := range total {
		ts := timeline.Timestamps{SourceEvent: baseUs + int64(i)*1000, SourceAvailable: baseUs + int64(i)*1000, LocalReceived: baseUs + int64(i)*1000, IngestSeq: uint64(i + 1)}
		if err := bw.Add(timeline.NewBarFact(ts, k1, timeline.BarPayload{
			Open: mustInt64(100), High: mustInt64(101), Low: mustInt64(99), Close: mustInt64(int64(i + 1)), Volume: mustInt64(10),
		})); err != nil {
			t.Fatalf("Add(%d): %v", i, err)
		}
	}
	if _, err := bw.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	_ = bw.Close()

	pf, err := os.Open(filepath.Join(dir, "partitions", "bar", "2025-03.parquet"))
	if err != nil {
		t.Fatalf("open parquet: %v", err)
	}
	st, _ := pf.Stat()
	_ = pf.Close()
	if st.Size() == 0 {
		t.Fatal("empty parquet file")
	}

	fac := NewFactIteratorFactory().(*parquetFactory)
	fac.fdCap = 1
	defer func() { _ = fac.Close() }()

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			it, _, err := fac.Open(manifestPath, forward.RangeFilter{InstrumentKeys: []uint32{k1}})
			if err != nil {
				t.Errorf("goroutine %d open: %v", id, err)
				return
			}
			got := collectAll(t, it)
			if len(got) != total {
				t.Errorf("goroutine %d got %d rows, want %d", id, len(got), total)
			}
		}(g)
	}
	wg.Wait()
}

func TestParquetSpillAppendMergeAndMonthlyLazyOpen(t *testing.T) {
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "manifest.json")
	in1 := spec.NewMutableInternerFrom(nil)
	s1 := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	k1 := in1.Intern(s1, spec.BoardKOSPI)

	bw, err := NewBucketWriter(dir, manifestPath, WriteMeta{Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", Interner: in1}, false)
	if err != nil {
		t.Fatalf("NewBucketWriter: %v", err)
	}
	bw.maxInMem = 25
	for m := 1; m <= 14; m++ {
		mo := (m-1)%12 + 1
		yr := 2024 + (m-1)/12
		t0 := time.Date(yr, time.Month(mo), 2, 0, 0, 0, 0, time.UTC)
		for i := range 6 {
			us := t0.Add(time.Duration(i) * time.Minute).UnixMicro()
			ts := timeline.Timestamps{SourceEvent: us, SourceAvailable: us, LocalReceived: us, IngestSeq: uint64(m*10 + i)}
			if err := bw.Add(timeline.NewBarFact(ts, k1, timeline.BarPayload{Close: mustInt64(int64(m*10 + i))})); err != nil {
				t.Fatalf("Add: %v", err)
			}
		}
	}
	if bw.spillDir == "" {
		t.Fatal("expected spillDir to be created when maxInMem=25")
	}
	if _, err := bw.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := bw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".spill-*"))
	if len(matches) != 0 {
		t.Fatalf("spill dirs leaked: %v", matches)
	}

	in2 := spec.NewMutableInternerFrom(nil)
	s2 := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "000660"}
	k2 := in2.Intern(s2, spec.BoardKOSPI)
	incoming := []timeline.Fact{
		timeline.NewBarFact(timeline.Timestamps{
			SourceEvent:     time.Date(2024, 1, 2, 0, 10, 0, 0, time.UTC).UnixMicro(),
			SourceAvailable: time.Date(2024, 1, 2, 0, 10, 0, 0, time.UTC).UnixMicro(),
			IngestSeq:       999,
		}, k2, timeline.BarPayload{Close: mustInt64(200)}),
	}
	appFac := forward.NewMemoryFactIteratorFactory(incoming, forward.ManifestMeta{Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", Interner: in2})
	appIt, _, _ := appFac.Open("", forward.RangeFilter{})
	mergedMeta, err := AppendAndMergeStream(dir, manifestPath, WriteMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", Interner: in2,
		QuarantinedDisclosures: []forward.QuarantinedDisclosureMeta{{RceptNo: "R1", Family: "F1", UnreadFields: []string{"b", "a"}}},
	}, appIt)
	if err != nil {
		t.Fatalf("AppendAndMergeStream: %v", err)
	}
	newK1, ok1 := mergedMeta.Interner.KeyFor(s1)
	newK2, ok2 := mergedMeta.Interner.KeyFor(s2)
	if !ok1 || !ok2 || newK1 != k1 || newK2 == newK1 {
		t.Fatalf("unexpected interner keys: newK1=%d newK2=%d", newK1, newK2)
	}

	fac := NewFactIteratorFactory().(*parquetFactory)
	defer func() { _ = fac.Close() }()
	it, _, err := fac.Open(manifestPath, forward.RangeFilter{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ki := it.(*kwayIterator)
	if len(ki.readers) > 13 {
		t.Fatalf("opened %d readers eagerly across 14 months, expected <= 13", len(ki.readers))
	}
	all := collectAll(t, it)
	if len(all) != 14*6+1 {
		t.Fatalf("got %d facts, want %d", len(all), 14*6+1)
	}
}

func TestParquetHoldoutTamperSymlinkAndValidationErrors(t *testing.T) {
	dir := t.TempDir()
	manifestPath := filepath.Join(dir, "manifest.json")
	interner := spec.NewMutableInternerFrom(nil)
	k1 := interner.Intern(spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}, spec.BoardKOSPI)
	ts := testMonthTS(5, 10, 1, 1)
	f1 := timeline.NewBarFact(ts, k1, timeline.BarPayload{Close: mustInt64(100)})

	srcFac := forward.NewMemoryFactIteratorFactory([]timeline.Fact{f1}, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", Interner: interner,
	})
	src, _, err := srcFac.Open("", forward.RangeFilter{})
	if err != nil {
		t.Fatalf("src open: %v", err)
	}
	meta := WriteMeta{Split: "holdout", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", HoldoutStart: "2025-01-01", HoldoutEnd: "2025-12-31", Interner: interner}
	mMeta, err := WriteDatasetStream(dir, manifestPath, meta, src)
	if err != nil {
		t.Fatalf("WriteDatasetStream holdout: %v", err)
	}

	fac := NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()

	if _, _, err := fac.Open(manifestPath, forward.RangeFilter{}); err == nil {
		t.Fatal("expected Open to reject holdout manifest")
	}
	if err := ExportJSONLFile(manifestPath, filepath.Join(dir, "out.jsonl"), forward.RangeFilter{}); err == nil {
		t.Fatal("expected ExportJSONLFile to reject holdout manifest")
	}

	tok, err := forward.NewHoldoutUnlockToken(strings.Repeat("a", 64), "H1", spec.AssetKRXEquity, mMeta.ManifestSHA256)
	if err != nil {
		t.Fatalf("NewHoldoutUnlockToken: %v", err)
	}
	it, _, err := fac.OpenHoldout(tok, manifestPath, forward.RangeFilter{})
	if err != nil {
		t.Fatalf("OpenHoldout: %v", err)
	}
	_ = collectAll(t, it)
	if _, _, err := fac.OpenHoldout(tok, manifestPath, forward.RangeFilter{}); !errors.Is(err, forward.ErrHoldoutTokenConsumed) {
		t.Fatalf("expected ErrHoldoutTokenConsumed, got %v", err)
	}

	dupFac := forward.NewMemoryFactIteratorFactory([]timeline.Fact{f1}, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", Interner: interner,
	})
	dupIt, _, _ := dupFac.Open("", forward.RangeFilter{})
	if _, err := AppendAndMergeStream(dir, manifestPath, meta, dupIt); !errors.Is(err, ErrDuplicateFact) {
		t.Fatalf("expected ErrDuplicateFact, got %v", err)
	}

	badMetaIt, _, _ := dupFac.Open("", forward.RangeFilter{})
	if _, err := AppendAndMergeStream(dir, manifestPath, WriteMeta{Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d", Interner: interner}, badMetaIt); !errors.Is(err, ErrManifestMetaMismatch) {
		t.Fatalf("expected ErrManifestMetaMismatch, got %v", err)
	}

	partFile := filepath.Join(dir, "partitions", "bar", "2025-05.parquet")
	partBytes, err := os.ReadFile(partFile)
	if err != nil {
		t.Fatalf("read part: %v", err)
	}
	partBytes[0] ^= 0xff
	if err := os.WriteFile(partFile, partBytes, 0o600); err != nil {
		t.Fatalf("tamper part: %v", err)
	}
	if _, err := fac.InspectManifest(manifestPath); err != nil {
		t.Fatalf("InspectManifest should not open parquet files, got %v", err)
	}
	tok2, _ := forward.NewHoldoutUnlockToken(strings.Repeat("b", 64), "H2", spec.AssetKRXEquity, mMeta.ManifestSHA256)
	it2, _, err := fac.OpenHoldout(tok2, manifestPath, forward.RangeFilter{})
	if err == nil {
		_, ok := it2.Next()
		if ok || !errors.Is(it2.Err(), forward.ErrHashMismatch) {
			t.Fatalf("expected ErrHashMismatch on tampered parquet, ok=%v err=%v", ok, it2.Err())
		}
		_ = it2.Close()
	}

	linkManifest := filepath.Join(dir, "link-manifest.json")
	if err := os.Symlink(manifestPath, linkManifest); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := fac.InspectManifest(linkManifest); err == nil {
		t.Fatal("expected symlink manifest to be rejected")
	}

	var doc manifestDoc
	rawM, _ := os.ReadFile(manifestPath)
	_ = json.Unmarshal(rawM, &doc)
	doc.Partitions[0].Path = "../escape.parquet"
	badRaw, _ := json.Marshal(doc)
	badMPath := filepath.Join(dir, "bad-manifest.json")
	_ = os.WriteFile(badMPath, badRaw, 0o600)
	if _, err := fac.InspectManifest(badMPath); err == nil {
		t.Fatal("expected traversal partition path to be rejected")
	}
}

func TestParquetInputRejections(t *testing.T) {
	dir := t.TempDir()
	interner := spec.NewMutableInternerFrom(nil)
	k1 := interner.Intern(spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}, spec.BoardPERP)
	ts := testMonthTS(6, 1, 1, 1)

	levels := make([]timeline.BookLevel, 21)
	for i := range levels {
		levels[i] = timeline.BookLevel{Price: mustInt64(int64(i + 1)), Qty: mustInt64(1)}
	}
	badBook := timeline.NewBookL2SnapshotFact(ts, k1, 1, timeline.BookL2Payload{Bids: levels})
	memFac := forward.NewMemoryFactIteratorFactory([]timeline.Fact{badBook}, forward.ManifestMeta{Split: "dev", AssetClass: spec.AssetCryptoSpotPerp, BarInterval: "1m", Interner: interner})
	it, _, _ := memFac.Open("", forward.RangeFilter{})
	if _, err := WriteDatasetStream(dir, filepath.Join(dir, "m.json"), WriteMeta{Split: "dev", AssetClass: spec.AssetCryptoSpotPerp, BarInterval: "1m", Interner: interner}, it); err == nil {
		t.Fatal("expected >20 book levels to be rejected")
	}

	badKind := timeline.NewControlFact(ts, timeline.FactOrderDispatched, k1, timeline.ControlMeta{ClientOrderID: "c1"})
	bw, err := NewBucketWriter(dir, filepath.Join(dir, "m2.json"), WriteMeta{Split: "dev", AssetClass: spec.AssetCryptoSpotPerp, BarInterval: "1m", Interner: interner}, false)
	if err != nil {
		t.Fatalf("NewBucketWriter: %v", err)
	}
	defer func() { _ = bw.Close() }()
	if err := bw.Add(badKind); err == nil {
		t.Fatal("expected non-market FactKind to be rejected")
	}
}

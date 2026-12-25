package parquet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestDriftHardeningManifestSnakeCaseAndKRXSeriesDateRoundtrip(t *testing.T) {
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		t.Fatal(err)
	}
	wantDate, err := timeline.ParseDate("2024-01-02")
	if err != nil {
		t.Fatal(err)
	}
	evUs := cal.DayStartMicros(wantDate)
	availUs := cal.SessionCloseMicros(wantDate)
	val, err := fixed.ParseInt128("18.5")
	if err != nil {
		t.Fatal(err)
	}
	interner := spec.NewMutableInternerFrom(nil)
	regID := spec.InstrumentID{VenueID: spec.VenueIDRegime, MarketType: spec.MarketRegime, NativeSymbol: "VKOSPI"}
	key := interner.Intern(regID, spec.BoardKOSPI)
	ts := timeline.Timestamps{SourceEvent: evUs, SourceAvailable: availUs, LocalReceived: availUs, IngestSeq: 1}
	fact := timeline.NewSeriesFact(ts, key, timeline.SeriesPayload{
		Date: wantDate, Series: "VKOSPI_INDEX", Unit: timeline.UnitINDEX, Value: val, AvailableTs: availUs,
	})

	dir := t.TempDir()
	mfPath := filepath.Join(dir, "manifest.json")
	meta := WriteMeta{Split: "dev", BarInterval: "1d", AssetClass: spec.AssetKRXEquity, Interner: interner}
	bw, err := NewBucketWriter(dir, mfPath, meta, false)
	if err != nil {
		t.Fatalf("NewBucketWriter: %v", err)
	}
	if err := bw.Add(fact); err != nil {
		t.Fatalf("bw.Add: %v", err)
	}
	if _, err := bw.Commit(); err != nil {
		t.Fatalf("bw.Commit: %v", err)
	}
	_ = bw.Close()

	raw, err := os.ReadFile(mfPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, wantKey := range []string{`"kind"`, `"month"`, `"path"`, `"sha256"`, `"row_count"`, `"min_avail_us"`, `"max_avail_us"`} {
		if !strings.Contains(text, wantKey) {
			t.Fatalf("manifest.json missing snake_case partition key %s:\n%s", wantKey, text)
		}
	}
	if strings.Contains(text, `"RowCount"`) || strings.Contains(text, `"MinAvailUs"`) {
		t.Fatalf("manifest.json still contains PascalCase partition keys:\n%s", text)
	}

	fac := NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()
	it, _, err := fac.Open(mfPath, forward.RangeFilter{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = it.Close() }()
	got, ok := it.Next()
	if !ok {
		t.Fatal("expected 1 roundtripped FactSeries")
	}
	sm, ok := got.SeriesMeta()
	if !ok || sm.Date != wantDate {
		t.Fatalf("KRX FactSeries roundtrip Date = %s, want %s", sm.Date.ISO(), wantDate.ISO())
	}
}

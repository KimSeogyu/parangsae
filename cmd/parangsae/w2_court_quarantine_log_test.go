package main

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestW2CourtReportsQuarantinedFilingsOfBothManifests(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cal, _ := spec.CalendarByName("KRX")
	manifestWithUnreadable := func(name, split, hs, he string, d timeline.Date, rceptNo string) string {
		interner := spec.NewMutableInternerFrom(nil)
		id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
		key := interner.Intern(id, spec.BoardKOSPI)
		px := wp5Price(t, 15_000)
		vol := wp5Qty(t, 50_000)
		barFact := timeline.NewBarFact(timeline.Timestamps{
			SourceEvent: int64(d.KSTMarketOpenMicros()), SourceAvailable: int64(d.KSTMarketCloseMicros()), LocalReceived: int64(d.KSTMarketCloseMicros()), IngestSeq: 1,
		}, key, timeline.BarPayload{Symbol: "005930", Date: d, Open: px, High: px, Low: px, Close: px, PrevClose: px, Volume: vol, Flags: timeline.FactFlagBarVerifiedRaw})
		parsed, err := codec.ParseDisclosure(event.DisclosureInput{
			RceptNo: rceptNo, RceptDt: d.Compact(), StockCode: "005930", CorpName: "삼성전자",
			ReportName: quarantineAcquireName, PlainText: "본문 별첨 참조",
		})
		if err != nil {
			t.Fatal(err)
		}
		discFact, err := codec.ToDisclosureFact(parsed, key, cal, 2)
		if err != nil {
			t.Fatal(err)
		}
		q, _ := parsed.StreamPayload().(event.QuarantinedDisclosure)
		subDir := filepath.Join(dir, name)
		mfOut := filepath.Join(subDir, "manifest.json")
		meta := parquet.WriteMeta{
			Split: split, BarInterval: "1d", AssetClass: spec.AssetKRXEquity, HoldoutStart: hs, HoldoutEnd: he, Interner: interner,
			QuarantinedDisclosures: []forward.QuarantinedDisclosureMeta{{RceptNo: q.RceptNo, Family: string(q.Family), UnreadFields: q.UnreadFields}},
		}
		if _, err := commitParquetDataset(subDir, mfOut, meta, []timeline.Fact{barFact, discFact}); err != nil {
			t.Fatal(err)
		}
		return mfOut
	}
	cf := courtFlags{
		devManifest:     manifestWithUnreadable("dev", "dev", "", "", timeline.MakeDate(2024, time.December, 16), "20241216000004"),
		holdoutManifest: manifestWithUnreadable("hold", "holdout", "2025-01-01", "2025-12-31", timeline.MakeDate(2025, time.January, 2), "20250102000005"),
	}
	fac := parquet.NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()
	var logs bytes.Buffer
	_, _, code := loadManifestInputs(cf, fac, slog.New(slog.NewTextHandler(&logs, nil)))
	if code != 0 {
		t.Fatalf("loadManifestInputs code=%d, want 0", code)
	}
	for _, rceptNo := range []string{"20241216000004", "20250102000005"} {
		if !strings.Contains(logs.String(), rceptNo) {
			t.Fatalf("court must name the unreadable filing %s before judging\n%s", rceptNo, logs.String())
		}
	}
}

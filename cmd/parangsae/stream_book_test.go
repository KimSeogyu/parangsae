package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestDecodeAndWriteBookParquetAndExportJSONL(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := int64(d1.USMarketOpenMicros())
	t1 := t0 + 1_000_000
	t2 := t0 + 2_000_000
	p100, _ := fixed.Int128FromInt(100)
	p101, _ := fixed.Int128FromInt(101)
	q10, _ := fixed.Int128FromInt(10)

	interner := spec.NewMutableInternerFrom(nil)
	id := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "AAPL"}
	key := interner.Intern(id, spec.BoardUS)

	facts := []timeline.Fact{
		timeline.NewTradeTickFact(timeline.Timestamps{SourceEvent: t2, SourceAvailable: t2, LocalReceived: t2, IngestSeq: 3}, key, timeline.TradeTickPayload{
			Price: p100, Qty: q10, AggressorSide: 1, Sequence: 1,
		}),
		timeline.NewQuoteL1Fact(timeline.Timestamps{SourceEvent: t1, SourceAvailable: t1, LocalReceived: t1, IngestSeq: 2}, key, timeline.QuoteL1Payload{
			BidPrice: p100, BidQty: q10, AskPrice: p101, AskQty: q10,
		}),
		timeline.NewBookL2SnapshotFact(timeline.Timestamps{SourceEvent: t0, SourceAvailable: t0, LocalReceived: t0, IngestSeq: 1}, key, 1, timeline.BookL2Payload{
			Bids: []timeline.BookLevel{{Price: p100, Qty: q10}},
			Asks: []timeline.BookLevel{{Price: p101, Qty: q10}},
		}),
	}
	dir := t.TempDir()
	mf := wp5WriteParquetManifest(t, filepath.Join(dir, "ds"), "dev", spec.AssetUSEquity, "1d", "", "", interner, facts)
	loaded, _ := wp5ReadManifestFacts(t, mf)
	if len(loaded) != 3 {
		t.Fatalf("expected 3 facts, got %d", len(loaded))
	}
	if loaded[0].Kind != timeline.FactBookL2Snapshot || loaded[1].Kind != timeline.FactQuoteL1 || loaded[2].Kind != timeline.FactTradeTick {
		t.Fatalf("unexpected fact ordering: %v, %v, %v", loaded[0].Kind, loaded[1].Kind, loaded[2].Kind)
	}
	b2, ok := loaded[0].BookL2()
	if !ok || len(b2.Bids) != 1 || b2.Bids[0].Price != p100 {
		t.Fatalf("expected BookL2 payload, got %+v", b2)
	}

	jsonlOut := filepath.Join(dir, "out.jsonl")
	if rc := run([]string{"export-jsonl", "--manifest=" + mf, "--out=" + jsonlOut}); rc != 0 {
		t.Fatalf("export-jsonl exit=%d, want 0", rc)
	}
	raw, err := os.ReadFile(jsonlOut)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(raw)), "\n"); len(lines) != 3 {
		t.Fatalf("exported %d jsonl lines, want 3", len(lines))
	}
}

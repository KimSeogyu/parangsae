package csv

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func loadMarkets(t *testing.T) *spec.Registry {
	t.Helper()
	reg, err := spec.LoadRegistry(filepath.Join("..", "..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	return reg
}

func TestLoadOHLCVCSVAndAdjustedFlag(t *testing.T) {
	reg := loadMarkets(t)
	interner := spec.NewMutableInternerFrom(nil)

	rawCSV := "\xEF\xBB\xBFdate,open,high,low,close,volume\n" +
		"2024-01-02,100.5,102.0,99.5,101.25,1000\n" +
		"2024-01-03,0,0,0,101.25,0\n"
	facts, iv, err := LoadOHLCVCSV(strings.NewReader(rawCSV), BarLoadRequest{
		Venue: spec.VenueIDUS, Market: spec.MarketEquity, Board: spec.BoardUS,
		DefaultSymbol: "AAPL", Registry: reg, Interner: interner,
	})
	if err != nil {
		t.Fatalf("LoadOHLCVCSV: %v", err)
	}
	if iv != "1d" || len(facts) != 2 {
		t.Fatalf("got iv=%q len=%d", iv, len(facts))
	}
	b0, ok := facts[0].Bar()
	wantClose, _ := fixed.ParseInt128("101.25")
	if !ok || b0.Flags&timeline.FactFlagBarVerifiedRaw == 0 || b0.Close != wantClose {
		t.Fatalf("unexpected raw bar0: %+v", b0)
	}
	b1, ok := facts[1].Bar()
	if !ok || b1.Flags&timeline.FactFlagBarHalted == 0 || b1.PrevClose != wantClose {
		t.Fatalf("unexpected halted bar1: %+v", b1)
	}

	adjCSV := "date,open,high,low,close,volume\n" +
		"2024-01-02,100,102,99,101,1000\n" +
		"2024-01-03,null,null,null,null,null\n"
	adjFacts, _, err := LoadAdjustedOHLCVCSV(strings.NewReader(adjCSV), BarLoadRequest{
		Venue: spec.VenueIDUS, Market: spec.MarketEquity, Board: spec.BoardUS,
		DefaultSymbol: "AAPL", Registry: reg, Interner: interner,
	})
	if err != nil || len(adjFacts) != 1 {
		t.Fatalf("LoadAdjustedOHLCVCSV: len=%d err=%v", len(adjFacts), err)
	}
	if ab, _ := adjFacts[0].Bar(); ab.Flags&timeline.FactFlagBarVerifiedRaw != 0 {
		t.Fatalf("adjusted bar must not set FactFlagBarVerifiedRaw: %+v", ab)
	}
}

func TestLoadOHLCVCSVIntradayKRXNYSEAndErrors(t *testing.T) {
	reg := loadMarkets(t)
	interner := spec.NewMutableInternerFrom(nil)

	intraday := "date,symbol,open,high,low,close,volume,prev_close\n" +
		"2024-05-01 09:00:00,005930,78000,78100,77900,78050,100,77800\n" +
		"2024-05-01 09:05:00,005930,78050,78200,78000,78150,200,\n"
	facts, iv, err := LoadOHLCVCSV(strings.NewReader(intraday), BarLoadRequest{
		Venue: spec.VenueIDKRX, Market: spec.MarketEquity, Board: spec.BoardKOSPI,
		Registry: reg, Interner: interner,
	})
	if err != nil || iv != "5m" || len(facts) != 2 {
		t.Fatalf("intraday 5m failed: iv=%q len=%d err=%v", iv, len(facts), err)
	}
	if facts[0].TS.SourceAvailable-facts[0].TS.SourceEvent != 5*60*1_000_000-1 {
		t.Fatalf("unexpected 5m bar span: %+v", facts[0].TS)
	}

	declared, iv2, err := LoadOHLCVCSV(strings.NewReader(intraday), BarLoadRequest{
		Venue: spec.VenueIDKRX, Market: spec.MarketEquity, Board: spec.BoardKOSPI,
		ExpectedInterval: "5m", Registry: reg, Interner: interner,
	})
	if err != nil || iv2 != "5m" || len(declared) != 2 {
		t.Fatalf("declared 5m failed: iv=%q len=%d err=%v", iv2, len(declared), err)
	}

	nyGap := "date,open,high,low,close,volume\n2024-03-10 02:30:00,100,101,99,100,10\n"
	if _, _, err := LoadOHLCVCSV(strings.NewReader(nyGap), BarLoadRequest{
		Venue: spec.VenueIDUS, Market: spec.MarketEquity, Board: spec.BoardUS,
		DefaultSymbol: "AAPL", ExpectedInterval: "1d", Registry: reg, Interner: interner,
	}); !errors.Is(err, timeline.ErrInvalidTimestamp) {
		t.Fatalf("expected NY DST gap error, got %v", err)
	}

	conflict := "date,open,high,low,close,volume\n2024-01-02,100,101,99,100,10\n2024-01-02,100,101,99,101,10\n"
	if _, _, err := LoadOHLCVCSV(strings.NewReader(conflict), BarLoadRequest{
		Venue: spec.VenueIDUS, Market: spec.MarketEquity, Board: spec.BoardUS,
		DefaultSymbol: "AAPL", Registry: reg, Interner: interner,
	}); !errors.Is(err, ErrInvalidCSV) {
		t.Fatalf("expected conflicting duplicate error, got %v", err)
	}

	if _, err := NormalizeEpochMicros(time.Date(1975, 1, 1, 0, 0, 0, 0, time.UTC).Unix()); !errors.Is(err, timeline.ErrInvalidTimestamp) {
		t.Fatalf("expected implausible epoch error, got %v", err)
	}
	if _, err := ValidateSymbol("bad sym"); !errors.Is(err, ErrInvalidCSV) {
		t.Fatalf("expected invalid symbol error, got %v", err)
	}
}

func TestLoadFXCSVAndUniverseStatusCSV(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)

	fxText := "ts_utc,from_asset,to_asset,rate\n" +
		"2026-01-02T09:00:00Z,USD,KRW,1455.25\n" +
		"1767348000000,USD,KRW,1456.5\n" +
		"1767348000000,USD,KRW,1456.5\n"
	fxFacts, err := LoadFXCSV(strings.NewReader(fxText), interner)
	if err != nil {
		t.Fatalf("LoadFXCSV: %v", err)
	}
	if len(fxFacts) != 2 || fxFacts[0].Kind != timeline.FactFXRate || fxFacts[0].TS.SourceEvent != fxFacts[0].TS.SourceAvailable {
		t.Fatalf("unexpected fx facts: %+v", fxFacts)
	}
	id, ok := interner.InstrumentByKey(fxFacts[0].InstrumentKey)
	if !ok || id.String() != "FX:fx:USD/KRW" {
		t.Fatalf("unexpected fx instrument id: %v ok=%v", id, ok)
	}
	badFX := "ts_utc,from_asset,to_asset,rate\n2026-01-02T09:00:00Z,USD,KRW,1455\n2026-01-02T09:00:00Z,USD,KRW,1456\n"
	if _, err := LoadFXCSV(strings.NewReader(badFX), interner); !errors.Is(err, ErrInvalidCSV) {
		t.Fatalf("expected conflicting fx duplicate error, got %v", err)
	}

	statusText := "ts_utc,venue,market_type,board,native_symbol,status\n" +
		"2026-01-02T00:00:00Z,KRX,equity,KOSPI,005930,listed\n" +
		"1767344400000000,KRX,equity,KOSPI,005930,halted\n" +
		"2026-01-03T00:00:00Z,KRX,equity,KOSPI,005930,delisted\n"
	stFacts, err := LoadUniverseStatusCSV(strings.NewReader(statusText), interner)
	if err != nil {
		t.Fatalf("LoadUniverseStatusCSV: %v", err)
	}
	if len(stFacts) != 3 {
		t.Fatalf("expected 3 status facts, got %d", len(stFacts))
	}
	if st, _ := stFacts[0].UniverseStatus(); st != timeline.UniverseListed {
		t.Fatalf("expected UniverseListed, got %d", st)
	}
	if st, _ := stFacts[1].UniverseStatus(); st != timeline.UniverseHalted {
		t.Fatalf("expected UniverseHalted, got %d", st)
	}
	if st, _ := stFacts[2].UniverseStatus(); st != timeline.UniverseDelisted {
		t.Fatalf("expected UniverseDelisted, got %d", st)
	}

	badStatus := "ts_utc,venue,market_type,board,native_symbol,status\n2026-01-02T00:00:00Z,KRX,equity,KOSPI,005930,unknown\n"
	if _, err := LoadUniverseStatusCSV(strings.NewReader(badStatus), interner); !errors.Is(err, ErrInvalidCSV) {
		t.Fatalf("expected invalid status error, got %v", err)
	}
}

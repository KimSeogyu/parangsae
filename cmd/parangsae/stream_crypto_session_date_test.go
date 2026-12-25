package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/ingest/binancevision"
	ingestcsv "github.com/KimSeogyu/parangsae/internal/ingest/csv"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestCryptoBookTimestampsMatchUTCTradingDates(t *testing.T) {
	t.Parallel()
	cal, err := spec.CalendarByName("24x7")
	if err != nil {
		t.Fatal(err)
	}
	interner := spec.NewMutableInternerFrom(nil)
	for _, hour := range []int{0, 10, 15, 16, 23} {
		at := time.Date(2023, time.January, 2, hour, 59, 59, 0, time.UTC)
		t.Run(fmt.Sprintf("%02dh", hour), func(t *testing.T) {
			body := fmt.Sprintf("calc_time,funding_interval_hours,last_funding_rate\n%d,8,0.0001\n", at.UnixMilli())
			facts, err := binancevision.LoadFunding(strings.NewReader(body), binancevision.FundingRequest{
				Board: spec.BoardPERP, Symbol: "BTCUSDT", Interner: interner,
			})
			if err != nil || len(facts) != 1 {
				t.Fatalf("LoadFunding failed: %v", err)
			}
			if got := cal.TradingDateAt(facts[0].TS.SourceAvailable).ISO(); got != "2023-01-02" {
				t.Fatalf("UTC date mismatch: got %s, want 2023-01-02", got)
			}
		})
	}
}

func TestCryptoDailyBarsBecomeAvailableAtUTCDayEnd(t *testing.T) {
	t.Parallel()
	reg, err := loadCLIRegistry("spec/markets", false)
	if err != nil {
		t.Fatal(err)
	}
	interner := spec.NewMutableInternerFrom(nil)
	csvBody := "date,open,high,low,close,volume\n2023-01-02,16500,16600,16400,16550,1000\n"
	facts, iv, err := ingestcsv.LoadOHLCVCSV(strings.NewReader(csvBody), ingestcsv.BarLoadRequest{
		Venue: spec.VenueIDBinance, Market: spec.MarketSpot, Board: spec.BoardSPOT,
		DefaultSymbol: "BTCUSDT", ExpectedInterval: "1d", Registry: reg, Interner: interner,
	})
	if err != nil || len(facts) != 1 || iv != "1d" {
		t.Fatalf("LoadOHLCVCSV failed: len=%d iv=%q err=%v", len(facts), iv, err)
	}
	cal, err := spec.CalendarByName("24x7")
	if err != nil {
		t.Fatal(err)
	}
	day := timeline.MakeDate(2023, time.January, 2)
	wantClose := cal.SessionCloseMicros(day)
	if facts[0].TS.SourceAvailable != wantClose {
		t.Fatalf("daily crypto bar available=%d, want %d", facts[0].TS.SourceAvailable, wantClose)
	}
	if got := cal.TradingDateAt(facts[0].TS.SourceAvailable - 1); got != day {
		t.Fatalf("trading date=%s, want 2023-01-02", got.ISO())
	}
}

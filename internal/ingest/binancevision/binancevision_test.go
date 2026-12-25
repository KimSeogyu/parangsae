package binancevision

import (
	"errors"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestLoadKlines13And16DigitAndFlags(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)
	klineMS := "open_time,open,high,low,close,volume,close_time,quote_volume,count,taker_buy_volume,taker_buy_quote_volume,ignore\n" +
		"1735689600000,93500.50,94000.00,93000.00,93800.25,12.5,1735775999999,1,1,1,1,0\n" +
		"1735776000000,0,0,0,93800.25,0,1735862399999,0,0,0,0,0\n"
	facts, iv, err := LoadKlines(strings.NewReader(klineMS), KlineRequest{
		Market: spec.MarketSpot, Board: spec.BoardSPOT, Symbol: "BTCUSDT", Interner: interner,
	})
	if err != nil || iv != "1d" || len(facts) != 2 {
		t.Fatalf("LoadKlines ms failed: iv=%q len=%d err=%v", iv, len(facts), err)
	}
	b0, _ := facts[0].Bar()
	wantClose, _ := fixed.ParseInt128("93800.25")
	if b0.Flags&timeline.FactFlagBarVerifiedRaw == 0 || b0.Close != wantClose {
		t.Fatalf("raw kline bar0 must have FactFlagBarVerifiedRaw: %+v", b0)
	}
	if facts[0].TS.SourceEvent != 1735689600000000 || facts[0].TS.SourceAvailable != 1735775999999000 {
		t.Fatalf("unexpected ms->us timestamps: %+v", facts[0].TS)
	}
	b1, _ := facts[1].Bar()
	if b1.Flags&timeline.FactFlagBarHalted == 0 || b1.PrevClose != wantClose {
		t.Fatalf("halted kline bar1 unexpected: %+v", b1)
	}

	klineUS := "1735689600000000,3400,3420,3390,3410,50,1735693199999999,0,0,0,0,0\n"
	factsUS, ivUS, err := LoadKlines(strings.NewReader(klineUS), KlineRequest{
		Market: spec.MarketPerp, Board: spec.BoardPERP, Symbol: "ETHUSDT", ExpectedInterval: "1h", Interner: interner,
	})
	if err != nil || ivUS != "1h" || len(factsUS) != 1 {
		t.Fatalf("LoadKlines us 1h failed: iv=%q len=%d err=%v", ivUS, len(factsUS), err)
	}
	if factsUS[0].TS.SourceEvent != 1735689600000000 || factsUS[0].TS.SourceAvailable != 1735693199999999 {
		t.Fatalf("unexpected us timestamps: %+v", factsUS[0].TS)
	}

	badDaily := "1735693200000,100,110,90,105,1,1735779599999,0,0,0,0,0\n"
	if _, _, err := LoadKlines(strings.NewReader(badDaily), KlineRequest{
		Market: spec.MarketSpot, Board: spec.BoardSPOT, Symbol: "BTCUSDT", Interner: interner,
	}); !errors.Is(err, ErrInvalidBinanceCSV) {
		t.Fatalf("expected non-midnight daily kline error, got %v", err)
	}
}

func TestLoadFundingAndMarkIndexJoin(t *testing.T) {
	interner := spec.NewMutableInternerFrom(nil)

	fundCSV := "calc_time,funding_interval_hours,last_funding_rate\n" +
		"1735689600000,8,0.0001\n" +
		"1735718400000000,8,-1e-4\n" +
		"1735718400000000,8,-0.0001\n"
	fundFacts, err := LoadFunding(strings.NewReader(fundCSV), FundingRequest{
		Board: spec.BoardPERP, Symbol: "BTCUSDT", Interner: interner,
	})
	if err != nil || len(fundFacts) != 2 {
		t.Fatalf("LoadFunding failed: len=%d err=%v", len(fundFacts), err)
	}
	wantPos, _ := fixed.ParseInt128("0.0001")
	wantNeg, _ := fixed.ParseInt128("-0.0001")
	if r0, _, ok := fundFacts[0].FundingRate(); !ok || r0 != wantPos {
		t.Fatalf("funding0=%s ok=%v want %s", r0, ok, wantPos)
	}
	if r1, _, ok := fundFacts[1].FundingRate(); !ok || r1 != wantNeg {
		t.Fatalf("funding1=%s ok=%v want %s", r1, ok, wantNeg)
	}

	markCSV := "open_time,open,high,low,close,volume,close_time,quote_volume,count,taker_buy_volume,taker_buy_quote_volume,ignore\n" +
		"1735689600000,93500,93600,93400,93550.5,0,1735689659999,0,0,0,0,0\n"
	indexCSV := "open_time,open,high,low,close,volume,close_time,quote_volume,count,taker_buy_volume,taker_buy_quote_volume,ignore\n" +
		"1735689600000,93490,93590,93390,93540.25,0,1735689659999,0,0,0,0,0\n"
	miFacts, iv, err := LoadMarkIndex(strings.NewReader(markCSV), strings.NewReader(indexCSV), MarkIndexRequest{
		Board: spec.BoardPERP, Symbol: "BTCUSDT", ExpectedInterval: "1m", Interner: interner,
	})
	if err != nil || iv != "1m" || len(miFacts) != 1 {
		t.Fatalf("LoadMarkIndex failed: iv=%q len=%d err=%v", iv, len(miFacts), err)
	}
	mi, ok := miFacts[0].MarkIndex()
	wantMark, _ := fixed.ParseInt128("93550.5")
	wantIdx, _ := fixed.ParseInt128("93540.25")
	if !ok || mi.Mark != wantMark || mi.Index != wantIdx || miFacts[0].TS.SourceEvent != 1735689600000000 || miFacts[0].TS.SourceAvailable != 1735689659999000 {
		t.Fatalf("unexpected mark_index fact: mi=%+v ts=%+v", mi, miFacts[0].TS)
	}

	mismatchIndex := "1735689660000,93490,93590,93390,93540.25,0,1735689719999,0,0,0,0,0\n"
	if _, _, err := LoadMarkIndex(strings.NewReader(markCSV), strings.NewReader(mismatchIndex), MarkIndexRequest{
		Board: spec.BoardPERP, Symbol: "BTCUSDT", Interner: interner,
	}); !errors.Is(err, ErrTimestampMismatch) {
		t.Fatalf("expected ErrTimestampMismatch, got %v", err)
	}
}

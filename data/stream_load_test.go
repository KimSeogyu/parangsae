package data

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func streamFacts(t *testing.T, stream *timeline.Stream) []timeline.Fact {
	t.Helper()
	last, ok := stream.LastAvailable()
	if !ok {
		t.Fatal("the stream has no facts")
	}
	var facts []timeline.Fact
	for _, sealed := range stream.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
		facts = append(facts, sealed.Value())
	}
	return facts
}

func streamsOfEveryWritableKind(t *testing.T) map[string]*timeline.Stream {
	t.Helper()
	const (
		at       = "1704205800000000"
		dailyCSV = "date,open,high,low,close,volume\n2024-01-02,100,110,90,105.5,1000\n2024-01-03,105,110,90,100,0\n"
		minutes  = "date,open,high,low,close,volume\n2024-01-02 09:30:00,100,110,90,105,1000\n2024-01-02 09:35:00,105,110,90,100,10\n"
		book     = `{"kind":"order_book_l2","event_ts":` + at + `,"available_ts":` + at + `,"order_book_l2":{"is_snapshot":true,"sequence":1,"bids":[{"price":"100","qty":"1"}],"asks":[{"price":"101","qty":"2"}]}}`
	)
	streams := make(map[string]*timeline.Stream)
	add := func(name string, stream *timeline.Stream, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		streams[name] = stream
	}
	daily, err := LoadOHLCVCSV(strings.NewReader(dailyCSV), "069500", instrument.MarketKRXETF)
	add("daily bars", daily, err)
	intraday, err := LoadOHLCVCSV(strings.NewReader(minutes), "AAPL", instrument.MarketUS)
	add("intraday bars", intraday, err)
	ticks, err := LoadTradeTicksCSV(strings.NewReader("timestamp,price,qty,side,trade_id\n"+at+",100.25,1,BUY,t1\n"), "AAPL", instrument.MarketUS)
	add("trade ticks", ticks, err)
	quotes, err := LoadQuotesL1CSV(strings.NewReader("timestamp,bid_price,bid_qty,ask_price,ask_qty\n"+at+",100,1,101,2\n"), "BTCUSDT", instrument.MarketCryptoSpot)
	add("quotes", quotes, err)
	books, err := LoadOrderBookL2JSONL(strings.NewReader(book), "AAPL", instrument.MarketUS)
	add("L2 books", books, err)
	funding, err := LoadBinanceVisionFunding(strings.NewReader("calc_time,funding_interval_hours,last_funding_rate\n1704067200000,8,0.0001\n"), "BTCUSDT")
	add("series", funding, err)

	filed := timeline.MakeDate(2024, time.March, 15)
	known := timeline.NewAvailableTs(filed.KSTMarketCloseMicros())
	earnings, err := timeline.NewStream([]timeline.Fact{{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(filed.KSTMarketCloseMicros()), Available: known, Received: timeline.NewReceivedTs(known.Micros())},
		Seq:    1,
		Symbol: "005930",
		Kind:   timeline.FactFundamental,
		Payload: pit.FundamentalRecord{
			Symbol: "005930", Metric: "net_income", PeriodStart: timeline.MakeDate(2023, time.January, 1), PeriodEnd: timeline.MakeDate(2023, time.December, 31),
			ReportCode: "11011", FilingID: "20240315000001", Unit: pit.UnitKRW, Value: 300_870_903_000_000, AvailableTs: known,
		},
	}})
	add("fundamentals", earnings, err)
	for name, fact := range everyCorpActionKind(t) {
		stream, err := timeline.NewStream([]timeline.Fact{fact})
		add(name, stream, err)
	}
	return streams
}

func TestLoadStreamJSONLReadsBackEveryKindThatWriteStreamJSONLWrites(t *testing.T) {
	t.Parallel()
	for name, written := range streamsOfEveryWritableKind(t) {
		path := filepath.Join(t.TempDir(), "stream.jsonl")
		if err := WriteStreamJSONL(path, written); err != nil {
			t.Fatalf("%s: write: %v", name, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := LoadStreamJSONL(strings.NewReader(string(raw)))
		if err != nil {
			t.Errorf("%s: load: %v\n%s", name, err, raw)
			continue
		}
		if got, want := streamFacts(t, loaded), streamFacts(t, written); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: loaded %+v, want %+v", name, got, want)
		}
	}
}

func buybackFiling(rceptNo, plainText string) streamjsonl.Record {
	return streamjsonl.Record{
		Kind: "disclosure", Date: timeline.MakeDate(2024, time.March, 4), Symbol: "005930", Market: "KRX_KOSPI",
		Disclosure: &streamjsonl.Disclosure{Family: event.FamilyBuyback, RceptNo: rceptNo, ReportName: "주요사항보고서(자기주식취득결정)", PlainText: plainText},
	}
}

func TestLoadStreamJSONLReadsTheFilingsAndProvenanceThatCollectWrites(t *testing.T) {
	t.Parallel()
	split, ok := everyCorpActionKind(t)["SPLIT"].Payload.(ledger.CorpAction)
	if !ok {
		t.Fatal("the split is not a corporate action")
	}
	derived, err := streamjsonl.CorpActionRecord(split, instrument.MarketKRXKOSPI)
	if err != nil {
		t.Fatal(err)
	}
	derived.CorpAction.Provenance = streamjsonl.DerivedProvenance
	raw, err := streamjsonl.EncodeRecords([]streamjsonl.Record{
		buybackFiling("20240304000001", "1. 취득예정주식(주) | 보통주식 | 100,000\n2. 취득예정금액(원) | 보통주식 | 1,500,000,000\n"),
		buybackFiling("20240304000002", "본문 별첨 참조"),
		derived,
	})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := LoadStreamJSONL(strings.NewReader(string(raw)))
	if err != nil || stream.Len() != 3 {
		t.Fatalf("a collected stream must load with all 3 facts: %v", err)
	}
	if got := event.QuarantinedIn(stream); len(got) != 1 || got[0].RceptNo != "20240304000002" {
		t.Errorf("quarantined %+v, want only the filing without readable fields", got)
	}
	if err := WriteStreamJSONL(filepath.Join(t.TempDir(), "again.jsonl"), stream); !errors.Is(err, ErrUnsupportedFormat) {
		t.Errorf("writing a loaded filing gave %v, want ErrUnsupportedFormat", err)
	}
}

func TestLoadStreamJSONLSeparatesBadInputFromAFailingReader(t *testing.T) {
	t.Parallel()
	const split = `{"kind":"corp_action","date":"2024-03-05","event_ts":1709596800000000,"available_ts":1709596800000000,"received_ts":%d,"symbol":"005930","market":"KRX_KOSPI","corp_action":{"action_kind":"SPLIT","num":%d,"den":1}}` + "\n"
	good, bad := fmt.Sprintf(split, 1709596800000000, 4), fmt.Sprintf(split, 1709596800000000, 0)
	if _, err := LoadStreamJSONL(strings.NewReader(good + bad)); !errors.Is(err, ErrInvalidCSV) || !errors.Is(err, ledger.ErrInvalidAction) || !strings.Contains(err.Error(), "line 2: ") {
		t.Errorf("a split of 0:1 on line 2 gave %v", err)
	}
	if _, err := LoadStreamJSONL(strings.NewReader(fmt.Sprintf(split, 1709596799999999, 4))); !errors.Is(err, ErrInvalidCSV) {
		t.Errorf("a line received before it was available gave %v, want ErrInvalidCSV", err)
	}
	if _, err := LoadStreamJSONL(nil); !errors.Is(err, ErrInvalidCSV) {
		t.Errorf("a nil reader gave %v, want ErrInvalidCSV", err)
	}
	failure := errors.New("disk gone")
	if _, err := LoadStreamJSONL(io.MultiReader(strings.NewReader(good), iotest.ErrReader(failure))); !errors.Is(err, failure) || errors.Is(err, ErrInvalidCSV) {
		t.Errorf("a failing reader gave %v, want its own error and not ErrInvalidCSV", err)
	}
	lost := fmt.Errorf("connection lost: %w", io.EOF)
	if stream, err := LoadStreamJSONL(io.MultiReader(strings.NewReader(good), iotest.ErrReader(lost))); stream != nil || !errors.Is(err, lost) || errors.Is(err, ErrInvalidCSV) {
		t.Errorf("a reader that lost its connection gave a stream (%t) and %v, want only its own error", stream != nil, err)
	}
	empty, err := LoadStreamJSONL(strings.NewReader(""))
	if err != nil || empty.Len() != 0 {
		t.Errorf("an empty file, as WriteStreamJSONL writes for an empty stream, gave %v", err)
	}
}

func TestLoadOrderBookL2JSONLAcceptsCanonicalLinesThatLoadStreamJSONLRefuses(t *testing.T) {
	t.Parallel()
	const quote = `{"kind":"quote_l1","date":"2024-01-02","event_ts":1704205800000000,"available_ts":1704205800000000,"received_ts":1704205800000000,"symbol":"AAPL","market":"US","quote_l1":{"bid_price":"100","bid_qty":"1","ask_price":"101","ask_qty":"2"}}`
	complete, err := LoadStreamJSONL(strings.NewReader(quote))
	if err != nil {
		t.Fatal(err)
	}
	for name, line := range map[string]string{
		"no received_ts": strings.Replace(quote, `"received_ts":1704205800000000,`, "", 1),
		"no date":        strings.Replace(quote, `"date":"2024-01-02",`, "", 1),
		"another date":   strings.Replace(quote, "2024-01-02", "2024-01-05", 1),
	} {
		if _, err := LoadStreamJSONL(strings.NewReader(line)); !errors.Is(err, ErrInvalidCSV) {
			t.Errorf("%s: LoadStreamJSONL gave %v, want ErrInvalidCSV", name, err)
		}
		loaded, err := LoadOrderBookL2JSONL(strings.NewReader(line), "", 0)
		if err != nil {
			t.Errorf("%s: LoadOrderBookL2JSONL gave %v", name, err)
			continue
		}
		if got, want := streamFacts(t, loaded), streamFacts(t, complete); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: loaded %+v, want %+v", name, got, want)
		}
	}
}

func TestLoadStreamJSONLHasNoLimitOnTheWholeFile(t *testing.T) {
	t.Parallel()
	const bar = `{"kind":"bar","date":"2024-01-02","event_ts":1704229200000000,"available_ts":1704229200000000,"received_ts":1704229200000000,"symbol":"AAPL","market":"US","bar":{"raw_open":"1","raw_high":"1","raw_low":"1","raw_close":"1","prev_close":"1","volume":"1","is_halted":false,"is_delisted":false,"verified_raw":true}}`
	padding := strings.Repeat(" ", 1<<20) + "\n"
	parts := make([]io.Reader, 0, 66)
	for range maxImportBytes>>20 + 1 {
		parts = append(parts, strings.NewReader(padding))
	}
	stream, err := LoadStreamJSONL(io.MultiReader(append(parts, strings.NewReader(bar))...))
	if err != nil || stream.Len() != 1 {
		t.Fatalf("a stream file over the %d bytes of the CSV loaders gave %v", maxImportBytes, err)
	}
}

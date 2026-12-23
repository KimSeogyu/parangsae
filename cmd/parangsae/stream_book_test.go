package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestDecodeAndWriteBookStreamRecords(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	t1 := t0 + 1_000_000
	t2 := t0 + 2_000_000
	p100, _ := fixed.PriceFromInt(100)
	p101, _ := fixed.PriceFromInt(101)
	q10, _ := fixed.QtyFromInt(10)

	recs := []StreamRecord{
		{
			Kind: "trade_tick", Date: d1, Symbol: "AAPL", Market: "US",
			TradeTick: &StreamTradeTick{Price: p100, Qty: q10, AggressorSide: "BUY", TradeID: "tr1", TimestampUs: t2},
		},
		{
			Kind: "quote_l1", Date: d1, Symbol: "AAPL", Market: "US",
			QuoteL1: &StreamQuoteL1{BidPrice: p100, BidQty: q10, AskPrice: p101, AskQty: q10, TimestampUs: t1},
		},
		{
			Kind: "order_book_l2", Date: d1, Symbol: "AAPL", Market: "US",
			OrderBookL2: &StreamOrderBookL2{
				IsSnapshot: true, Sequence: 1,
				Bids:        []StreamBookLevel{{Price: p100, Qty: q10}},
				Asks:        []StreamBookLevel{{Price: p101, Qty: q10}},
				TimestampUs: t0,
			},
		},
	}
	outPath := filepath.Join(t.TempDir(), "book_stream.jsonl")
	if err := WriteStreamJSONL(outPath, recs); err != nil {
		t.Fatalf("WriteStreamJSONL: %v", err)
	}
	stream, _, err := LoadStreamJSONL(outPath)
	if err != nil {
		t.Fatalf("LoadStreamJSONL: %v", err)
	}
	if stream.Len() != 3 {
		t.Fatalf("expected 3 facts, got %d", stream.Len())
	}
	lastAv, _ := stream.LastAvailable()
	facts := stream.CausalSlice(timeline.NewDecisionTime(lastAv.Micros()))
	if facts[0].Value().Kind != timeline.FactOrderBookL2 || facts[1].Value().Kind != timeline.FactQuoteL1 || facts[2].Value().Kind != timeline.FactTradeTick {
		t.Fatalf("unexpected fact ordering: %v, %v, %v", facts[0].Value().Kind, facts[1].Value().Kind, facts[2].Value().Kind)
	}
	if _, ok := facts[0].Value().Payload.(pit.OrderBookL2); !ok {
		t.Fatalf("expected OrderBookL2 payload")
	}

	unknownField := `{"kind":"trade_tick","date":"2024-01-02","event_ts":1704205800000000,"available_ts":1704205800000000,"received_ts":1704205800000000,"symbol":"AAPL","market":"US","trade_tick":{"price":"100.00000000","qty":"10.00000000","extra":1}}`
	if _, err := decodeStreamRecordJSON([]byte(unknownField)); err == nil {
		t.Fatalf("expected DisallowUnknownFields to reject unknown field in StreamTradeTick")
	}

	if streamKindRank("order_book_l2") >= streamKindRank("quote_l1") || streamKindRank("quote_l1") >= streamKindRank("trade_tick") {
		t.Fatalf("unexpected streamKindRank ordering for book records")
	}

	csvPath := filepath.Join(t.TempDir(), "quotes.csv")
	jsonlPath := filepath.Join(t.TempDir(), "quotes.jsonl")
	if err := data.WriteStreamJSONL(jsonlPath, func() *timeline.Stream {
		s, err := data.LoadQuotesL1CSV(strings.NewReader("timestamp,bid_price,bid_qty,ask_price,ask_qty\n2024-01-02 09:30:00,100.0,10,100.5,10\n"), "AAPL", instrument.MarketUS)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}()); err != nil {
		t.Fatalf("data.WriteStreamJSONL: %v", err)
	}
	_ = csvPath
	decoded, _, err := LoadStreamJSONL(jsonlPath)
	if err != nil || decoded.Len() != 1 {
		t.Fatalf("cmd.LoadStreamJSONL on data.WriteStreamJSONL output failed: len=%d err=%v", decoded.Len(), err)
	}
}

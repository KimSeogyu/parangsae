package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func importCryptoBookStream(t *testing.T, kind string, market instrument.Market, at time.Time) string {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out.jsonl")
	inputs := map[string]string{
		"trade_tick":    fmt.Sprintf("timestamp,price,qty,side,trade_id\n%d,16500,1,BUY,t1\n", at.UnixMicro()),
		"quote_l1":      fmt.Sprintf("timestamp,bid_price,bid_qty,ask_price,ask_qty\n%d,16500,1,16501,1\n", at.UnixMicro()),
		"order_book_l2": fmt.Sprintf(`{"kind":"order_book_l2","event_ts":%d,"available_ts":%d,"received_ts":%d,"symbol":"BTCUSDT","order_book_l2":{"is_snapshot":true,"sequence":1,"bids":[{"price":"16500","qty":"1"}],"asks":[{"price":"16501","qty":"1"}]}}`+"\n", at.UnixMicro(), at.UnixMicro(), at.UnixMicro()),
	}
	if err := os.WriteFile(in, []byte(inputs[kind]), 0o600); err != nil {
		t.Fatal(err)
	}
	importers := map[string]func(string, string, string, instrument.Market) (*timeline.Stream, error){
		"trade_tick":    data.ImportTradeTicksCSV,
		"quote_l1":      data.ImportQuotesL1CSV,
		"order_book_l2": data.ImportOrderBookL2JSONL,
	}
	if _, err := importers[kind](in, out, "BTCUSDT", market); err != nil {
		t.Fatalf("import %s: %v", kind, err)
	}
	return out
}

func TestCryptoBookStreamsImportedAtAnyUTCHourLoad(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"trade_tick", "quote_l1", "order_book_l2"} {
		for _, market := range []instrument.Market{instrument.MarketCryptoSpot, instrument.MarketCryptoPerp} {
			for _, hour := range []int{0, 10, 15, 16, 23} {
				at := time.Date(2023, time.January, 2, hour, 59, 59, 0, time.UTC)
				t.Run(fmt.Sprintf("%s/%d/%02dh", kind, market, hour), func(t *testing.T) {
					stream, _, err := LoadStreamJSONL(importCryptoBookStream(t, kind, market, at))
					if err != nil || stream.Len() != 1 {
						t.Fatalf("an imported %s at %s must load, got %v", kind, at, err)
					}
				})
			}
		}
	}
}

func cryptoCorpActionLine(date string, at time.Time) string {
	us := at.UnixMicro()
	return fmt.Sprintf(`{"kind":"corp_action","date":%q,"event_ts":%d,"available_ts":%d,"received_ts":%d,"symbol":"BTCUSDT","market":"CRYPTO_SPOT","corp_action":{"action_kind":"SPLIT","num":10,"den":1,"cash_per_share":"0","tax_bps":0}}`, date, us, us, us)
}

func TestCryptoRecordsBelongToTheirUTCDate(t *testing.T) {
	t.Parallel()
	evening := time.Date(2023, time.January, 2, 16, 0, 0, 0, time.UTC)
	if _, _, err := streamjsonl.Decode(strings.NewReader(cryptoCorpActionLine("2023-01-02", evening))); err != nil {
		t.Fatalf("a crypto corp action at 16:00Z belongs to that UTC date, got %v", err)
	}
	_, _, err := streamjsonl.Decode(strings.NewReader(cryptoCorpActionLine("2023-01-03", evening)))
	if err == nil || !strings.Contains(err.Error(), "mismatches UTC date 2023-01-03") {
		t.Fatalf("a crypto corp action filed under the KST date must be refused, got %v", err)
	}
	tick := importCryptoBookStream(t, "trade_tick", instrument.MarketCryptoPerp, evening)
	raw, err := os.ReadFile(tick)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = streamjsonl.Decode(strings.NewReader(strings.Replace(string(raw), "2023-01-02", "2023-01-03", 1)))
	if err == nil || !strings.Contains(err.Error(), "mismatches UTC date 2023-01-03") {
		t.Fatalf("a crypto tick filed under the KST date must be refused, got %v", err)
	}
}

func TestCryptoDailyRecordsBecomeAvailableAtTheEndOfTheUTCDay(t *testing.T) {
	t.Parallel()
	day := timeline.MakeDate(2023, time.January, 2)
	lastMicro := timeline.UtcMicros(time.Date(2023, time.January, 3, 0, 0, 0, 0, time.UTC).UnixMicro() - 1)
	px, err := fixed.PriceFromInt(16_500)
	if err != nil {
		t.Fatal(err)
	}
	bar := pit.MarketBar{Date: day, Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, RawOpen: px, RawHigh: px, RawLow: px, RawClose: px, VerifiedRaw: true}
	rec, err := streamjsonl.BarRecord(bar)
	if err != nil || rec.AvailableTs.Micros() != lastMicro {
		t.Fatalf("a daily crypto bar must be available at %d, got %d (%v)", lastMicro, rec.AvailableTs.Micros(), err)
	}
	rec.EventTs, rec.AvailableTs, rec.ReceivedTs = timeline.EventTs{}, timeline.AvailableTs{}, timeline.ReceivedTs{}
	split, err := streamjsonl.CorpActionRecord(ledger.CorpAction{Date: day, Symbol: "BTCUSDT", Kind: ledger.CorpSplit, Num: 10, Den: 1}, instrument.MarketCryptoSpot)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "daily.jsonl")
	if err := WriteStreamJSONL(path, []streamjsonl.Record{rec, split}); err != nil {
		t.Fatal(err)
	}
	stream, _, err := LoadStreamJSONL(path)
	if err != nil {
		t.Fatal(err)
	}
	last, ok := stream.LastAvailable()
	if !ok || last.Micros() != lastMicro {
		t.Fatalf("a crypto bar without timestamps must close at %d, got %d", lastMicro, last.Micros())
	}
}

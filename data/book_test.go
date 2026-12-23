package data

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

func mustOpenTestFile(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestLoadAndImportBookFeedsRoundTrip(t *testing.T) {
	dir := t.TempDir()

	tickCSV := strings.Join([]string{
		"timestamp,price,qty,side,trade_id",
		"2024-01-02 09:30:01,100.25,10,BUY,t1",
		"2024-01-02 09:30:02,100.50,5,SELL,t2",
	}, "\n")
	tickIn := filepath.Join(dir, "ticks.csv")
	tickOut := filepath.Join(dir, "ticks.jsonl")
	if err := os.WriteFile(tickIn, []byte(tickCSV), 0o600); err != nil {
		t.Fatal(err)
	}
	tickStream, err := ImportTradeTicksCSV(tickIn, tickOut, "AAPL", instrument.MarketUS)
	if err != nil {
		t.Fatalf("ImportTradeTicksCSV: %v", err)
	}
	tickReload, err := LoadOrderBookL2JSONL(mustOpenTestFile(t, tickOut), "", 0)
	if err != nil {
		t.Fatalf("LoadOrderBookL2JSONL(ticks): %v", err)
	}
	if tickStream.Len() != 2 || tickReload.Len() != 2 {
		t.Fatalf("expected 2 trade tick facts, got %d/%d", tickStream.Len(), tickReload.Len())
	}

	quoteCSV := strings.Join([]string{
		"timestamp,bid_price,bid_qty,ask_price,ask_qty",
		"2024-01-02 09:30:00,100.00,50,100.10,40",
		"2024-01-02 09:30:01,100.05,60,100.15,30",
	}, "\n")
	quoteIn := filepath.Join(dir, "quotes.csv")
	quoteOut := filepath.Join(dir, "quotes.jsonl")
	if err := os.WriteFile(quoteIn, []byte(quoteCSV), 0o600); err != nil {
		t.Fatal(err)
	}
	quoteStream, err := ImportQuotesL1CSV(quoteIn, quoteOut, "AAPL", instrument.MarketUS)
	if err != nil {
		t.Fatalf("ImportQuotesL1CSV: %v", err)
	}
	quoteReload, err := LoadOrderBookL2JSONL(mustOpenTestFile(t, quoteOut), "", 0)
	if err != nil {
		t.Fatalf("LoadOrderBookL2JSONL(quotes): %v", err)
	}
	if quoteStream.Len() != 2 || quoteReload.Len() != 2 {
		t.Fatalf("expected 2 quote_l1 facts, got %d/%d", quoteStream.Len(), quoteReload.Len())
	}

	l2Raw := strings.Join([]string{
		`{"symbol":"AAPL","market":"US","timestamp":"2024-01-02 09:30:00","is_snapshot":true,"sequence":1,"bids":[{"price":"99.90","qty":"100"}],"asks":[{"price":"100.10","qty":"80"}]}`,
		`{"symbol":"AAPL","market":"US","timestamp":"2024-01-02 09:30:01","is_snapshot":false,"sequence":2,"bids":[{"price":99.95,"qty":50}],"asks":[{"price":100.10,"qty":0}]}`,
	}, "\n")
	l2In := filepath.Join(dir, "l2_raw.jsonl")
	l2Out := filepath.Join(dir, "l2_canon.jsonl")
	if err := os.WriteFile(l2In, []byte(l2Raw), 0o600); err != nil {
		t.Fatal(err)
	}
	l2Stream, err := ImportOrderBookL2JSONL(l2In, l2Out, "", 0)
	if err != nil {
		t.Fatalf("ImportOrderBookL2JSONL: %v", err)
	}
	l2Reload, err := LoadOrderBookL2JSONL(mustOpenTestFile(t, l2Out), "", 0)
	if err != nil {
		t.Fatalf("LoadOrderBookL2JSONL(canonical): %v", err)
	}
	lastAv, _ := l2Reload.LastAvailable()
	facts := l2Reload.CausalSlice(timeline.NewDecisionTime(lastAv.Micros()))
	if l2Stream.Len() != 2 || len(facts) != 2 {
		t.Fatalf("expected 2 order_book_l2 facts, got %d/%d", l2Stream.Len(), len(facts))
	}
	ob0 := facts[0].Value().Payload.(intpit.OrderBookL2)
	if !ob0.IsSnapshot || ob0.Sequence != 1 || len(ob0.Bids) != 1 || len(ob0.Asks) != 1 {
		t.Fatalf("unexpected decoded L2 snapshot: %+v", ob0)
	}
}

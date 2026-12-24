package streamjsonl

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBookRecordsOfOneInstantAreWrittenBookThenQuoteThenTrade(t *testing.T) {
	t.Parallel()
	day := timeline.MakeDate(2024, time.January, 2)
	px := mustPrice(t, 100)
	qty, err := fixed.QtyFromInt(1)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := EncodeRecords([]Record{
		{Kind: "trade_tick", Date: day, Symbol: "AAPL", Market: "US", TradeTick: &TradeTick{Price: px, Qty: qty}},
		{Kind: "quote_l1", Date: day, Symbol: "AAPL", Market: "US", QuoteL1: &QuoteL1{BidPrice: px, BidQty: qty}},
		{Kind: "order_book_l2", Date: day, Symbol: "AAPL", Market: "US", OrderBookL2: &OrderBookL2{IsSnapshot: true, Bids: []BookLevel{{Price: px, Qty: qty}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for line := range strings.Lines(string(raw)) {
		rec, err := decodeLine([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, rec.Kind)
	}
	if want := []string{"order_book_l2", "quote_l1", "trade_tick"}; !slices.Equal(kinds, want) {
		t.Fatalf("kinds written in the order %v, want %v", kinds, want)
	}
}

package engine

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBookDeltaDoesNotCopyTheBook(t *testing.T) {
	const depth = 1_000
	at := timeline.MakeDate(2024, time.January, 2).USMarketOpenMicros()
	qty, err := fixed.QtyFromInt(5)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := pit.OrderBookL2{Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 1, TimestampUs: at}
	for i := range int64(depth) {
		snapshot.Bids = append(snapshot.Bids, pit.BookLevel{Price: mustPrice(5_000 - i), Qty: qty})
		snapshot.Asks = append(snapshot.Asks, pit.BookLevel{Price: mustPrice(5_001 + i), Qty: qty})
	}
	books := newBookState()
	fact := timeline.Fact{Symbol: "AAPL", Kind: timeline.FactOrderBookL2}
	if err := books.applyOrderBookL2(fact, snapshot); err != nil {
		t.Fatal(err)
	}
	delta := pit.OrderBookL2{
		Symbol: "AAPL", Market: instrument.MarketUS, Sequence: 1, TimestampUs: at,
		Bids: []pit.BookLevel{{Price: mustPrice(4_500), Qty: qty}},
		Asks: []pit.BookLevel{{Price: mustPrice(5_500), Qty: qty}},
	}
	allocs := testing.AllocsPerRun(50, func() {
		delta.Sequence++
		if err := books.applyOrderBookL2(fact, delta); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("updating one level per side makes %.0f allocations, want none", allocs)
	}
}

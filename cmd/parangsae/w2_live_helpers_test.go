package main

import (
	"fmt"
	"slices"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2OrdQty(t *testing.T, p map[string]string) int64 {
	t.Helper()
	var qty int64
	if _, err := fmt.Sscanf(p["ORD_QTY"], "%d", &qty); err != nil || qty <= 0 {
		t.Fatalf("bad ORD_QTY in %v", p)
	}
	return qty
}

func w2AssertEntries(t *testing.T, c *wp8bClockedRunner, want ...opendart.ListItem) {
	t.Helper()
	var got, wanted []string
	for _, cid := range wp8bEntryCIDs(t, c.wal) {
		got = append(got, wp8bRceptFromCID(cid))
	}
	for _, item := range want {
		wanted = append(wanted, item.RceptNo)
	}
	if !slices.Equal(got, wanted) {
		t.Fatalf("entry orders were sent on filings %v, want %v", got, wanted)
	}
}

func w2SellPosts(v *wp8bVenue) []map[string]string {
	var out []map[string]string
	for _, p := range v.posts() {
		if p["wp8b_side"] == "01" {
			out = append(out, p)
		}
	}
	return out
}

func w2ApplyFill(t *testing.T, led *ledger.Ledger, side ledger.Side, sym string, qtyWhole, won int64, day, settle timeline.Date) {
	t.Helper()
	qty, _ := fixed.QtyFromInt(qtyWhole)
	px, _ := fixed.PriceFromInt(won)
	zero, _ := fixed.NewNotional(0)
	if err := led.ApplyFill(ledger.FillEvent{Date: day, SettleDate: settle, Symbol: sym, Side: side, Qty: qty, Price: px, Fee: zero, Tax: zero}); err != nil {
		t.Fatal(err)
	}
}

func w2SaveLedger(t *testing.T, f wp8bLiveFiles, led *ledger.Ledger, st *liveRuntimeState) {
	t.Helper()
	if err := saveLiveSnapshot(f.ledger, led, st); err != nil {
		t.Fatal(err)
	}
}

func w2BarWon(bars map[string][]pit.MarketBar, day timeline.Date, bps int64) map[string]int64 {
	out := make(map[string]int64, len(bars))
	for sym, series := range bars {
		for _, b := range series {
			if b.Date == day {
				out[sym] = b.RawClose.Ticks() / fixed.Scale * bps / fixed.BpsDenom
			}
		}
	}
	return out
}

func w2HeldWhole(led *ledger.Ledger) map[string]int64 {
	out := make(map[string]int64)
	for _, sym := range liveHeldSymbols(led) {
		out[sym] = livePosQty(led, sym).WholeInt()
	}
	return out
}

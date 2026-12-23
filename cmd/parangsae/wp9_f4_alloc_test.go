package main

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func TestWP9BarWindowKeepsLastClosesWithoutReallocating(t *testing.T) {
	h := newBarHistory(22)
	for i := int64(0); i < 30; i++ {
		h.symbol("069500").push(wp9Px(10_000+i*5), h.maxKeep)
	}
	got := h.bySymbol["069500"].closes
	if len(got) != 22 {
		t.Fatalf("window must hold the last 22 closes, got %d", len(got))
	}
	for i, p := range got {
		if want := wp9Px(10_000 + int64(8+i)*5); p != want {
			t.Fatalf("window[%d] = %d ticks, want %d", i, p.Ticks(), want.Ticks())
		}
	}
	px := wp9Px(12_000)
	allocs := testing.AllocsPerRun(100, func() { h.symbol("069500").push(px, h.maxKeep) })
	if allocs != 0 {
		t.Fatalf("a full bar window must shift in place, got %.1f allocs per push", allocs)
	}
	var zero fixed.Price
	if h.bySymbol["069500"].closes[21] != px || h.bySymbol["069500"].closes[0] == zero {
		t.Fatalf("in-place shift lost window contents: %v", h.bySymbol["069500"].closes)
	}
}

func TestWP9RealizedVolBpsAllocatesNothing(t *testing.T) {
	h := newBarHistory(22)
	for i := 0; i < 22; i++ {
		h.symbol("069500").push(wp9Px(int64(10_000+(i%5)*37)), h.maxKeep)
	}
	var sink int64
	allocs := testing.AllocsPerRun(100, func() {
		v, _ := h.realizedVolBps("069500", 20)
		sink += v
	})
	if allocs != 0 {
		t.Fatalf("realizedVolBps runs once per symbol per decision in every ETF court run and must not allocate, got %.1f allocs/call", allocs)
	}
	if sink <= 0 {
		t.Fatalf("realized vol must be positive on a moving series")
	}
}

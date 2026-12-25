package main

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func TestW2TenderMinimumDiscountThresholdBoundary(t *testing.T) {
	t.Parallel()
	desc, ok := lookupStrategyByCLIKey("tender")
	if !ok {
		t.Fatal("tender strategy descriptor missing")
	}
	judged, ok := desc.Factory().(*tenderExchangeStrat)
	if !ok {
		t.Fatalf("court tender strategy is %T", desc.Factory())
	}
	if judged.minDiscountBps <= 0 {
		t.Fatalf("expected positive minimum discount bps threshold, got %d", judged.minDiscountBps)
	}
	offer, err := fixed.Int128FromInt(1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[int64]bool)
	for spotKRW := int64(900_000); spotKRW <= 1_010_000; spotKRW += 50 {
		spot, err := fixed.Int128FromInt(spotKRW)
		if err != nil {
			t.Fatal(err)
		}
		bps, err := tender.DiscountBps(offer, spot)
		if err != nil {
			t.Fatal(err)
		}
		seen[bps.Int64()] = true
	}
	if !seen[judged.minDiscountBps-1] || !seen[judged.minDiscountBps] {
		t.Fatalf("the price grid must straddle the %d bps threshold", judged.minDiscountBps)
	}
}

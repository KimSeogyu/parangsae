package main

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func TestW2LiveAndCourtTenderUseTheSameMinimumDiscount(t *testing.T) {
	t.Parallel()
	factory, err := resolveStrategyFactory("tender")
	if err != nil {
		t.Fatal(err)
	}
	judged, ok := factory().(*tenderExchangeStrat)
	if !ok {
		t.Fatalf("court tender strategy is %T", factory())
	}
	offer, err := fixed.PriceFromInt(1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	plan := liveEntryPlan{discountOffer: offer}
	seen := make(map[int64]bool)
	for spotKRW := int64(900_000); spotKRW <= 1_010_000; spotKRW += 50 {
		spot, err := fixed.PriceFromInt(spotKRW)
		if err != nil {
			t.Fatal(err)
		}
		bps, err := tender.DiscountBps(offer, spot)
		if err != nil {
			t.Fatal(err)
		}
		seen[bps.Int64()] = true
		if courtEnters := bps.Int64() >= judged.minDiscountBps; plan.spotClears(spot) != courtEnters {
			t.Fatalf("at %d bps discount live enters=%v but the judged court rule (>= %d bps) enters=%v", bps.Int64(), !courtEnters, judged.minDiscountBps, courtEnters)
		}
	}
	if !seen[judged.minDiscountBps-1] || !seen[judged.minDiscountBps] {
		t.Fatalf("the price grid must straddle the %d bps threshold", judged.minDiscountBps)
	}
}

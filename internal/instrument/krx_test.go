package instrument

import (
	"errors"
	"testing"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

func TestKRXTickGridDetectsAdjustedPriceDistortion(t *testing.T) {
	d2024 := timeline.MakeDate(2024, time.July, 10)
	validP, _ := fixed.PriceFromInt(29_750)
	if !IsOnKRXTickGrid(validP, MarketKRXKOSPI, d2024) {
		t.Fatalf("29750 must be on 50-won KRX tick grid")
	}
	distortedP, _ := fixed.PriceFromInt(29_732)
	if IsOnKRXTickGrid(distortedP, MarketKRXKOSPI, d2024) {
		t.Fatalf("29732 must fail KRX tick grid check")
	}
	d2022 := timeline.MakeDate(2022, time.May, 10)
	if KRXTickSizeWon(15_000, MarketKRXKOSPI, d2022) != 50 {
		t.Fatalf("pre-2023 15000 KRW KOSPI tick must be 50")
	}
	if KRXTickSizeWon(15_000, MarketKRXKOSPI, d2024) != 10 {
		t.Fatalf("post-2023 15000 KRW tick must be 10")
	}
}

func TestCostScheduleRejectsImplicitZero(t *testing.T) {
	var empty CostSchedule
	if !errors.Is(empty.Validate(), ErrMissingCosts) {
		t.Fatalf("expected ErrMissingCosts")
	}
	s := DefaultKRXSchedule(MarketKRXKOSPI)
	if err := s.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.SellTaxBpsOn(timeline.MakeDate(2024, time.May, 1)).Int64() != 18 {
		t.Fatalf("2024 KRX sell tax must be 18 bps")
	}
	if s.SellTaxBpsOn(timeline.MakeDate(2025, time.May, 1)).Int64() != 15 {
		t.Fatalf("2025 KRX sell tax must be 15 bps")
	}
}

package instrument

import (
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func TestRedteamHardeningCostScheduleOver100PercentRejected(t *testing.T) {
	tax6000 := fixed.NewBps(6_000)
	tax10000 := fixed.NewBps(10_000)
	cases := []struct {
		name string
		cs   CostSchedule
	}{
		{
			name: "buy_fee_100pct",
			cs:   CostSchedule{Explicit: true, Market: MarketUS, BuyFeeBps: fixed.NewBps(10_000), SellFeeBps: fixed.NewBps(1)},
		},
		{
			name: "buy_fee_150pct",
			cs:   CostSchedule{Explicit: true, Market: MarketUS, BuyFeeBps: fixed.NewBps(15_000), SellFeeBps: fixed.NewBps(1)},
		},
		{
			name: "sell_fee_100pct",
			cs:   CostSchedule{Explicit: true, Market: MarketUS, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(10_000)},
		},
		{
			name: "sell_fee_plus_tax_override_120pct",
			cs:   CostSchedule{Explicit: true, Market: MarketKRXKOSPI, BuyFeeBps: fixed.NewBps(2), SellFeeBps: fixed.NewBps(6_000), SellTaxOverride: &tax6000},
		},
		{
			name: "sell_fee_plus_statutory_krx_tax_over_100pct",
			cs:   CostSchedule{Explicit: true, Market: MarketKRXKOSPI, BuyFeeBps: fixed.NewBps(2), SellFeeBps: fixed.NewBps(9_980)},
		},
		{
			name: "sell_tax_override_100pct",
			cs:   CostSchedule{Explicit: true, Market: MarketUS, BuyFeeBps: fixed.NewBps(1), SellTaxOverride: &tax10000},
		},
		{
			name: "slippage_100pct",
			cs:   CostSchedule{Explicit: true, Market: MarketUS, SlippageBps: fixed.NewBps(10_000)},
		},
		{
			name: "nxt_combined_slippage_100pct",
			cs:   CostSchedule{Explicit: true, Market: MarketKRXKOSPI, SlippageBps: fixed.NewBps(5_000), NXTSlippageExtraBps: fixed.NewBps(5_000)},
		},
	}
	for _, tc := range cases {
		if err := tc.cs.Validate(); !errors.Is(err, ErrInvalidCost) {
			t.Fatalf("%s: expected ErrInvalidCost, got %v", tc.name, err)
		}
	}
}

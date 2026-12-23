package instrument

import "testing"

func TestInstrumentSchedulesAndPolicies(t *testing.T) {
	krx := DefaultKRXSchedule(MarketKRXETF)
	if err := krx.Validate(); err != nil {
		t.Fatalf("DefaultKRXSchedule invalid: %v", err)
	}
	us := DefaultUSSchedule()
	if err := us.Validate(); err != nil {
		t.Fatalf("DefaultUSSchedule invalid: %v", err)
	}
	if us.BuyFeeBps.Int64() != 1 || us.SellFeeBps.Int64() != 1 || us.SlippageBps.Int64() != 5 {
		t.Fatalf("unexpected US schedule: %+v", us)
	}
	if got := DefaultLiquidityPolicy(MarketKRXETF); got != LiquidityETFLP {
		t.Fatalf("DefaultLiquidityPolicy(KRX_ETF) = %v want LiquidityETFLP", got)
	}
	if got := DefaultLiquidityPolicy(MarketKRXKOSPI); got != LiquidityVolumeCap {
		t.Fatalf("DefaultLiquidityPolicy(KRX_KOSPI) = %v want LiquidityVolumeCap", got)
	}
	if got := FormatLiquidityPolicy(LiquidityETFLP); got != "etf_lp" {
		t.Fatalf("FormatLiquidityPolicy = %q want etf_lp", got)
	}
	if p, err := ParseLiquidityPolicy("etf_lp"); err != nil || p != LiquidityETFLP {
		t.Fatalf("ParseLiquidityPolicy got (%v, %v)", p, err)
	}
	if !IsKRXExchangeMarket(MarketKRXETF) || IsKRXExchangeMarket(MarketUS) {
		t.Fatal("IsKRXExchangeMarket mismatch")
	}
}

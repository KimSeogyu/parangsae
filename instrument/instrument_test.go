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
	if got := DefaultLiquidityPolicy(MarketKRXETF); got != LiquidityVolumeCap {
		t.Fatalf("DefaultLiquidityPolicy(KRX_ETF) = %v want LiquidityVolumeCap", got)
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
	if err := DefaultCryptoSpotSchedule().Validate(); err != nil {
		t.Fatalf("DefaultCryptoSpotSchedule invalid: %v", err)
	}
	if err := DefaultCryptoPerpSchedule().Validate(); err != nil {
		t.Fatalf("DefaultCryptoPerpSchedule invalid: %v", err)
	}
	for _, m := range []Market{MarketCryptoSpot, MarketCryptoPerp} {
		if IsKRXExchangeMarket(m) {
			t.Fatalf("IsKRXExchangeMarket(%v) = true, want false", m)
		}
		s, err := FormatMarket(m)
		if err != nil {
			t.Fatalf("FormatMarket(%v) error: %v", m, err)
		}
		if got, err := ParseMarket(s); err != nil || got != m {
			t.Fatalf("ParseMarket(%q) = (%v, %v), want (%v, nil)", s, got, err, m)
		}
	}
}

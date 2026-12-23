package instrument

import (
	"errors"
	"testing"
)

func TestLiquidityPolicyRoundTripAndDefaults(t *testing.T) {
	if got := DefaultLiquidityPolicy(MarketKRXETF); got != LiquidityETFLP {
		t.Fatalf("DefaultLiquidityPolicy(KRXETF) = %v, want LiquidityETFLP", got)
	}
	for _, m := range []Market{MarketKRXKOSPI, MarketKRXKOSDAQ, MarketUS, Market(0)} {
		if got := DefaultLiquidityPolicy(m); got != LiquidityVolumeCap {
			t.Fatalf("DefaultLiquidityPolicy(%v) = %v, want LiquidityVolumeCap", m, got)
		}
	}
	if got := FormatLiquidityPolicy(LiquidityVolumeCap); got != "" {
		t.Fatalf("FormatLiquidityPolicy(LiquidityVolumeCap) = %q, want empty", got)
	}
	if got := FormatLiquidityPolicy(LiquidityETFLP); got != "etf_lp" {
		t.Fatalf("FormatLiquidityPolicy(LiquidityETFLP) = %q, want etf_lp", got)
	}
	for _, tc := range []struct {
		raw  string
		want LiquidityPolicy
	}{
		{"", LiquidityVolumeCap},
		{"volume_cap", LiquidityVolumeCap},
		{" etf_lp ", LiquidityETFLP},
		{"etf_lp", LiquidityETFLP},
	} {
		got, err := ParseLiquidityPolicy(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("ParseLiquidityPolicy(%q) = (%v, %v), want (%v, nil)", tc.raw, got, err, tc.want)
		}
	}
	if _, err := ParseLiquidityPolicy("unlimited"); !errors.Is(err, ErrInvalidLiquidityPolicy) {
		t.Fatalf("expected ErrInvalidLiquidityPolicy, got %v", err)
	}
	if err := LiquidityPolicy(99).Validate(); !errors.Is(err, ErrInvalidLiquidityPolicy) {
		t.Fatalf("expected ErrInvalidLiquidityPolicy for 99, got %v", err)
	}
}

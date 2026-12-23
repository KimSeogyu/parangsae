package instrument

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestCryptoMarketsFormattingParsingAndSchedules(t *testing.T) {
	for _, m := range []Market{MarketCryptoSpot, MarketCryptoPerp} {
		if IsKRXExchangeMarket(m) {
			t.Fatalf("IsKRXExchangeMarket(%v) = true, want false", m)
		}
		if got := DefaultLiquidityPolicy(m); got != LiquidityVolumeCap {
			t.Fatalf("DefaultLiquidityPolicy(%v) = %v, want LiquidityVolumeCap", m, got)
		}
		if tax := KRXSellTaxBps(m, timeline.MakeDate(2024, time.June, 3)); tax.Int64() != 0 {
			t.Fatalf("KRXSellTaxBps(%v) = %d, want 0", m, tax.Int64())
		}
		s, err := FormatMarket(m)
		if err != nil {
			t.Fatalf("FormatMarket(%v) error: %v", m, err)
		}
		parsed, err := ParseMarket(s)
		if err != nil || parsed != m {
			t.Fatalf("ParseMarket(%q) = (%v, %v), want (%v, nil)", s, parsed, err, m)
		}
	}

	if err := DefaultCryptoSpotSchedule().Validate(); err != nil {
		t.Fatalf("DefaultCryptoSpotSchedule().Validate() error: %v", err)
	}
	if err := DefaultCryptoPerpSchedule().Validate(); err != nil {
		t.Fatalf("DefaultCryptoPerpSchedule().Validate() error: %v", err)
	}
	if _, err := FormatMarket(Market(99)); !errors.Is(err, ErrInvalidMarket) {
		t.Fatalf("expected ErrInvalidMarket for 99, got %v", err)
	}
	if _, err := ParseMarket("CRYPTO_OPTIONS"); !errors.Is(err, ErrInvalidMarket) {
		t.Fatalf("expected ErrInvalidMarket for unknown market, got %v", err)
	}
}

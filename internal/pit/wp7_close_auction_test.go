package pit

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp7Bar(t *testing.T, d timeline.Date, mkt instrument.Market, o, h, l, c, prev int64) MarketBar {
	t.Helper()
	px := func(won int64) fixed.Price {
		p, err := fixed.PriceFromInt(won)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	vol, err := fixed.QtyFromInt(1_000)
	if err != nil {
		t.Fatal(err)
	}
	bar := MarketBar{Date: d, Market: mkt, RawOpen: px(o), RawHigh: px(h), RawLow: px(l), RawClose: px(c), Volume: vol, VerifiedRaw: true}
	if prev > 0 {
		bar.PrevClose = px(prev)
	}
	return bar
}

func TestWP7ClosingAuctionLockUsesTickRoundedDailyLimits(t *testing.T) {
	d2024 := timeline.MakeDate(2024, time.June, 13)
	kospi, kosdaq, etf := instrument.MarketKRXKOSPI, instrument.MarketKRXKOSDAQ, instrument.MarketKRXETF
	cases := []struct {
		name     string
		bar      MarketBar
		buyWant  BarHygiene
		sellWant BarHygiene
	}{
		{"260970_close_at_limit_up_46850", wp7Bar(t, d2024, kosdaq, 37_900, 46_850, 37_450, 46_850, 36_050), HygieneLimitUpLock, HygieneOK},
		{"260970_close_one_tick_below_limit_up", wp7Bar(t, d2024, kosdaq, 37_900, 46_850, 37_450, 46_800, 36_050), HygieneOK, HygieneOK},
		{"010130_close_at_limit_down_1081000", wp7Bar(t, timeline.MakeDate(2024, time.October, 30), kospi, 1_486_000, 1_519_000, 1_081_000, 1_081_000, 1_543_000), HygieneOK, HygieneLimitDownLock},
		{"limit_down_width_truncated_on_base_tick_5760", wp7Bar(t, timeline.MakeDate(2023, time.January, 2), kospi, 4_500, 4_600, 4_040, 4_040, 5_760), HygieneOK, HygieneLimitDownLock},
		{"one_tick_above_limit_down_5760", wp7Bar(t, timeline.MakeDate(2023, time.January, 2), kospi, 4_500, 4_600, 4_040, 4_045, 5_760), HygieneOK, HygieneOK},
		{"limit_down_width_truncated_on_base_tick_2010", wp7Bar(t, d2024, kospi, 1_500, 1_600, 1_410, 1_410, 2_010), HygieneOK, HygieneLimitDownLock},
		{"one_tick_above_limit_down_2010", wp7Bar(t, d2024, kospi, 1_500, 1_600, 1_410, 1_411, 2_010), HygieneOK, HygieneOK},
		{"010130_close_one_tick_above_limit_down", wp7Bar(t, timeline.MakeDate(2024, time.October, 30), kospi, 1_486_000, 1_519_000, 1_081_000, 1_082_000, 1_543_000), HygieneOK, HygieneOK},
		{"limit_up_rounds_down_on_its_own_tick_band", wp7Bar(t, d2024, kospi, 15_500, 20_000, 15_500, 20_000, 15_400), HygieneLimitUpLock, HygieneOK},
		{"one_tick_below_band_crossing_limit_up", wp7Bar(t, d2024, kospi, 15_500, 19_990, 15_500, 19_990, 15_400), HygieneOK, HygieneOK},
		{"452260_one_won_tick_limit_up", wp7Bar(t, timeline.MakeDate(2023, time.December, 28), kospi, 1_046, 1_358, 1_046, 1_358, 1_045), HygieneLimitUpLock, HygieneOK},
		{"etf_five_won_tick_limit_up", wp7Bar(t, d2024, etf, 10_100, 13_000, 10_050, 13_000, 10_000), HygieneLimitUpLock, HygieneOK},
		{"etf_one_tick_below_limit_up", wp7Bar(t, d2024, etf, 10_100, 13_000, 10_050, 12_995, 10_000), HygieneOK, HygieneOK},
		{"pre_2015_band_is_15_percent", wp7Bar(t, timeline.MakeDate(2015, time.June, 12), kospi, 10_100, 11_500, 10_050, 11_500, 10_000), HygieneLimitUpLock, HygieneOK},
		{"post_2015_band_is_30_percent", wp7Bar(t, timeline.MakeDate(2015, time.June, 15), kospi, 10_100, 11_500, 10_050, 11_500, 10_000), HygieneOK, HygieneOK},
		{"missing_prev_close_close_at_high", wp7Bar(t, d2024, kospi, 10_000, 12_000, 9_000, 12_000, 0), HygieneMissingPrevClose, HygieneOK},
		{"missing_prev_close_close_at_low", wp7Bar(t, d2024, kospi, 10_000, 12_000, 9_000, 9_000, 0), HygieneOK, HygieneMissingPrevClose},
		{"missing_prev_close_close_inside_range", wp7Bar(t, d2024, kospi, 10_000, 12_000, 9_000, 11_000, 0), HygieneOK, HygieneOK},
		{"us_market_has_no_krx_band", wp7Bar(t, d2024, instrument.MarketUS, 100, 200, 100, 200, 100), HygieneOK, HygieneOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CheckKRXClosingAuctionLock(tc.bar, true); got != tc.buyWant {
				t.Fatalf("buy: got %s want %s", got, tc.buyWant)
			}
			if got := CheckKRXClosingAuctionLock(tc.bar, false); got != tc.sellWant {
				t.Fatalf("sell: got %s want %s", got, tc.sellWant)
			}
		})
	}
}

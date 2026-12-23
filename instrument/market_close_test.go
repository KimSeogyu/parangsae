package instrument

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/timeline"
)

func TestDailyBarCloseMicrosIsTheSessionEndOfEachMarket(t *testing.T) {
	winter := timeline.MakeDate(2024, time.January, 31)
	summer := timeline.MakeDate(2024, time.July, 2)
	cases := []struct {
		name   string
		market Market
		date   timeline.Date
		want   time.Time
	}{
		{"kospi", MarketKRXKOSPI, summer, time.Date(2024, time.July, 2, 6, 30, 0, 0, time.UTC)},
		{"kosdaq", MarketKRXKOSDAQ, summer, time.Date(2024, time.July, 2, 6, 30, 0, 0, time.UTC)},
		{"krx etf", MarketKRXETF, summer, time.Date(2024, time.July, 2, 6, 30, 0, 0, time.UTC)},
		{"us daylight time", MarketUS, summer, time.Date(2024, time.July, 2, 20, 0, 0, 0, time.UTC)},
		{"us standard time", MarketUS, winter, time.Date(2024, time.January, 31, 21, 0, 0, 0, time.UTC)},
		{"crypto spot", MarketCryptoSpot, summer, time.Date(2024, time.July, 2, 23, 59, 59, 999_999_000, time.UTC)},
		{"crypto perp month end", MarketCryptoPerp, winter, time.Date(2024, time.January, 31, 23, 59, 59, 999_999_000, time.UTC)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DailyBarCloseMicros(tc.date, tc.market); got != timeline.UtcMicros(tc.want.UnixMicro()) {
				t.Fatalf("DailyBarCloseMicros = %s, want %s", time.UnixMicro(int64(got)).UTC(), tc.want)
			}
		})
	}
}

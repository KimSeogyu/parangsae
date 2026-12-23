package instrument

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestDailyBarCloseFallsOnTheMarketDateItCloses(t *testing.T) {
	date := timeline.MakeDate(2024, time.July, 3)
	want := map[Market]time.Time{
		MarketKRXKOSPI:   time.Date(2024, time.July, 3, 6, 30, 0, 0, time.UTC),
		MarketKRXKOSDAQ:  time.Date(2024, time.July, 3, 6, 30, 0, 0, time.UTC),
		MarketKRXETF:     time.Date(2024, time.July, 3, 6, 30, 0, 0, time.UTC),
		MarketCryptoSpot: time.Date(2024, time.July, 3, 23, 59, 59, 999_999_000, time.UTC),
		MarketCryptoPerp: time.Date(2024, time.July, 3, 23, 59, 59, 999_999_000, time.UTC),
	}
	for m, at := range want {
		if got := DailyBarCloseMicros(date, m); got != timeline.UtcMicros(at.UnixMicro()) {
			t.Errorf("market %d closes at %d, want %s", m, got, at)
		}
	}
	for _, m := range []Market{MarketKRXKOSPI, MarketKRXKOSDAQ, MarketKRXETF, MarketUS, MarketCryptoSpot, MarketCryptoPerp} {
		if got := DateAt(DailyBarCloseMicros(date, m), m); got != date {
			t.Errorf("market %d close is dated %s, want %s", m, got.ISO(), date.ISO())
		}
	}
}

func TestDateAtUsesTheCalendarOfTheMarket(t *testing.T) {
	at := timeline.UtcMicros(time.Date(2024, time.January, 3, 1, 0, 0, 0, time.UTC).UnixMicro())
	for m, want := range map[Market]string{MarketUS: "2024-01-02", MarketCryptoSpot: "2024-01-03", MarketKRXETF: "2024-01-03"} {
		if got := DateAt(at, m).ISO(); got != want {
			t.Errorf("market %d at 01:00 UTC = %s, want %s", m, got, want)
		}
	}
	evening := timeline.UtcMicros(time.Date(2024, time.January, 3, 16, 0, 0, 0, time.UTC).UnixMicro())
	if got := DateAt(evening, MarketKRXKOSPI).ISO(); got != "2024-01-04" {
		t.Errorf("KRX at 16:00 UTC = %s, want 2024-01-04", got)
	}
}

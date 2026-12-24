package data

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

func klineCSV(open time.Time, span time.Duration, n int, unit time.Duration) string {
	var sb strings.Builder
	for i := range n {
		at := open.Add(time.Duration(i) * span)
		first, last := at.UnixNano()/int64(unit), at.Add(span-unit).UnixNano()/int64(unit)
		px := 100 + i
		fmt.Fprintf(&sb, "%d,%d,%d,%d,%d,10,%d,1000,1,1,1,0\n", first, px, px, px, px, last)
	}
	return sb.String()
}

func TestKlinesCarryTheIntervalAndStartOfTheirOpenAndCloseTime(t *testing.T) {
	open := time.Date(2024, time.March, 4, 0, 0, 0, 0, time.UTC)
	for span, interval := range map[time.Duration]instrument.BarInterval{
		time.Minute: instrument.Interval1M, 5 * time.Minute: instrument.Interval5M, 15 * time.Minute: instrument.Interval15M,
		time.Hour: instrument.Interval60M, 24 * time.Hour: instrument.Interval1D,
	} {
		for _, unit := range []time.Duration{time.Millisecond, time.Microsecond} {
			for _, market := range []instrument.Market{instrument.MarketCryptoSpot, instrument.MarketCryptoPerp} {
				stream, err := LoadBinanceVisionKlines(strings.NewReader(klineCSV(open, span, 3, unit)), "BTCUSDT", market)
				if err != nil {
					t.Fatalf("%s in %s: %v", span, unit, err)
				}
				for i, f := range facts(stream) {
					bar := f.Payload.(intpit.MarketBar)
					start := open.Add(time.Duration(i) * span)
					wantStart := timeline.UtcMicros(start.UnixMicro())
					if interval == instrument.Interval1D {
						wantStart = 0
					}
					wantAvail := timeline.UtcMicros(start.Add(span - unit).UnixMicro())
					if bar.Interval != interval || bar.BarStartUs != wantStart || f.TS.Available.Micros() != wantAvail || bar.Date.ISO() != start.Format(time.DateOnly) {
						t.Errorf("%s in %s, bar %d: interval %d start %d available %d date %s", span, unit, i, bar.Interval, bar.BarStartUs, f.TS.Available.Micros(), bar.Date.ISO())
					}
				}
			}
		}
	}
}

func TestKlinesOfUnsupportedLengthAreRefused(t *testing.T) {
	midnight := time.Date(2024, time.March, 4, 0, 0, 0, 0, time.UTC)
	for name, csv := range map[string]string{
		"3 minutes":            klineCSV(midnight, 3*time.Minute, 2, time.Millisecond),
		"30 minutes":           klineCSV(midnight, 30*time.Minute, 2, time.Millisecond),
		"4 hours":              klineCSV(midnight, 4*time.Hour, 2, time.Microsecond),
		"1 week":               klineCSV(midnight, 7*24*time.Hour, 2, time.Millisecond),
		"day of another zone":  klineCSV(midnight.Add(15*time.Hour), 24*time.Hour, 2, time.Millisecond),
		"close before open":    "1709514000000,1,1,1,1,1,1709510400000,1,1,1,1,0\n",
		"nanosecond open time": "1709510400000000000,1,1,1,1,1,1709513999999000000,1,1,1,1,0\n",
	} {
		if _, err := LoadBinanceVisionKlines(strings.NewReader(csv), "BTCUSDT", instrument.MarketCryptoSpot); !errors.Is(err, ErrInvalidCSV) {
			t.Errorf("%s: err = %v, want ErrInvalidCSV", name, err)
		}
	}
}

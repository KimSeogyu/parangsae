package data

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

func evenStamps(start time.Time, step time.Duration, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = start.Add(time.Duration(i) * step).Format(time.RFC3339)
	}
	return out
}

func TestEvenSpacingGivesIntradayBarsTheirIntervalAndStart(t *testing.T) {
	first := map[instrument.Market]string{
		instrument.MarketKRXKOSPI: "2024-01-02T09:00:00+09:00", instrument.MarketKRXKOSDAQ: "2024-01-02T09:00:00+09:00",
		instrument.MarketKRXETF: "2024-01-02T09:00:00+09:00", instrument.MarketUS: "2024-07-02T09:30:00-04:00",
		instrument.MarketCryptoSpot: "2024-01-02T00:00:00Z", instrument.MarketCryptoPerp: "2024-01-02T00:00:00Z",
	}
	steps := map[instrument.BarInterval]time.Duration{
		instrument.Interval1M: time.Minute, instrument.Interval5M: 5 * time.Minute,
		instrument.Interval15M: 15 * time.Minute, instrument.Interval60M: time.Hour,
	}
	for _, market := range everyMarket {
		for interval, step := range steps {
			t.Run(marketName(t, market)+"/"+step.String(), func(t *testing.T) {
				start, err := time.Parse(time.RFC3339, first[market])
				if err != nil {
					t.Fatal(err)
				}
				stream, err := LoadOHLCVCSV(strings.NewReader(dailyCSV(evenStamps(start, step, 4)...)), "005930", market)
				if err != nil {
					t.Fatal(err)
				}
				for i, f := range facts(stream) {
					bar := f.Payload.(intpit.MarketBar)
					wantStart := timeline.UtcMicros(start.Add(time.Duration(i) * step).UnixMicro())
					wantLast := wantStart + timeline.UtcMicros(step.Microseconds()) - 1
					if bar.Interval != interval || bar.BarStartUs != wantStart || f.TS.Available.Micros() != wantLast || f.TS.Event.Micros() != wantLast {
						t.Errorf("bar %d: interval %d start %d available %d, want %d, %d, %d", i, bar.Interval, bar.BarStartUs, f.TS.Available.Micros(), interval, wantStart, wantLast)
					}
				}
			})
		}
	}
}

func TestMissingBarsAndTheNightDoNotChangeTheInterval(t *testing.T) {
	csv := dailyCSV("2024-03-08 09:30", "2024-03-08 10:30", "2024-03-08 14:30", "2024-03-11 09:30", "2024-03-11 11:30")
	stream, err := LoadOHLCVCSV(strings.NewReader(csv), "SPY", instrument.MarketUS)
	if err != nil {
		t.Fatal(err)
	}
	for _, bar := range streamPayloads[intpit.MarketBar](stream) {
		if bar.Interval != instrument.Interval60M {
			t.Errorf("bar at %d has interval %d, want hourly", bar.BarStartUs, bar.Interval)
		}
	}
}

func TestLastCryptoBarOfTheDayKeepsItsDate(t *testing.T) {
	stream, err := LoadOHLCVCSV(strings.NewReader(dailyCSV("2024-01-02 22:00", "2024-01-02 23:00", "2024-01-03 00:00")), "BTCUSDT", instrument.MarketCryptoSpot)
	if err != nil {
		t.Fatal(err)
	}
	var dates []string
	for _, bar := range streamPayloads[intpit.MarketBar](stream) {
		dates = append(dates, bar.Date.ISO())
	}
	if got := strings.Join(dates, " "); got != "2024-01-02 2024-01-02 2024-01-03" {
		t.Fatalf("dates = %s", got)
	}
}

func TestKRXIntradayBarsTakeTheirDateFromSeoulNotFromTheWrittenZone(t *testing.T) {
	stream, err := LoadOHLCVCSV(strings.NewReader(dailyCSV("2024-01-01T23:58:00Z", "2024-01-01T23:59:00Z", "2024-01-02T00:00:00Z")), "005930", instrument.MarketKRXKOSPI)
	if err != nil {
		t.Fatal(err)
	}
	for i, bar := range streamPayloads[intpit.MarketBar](stream) {
		if bar.Date.ISO() != "2024-01-02" {
			t.Errorf("bar %d: date = %s, want 2024-01-02", i, bar.Date.ISO())
		}
	}
}

func TestIdenticalRowsAtTwoTimesOfADayAreNotOneDailyBar(t *testing.T) {
	const row = ",100,100,100,100,10\n"
	load := func(first, second string) (int, error) {
		csv := "date,open,high,low,close,volume\n" + first + row + second + row
		stream, err := LoadOHLCVCSV(strings.NewReader(csv), "SPY", instrument.MarketUS, WithInterval(instrument.Interval1D))
		if err != nil {
			return 0, err
		}
		return stream.Len(), nil
	}
	for _, second := range []string{"2024-01-02 00:00", "2024-01-02 09:30", "2024-01-02"} {
		if n, err := load("2024-01-02 16:00", second); !errors.Is(err, ErrInvalidCSV) {
			t.Errorf("16:00 and %q: %d bars, err = %v, want ErrInvalidCSV", second, n, err)
		}
	}
	for _, same := range []string{"2024-01-02 16:00", "2024-01-02T21:00:00Z"} {
		if n, err := load("2024-01-02 16:00", same); err != nil || n != 1 {
			t.Errorf("one row written twice, second as %q: %d bars, err = %v, want 1", same, n, err)
		}
	}
}

func TestIntradayPrevCloseIsTheLastCloseOfThePreviousDate(t *testing.T) {
	stream, err := LoadOHLCVCSV(strings.NewReader(dailyCSV("2024-01-02 14:00", "2024-01-02 15:00", "2024-01-03 09:00", "2024-01-03 10:00")), "005930", instrument.MarketKRXKOSPI)
	if err != nil {
		t.Fatal(err)
	}
	want := []int64{0, 0, 101_00000000, 101_00000000}
	for i, bar := range streamPayloads[intpit.MarketBar](stream) {
		if bar.PrevClose.Ticks() != want[i] {
			t.Errorf("bar %d: PrevClose = %d ticks, want %d", i, bar.PrevClose.Ticks(), want[i])
		}
	}
}

func TestSpacingThatDoesNotShowOneSupportedIntervalIsRefused(t *testing.T) {
	const twoSymbols = "symbol,date,open,high,low,close,volume\nA,2024-01-02 10:00,1,1,1,1,1\nA,2024-01-02 10:01,1,1,1,1,1\nB,2024-01-02 10:00,1,1,1,1,1\n"
	for name, csv := range map[string]string{
		"one timed bar":            dailyCSV("2024-01-02 09:30"),
		"2 minutes":                dailyCSV("2024-01-02 09:30", "2024-01-02 09:32", "2024-01-02 09:34"),
		"30 minutes":               dailyCSV("2024-01-02 09:30", "2024-01-02 10:00", "2024-01-02 10:30"),
		"4 hours":                  dailyCSV("2024-01-02 08:00", "2024-01-02 12:00", "2024-01-02 16:00"),
		"30 minutes over midnight": dailyCSV("2024-01-02 23:30", "2024-01-03 00:00"),
		"weekly":                   dailyCSV("2024-01-02 00:00", "2024-01-09 00:00", "2024-01-16 00:00"),
		"uneven minutes":           dailyCSV("2024-01-02 09:30", "2024-01-02 09:35", "2024-01-02 09:42"),
		"dates mixed with times":   dailyCSV("2024-01-02", "2024-01-03 09:30", "2024-01-03 10:30"),
		"dates mixed with closes":  dailyCSV("2024-01-02", "2024-01-03 16:00", "2024-01-04 16:00"),
		"second symbol has one":    twoSymbols,
		"symbols disagree":         twoSymbols + "B,2024-01-02 10:05,1,1,1,1,1\n",
	} {
		symbol := "SPY"
		if strings.HasPrefix(csv, "symbol") {
			symbol = ""
		}
		if _, err := LoadOHLCVCSV(strings.NewReader(csv), symbol, instrument.MarketUS); !errors.Is(err, ErrInvalidCSV) {
			t.Errorf("%s: err = %v, want ErrInvalidCSV", name, err)
		}
	}
}

func TestDeclaredIntervalReplacesTheSpacing(t *testing.T) {
	load := func(interval instrument.BarInterval, stamps ...string) ([]intpit.MarketBar, error) {
		stream, err := LoadOHLCVCSV(strings.NewReader(dailyCSV(stamps...)), "SPY", instrument.MarketUS, WithInterval(interval))
		if err != nil {
			return nil, err
		}
		return streamPayloads[intpit.MarketBar](stream), nil
	}
	for name, tc := range map[string]struct {
		interval instrument.BarInterval
		stamps   []string
	}{
		"one hourly bar":       {instrument.Interval60M, []string{"2024-01-02 09:30"}},
		"sparse minutes":       {instrument.Interval1M, []string{"2024-01-02 09:30", "2024-01-02 09:35", "2024-01-02 09:42"}},
		"one daily bar":        {instrument.Interval1D, []string{"2024-01-02 16:00"}},
		"daily bars of a week": {instrument.Interval1D, []string{"2024-01-02 00:00", "2024-01-09 00:00"}},
		"dates and a time":     {instrument.Interval1D, []string{"2024-01-02", "2024-01-03 16:00"}},
	} {
		bars, err := load(tc.interval, tc.stamps...)
		if err != nil || len(bars) != len(tc.stamps) || bars[0].Interval != tc.interval {
			t.Errorf("%s: bars = %+v, err = %v", name, bars, err)
		}
	}
	for name, tc := range map[string]struct {
		interval instrument.BarInterval
		stamps   []string
	}{
		"overlapping bars":        {instrument.Interval60M, []string{"2024-01-02 09:30", "2024-01-02 10:00"}},
		"intraday without a time": {instrument.Interval60M, []string{"2024-01-02"}},
		"two daily bars of a day": {instrument.Interval1D, []string{"2024-01-02 16:00", "2024-01-02 18:00"}},
		"unknown interval":        {instrument.BarInterval(9), []string{"2024-01-02 09:30"}},
	} {
		if _, err := load(tc.interval, tc.stamps...); !errors.Is(err, ErrInvalidCSV) {
			t.Errorf("%s: err = %v, want ErrInvalidCSV", name, err)
		}
	}
}

func TestYahooCSVSharesTheIntervalRules(t *testing.T) {
	csv := dailyCSV("2024-01-02 09:30", "2024-01-02 10:30") + "2024-01-02 11:00,null,null,null,null,null\n"
	stream, err := LoadYahooCSV(strings.NewReader(csv), "SPY", instrument.MarketUS)
	if err != nil {
		t.Fatal(err)
	}
	if bars := streamPayloads[intpit.MarketBar](stream); len(bars) != 2 || bars[1].Interval != instrument.Interval60M {
		t.Fatalf("bars = %+v, want two hourly bars", bars)
	}
	if _, err := LoadYahooCSV(strings.NewReader(csv), "SPY", instrument.MarketUS, WithInterval(instrument.Interval1D)); !errors.Is(err, ErrInvalidCSV) {
		t.Fatalf("hourly rows declared daily: err = %v, want ErrInvalidCSV", err)
	}
}

func TestPlainDailyBarsKeepTheirCanonicalBytes(t *testing.T) {
	const layout = `{"kind":"bar","date":"2024-07-02","event_ts":%[1]d,"available_ts":%[1]d,"received_ts":%[1]d,"symbol":"005930","market":"%[2]s","bar":{"raw_open":"100","raw_high":"110","raw_low":"90","raw_close":"105","prev_close":"%[3]s","volume":"1000","is_halted":false,"is_delisted":false,"verified_raw":true}}` + "\n"
	closes := map[instrument.Market]string{
		instrument.MarketKRXKOSPI: "T06:30:00Z", instrument.MarketKRXKOSDAQ: "T06:30:00Z", instrument.MarketKRXETF: "T06:30:00Z",
		instrument.MarketUS: "T20:00:00Z", instrument.MarketCryptoSpot: "T23:59:59.999999Z", instrument.MarketCryptoPerp: "T23:59:59.999999Z",
	}
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.csv"), filepath.Join(dir, "out.jsonl")
	if err := os.WriteFile(in, []byte("date,open,high,low,close,volume\n2024-07-02,100,110,90,105,1000\n2024-07-03,100,110,90,105,1000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, market := range everyMarket {
		if _, err := ImportOHLCVCSV(in, out, "005930", market); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		name := marketName(t, market)
		want := fmt.Sprintf(layout, utc(t, "2024-07-02"+closes[market]), name, "0") +
			strings.Replace(fmt.Sprintf(layout, utc(t, "2024-07-03"+closes[market]), name, "105"), "2024-07-02", "2024-07-03", 1)
		if string(got) != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
}

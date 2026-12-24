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

var everyMarket = []instrument.Market{
	instrument.MarketKRXKOSPI, instrument.MarketKRXKOSDAQ, instrument.MarketKRXETF,
	instrument.MarketUS, instrument.MarketCryptoSpot, instrument.MarketCryptoPerp,
}

func marketName(t *testing.T, m instrument.Market) string {
	t.Helper()
	name, err := instrument.FormatMarket(m)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func utc(t *testing.T, text string) timeline.UtcMicros {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatal(err)
	}
	return timeline.UtcMicros(at.UnixMicro())
}

func facts(stream *timeline.Stream) []timeline.Fact {
	lastAv, _ := stream.LastAvailable()
	var out []timeline.Fact
	for _, f := range stream.CausalSlice(timeline.NewDecisionTime(lastAv.Micros())) {
		out = append(out, f.Value())
	}
	return out
}

var instantLoaders = map[string]func(string, instrument.Market) (*timeline.Stream, error){
	"tick": func(stamp string, m instrument.Market) (*timeline.Stream, error) {
		return LoadTradeTicksCSV(strings.NewReader("timestamp,price,qty\n"+stamp+",100,1\n"), "005930", m)
	},
	"quote": func(stamp string, m instrument.Market) (*timeline.Stream, error) {
		return LoadQuotesL1CSV(strings.NewReader("timestamp,bid_price,bid_qty,ask_price,ask_qty\n"+stamp+",100,1,101,1\n"), "005930", m)
	},
	"book": func(stamp string, m instrument.Market) (*timeline.Stream, error) {
		line := fmt.Sprintf(`{"timestamp":%q,"is_snapshot":true,"sequence":1,"bids":[{"price":"100","qty":"1"}],"asks":[{"price":"101","qty":"1"}]}`, stamp)
		return LoadOrderBookL2JSONL(strings.NewReader(line), "005930", m)
	},
}

func TestTicksQuotesAndBooksKeepTheWrittenInstant(t *testing.T) {
	krx, us, spot, perp := instrument.MarketKRXKOSPI, instrument.MarketUS, instrument.MarketCryptoSpot, instrument.MarketCryptoPerp
	for _, tc := range []struct {
		market instrument.Market
		stamp  string
		want   string
	}{
		{krx, "2024-01-02 09:00:00", "2024-01-02T00:00:00Z"},
		{krx, "2024-01-02T09:00:00+09:00", "2024-01-02T00:00:00Z"},
		{krx, "2024-01-02T00:00:00Z", "2024-01-02T00:00:00Z"},
		{krx, "2024-01-02 15:20", "2024-01-02T06:20:00Z"},
		{krx, "2024-01-02 00:00:00", "2024-01-01T15:00:00Z"},
		{instrument.MarketKRXKOSDAQ, "2024-07-02 09:00:00.250", "2024-07-02T00:00:00.25Z"},
		{instrument.MarketKRXETF, "2024-01-02 09:00:00", "2024-01-02T00:00:00Z"},
		{us, "2024-01-02 09:30:00", "2024-01-02T14:30:00Z"},
		{us, "2024-07-02 09:30:00", "2024-07-02T13:30:00Z"},
		{us, "2024-01-02 00:00:00", "2024-01-02T05:00:00Z"},
		{us, "2024-01-02T09:30:00-05:00", "2024-01-02T14:30:00Z"},
		{us, "2024-01-02T00:00:00Z", "2024-01-02T00:00:00Z"},
		{us, "2024-03-08 16:00:00", "2024-03-08T21:00:00Z"},
		{us, "2024-03-10 00:00:00", "2024-03-10T05:00:00Z"},
		{us, "2024-03-10 01:59:59", "2024-03-10T06:59:59Z"},
		{us, "2024-03-10 03:00:00", "2024-03-10T07:00:00Z"},
		{us, "2024-03-11 16:00:00", "2024-03-11T20:00:00Z"},
		{us, "2024-11-01 16:00:00", "2024-11-01T20:00:00Z"},
		{us, "2024-11-03 00:59:59", "2024-11-03T04:59:59Z"},
		{us, "2024-11-03 02:00:00", "2024-11-03T07:00:00Z"},
		{us, "2024-11-04 16:00:00", "2024-11-04T21:00:00Z"},
		{us, "2006-04-03 09:30:00", "2006-04-03T13:30:00Z"},
		{us, "2006-10-30 09:30:00", "2006-10-30T14:30:00Z"},
		{spot, "2024-01-06 00:00:00", "2024-01-06T00:00:00Z"},
		{spot, "2024-01-06T00:00:00Z", "2024-01-06T00:00:00Z"},
		{krx, "2024-01-02T09:00:00", "2024-01-02T00:00:00Z"},
		{krx, "2024-01-02 09:00:00+09:00", "2024-01-02T00:00:00Z"},
		{us, "2024-01-02T09:30:00", "2024-01-02T14:30:00Z"},
		{us, "2024-07-02T09:30:00.250", "2024-07-02T13:30:00.25Z"},
		{us, "2024-01-02 09:30:00-05:00", "2024-01-02T14:30:00Z"},
		{us, "2024-01-02 14:30:00Z", "2024-01-02T14:30:00Z"},
		{us, "2099-12-31 09:30:00", "2099-12-31T14:30:00Z"},
		{spot, "2024-01-06T13:45", "2024-01-06T13:45:00Z"},
		{perp, "2024-01-06 13:45:00", "2024-01-06T13:45:00Z"},
		{perp, "1704499200000", "2024-01-06T00:00:00Z"},
	} {
		for name, load := range instantLoaders {
			stream, err := load(tc.stamp, tc.market)
			if err != nil {
				t.Errorf("%s %s %q: %v", name, marketName(t, tc.market), tc.stamp, err)
				continue
			}
			if got, want := facts(stream)[0].TS.Available.Micros(), utc(t, tc.want); got != want {
				t.Errorf("%s %s %q is available at %s, want %s", name, marketName(t, tc.market), tc.stamp,
					time.UnixMicro(int64(got)).UTC().Format(time.RFC3339Nano), tc.want)
			}
		}
	}
}

func TestTimesThatNameNoSingleInstantAreRefused(t *testing.T) {
	for name, load := range instantLoaders {
		for stamp, market := range map[string]instrument.Market{
			"2024-01-02":          instrument.MarketKRXKOSPI,
			"20240102":            instrument.MarketCryptoSpot,
			"2024-03-10 02:30:00": instrument.MarketUS,
			"2024-11-03 01:30:00": instrument.MarketUS,
			"2024-01-02 25:00:00": instrument.MarketUS,
			"2024-03-10T02:30:00": instrument.MarketUS,
		} {
			if _, err := load(stamp, market); !errors.Is(err, ErrInvalidCSV) {
				t.Errorf("%s %q: err = %v, want a refusal", name, stamp, err)
			}
		}
	}
	if _, err := instantLoaders["book"]("2024-01-02 09:30:00", 0); !errors.Is(err, instrument.ErrInvalidMarket) {
		t.Errorf("a zone-less book time without a market: err = %v, want ErrInvalidMarket", err)
	}
	if _, err := instantLoaders["book"]("2024-01-02T09:30:00-05:00", 0); err != nil {
		t.Errorf("a book time with an offset needs no market: %v", err)
	}
}

func TestImplausibleEpochsAreRefused(t *testing.T) {
	for _, epoch := range []string{
		"1709562600000000000", "93000", "1709562600", "1709562600000", "1709562600000000", "0", "-1709562600", "4102444800", "20240102093000", "9223372036854775807",
	} {
		plausible := strings.HasPrefix(epoch, "1709562600") && len(epoch) <= 16
		for name, load := range instantLoaders {
			stream, err := load(epoch, instrument.MarketUS)
			if !plausible {
				if !errors.Is(err, ErrInvalidCSV) {
					t.Errorf("%s epoch %s: err = %v, want a refusal", name, epoch, err)
				}
				continue
			}
			if err != nil || facts(stream)[0].TS.Available.Micros() != utc(t, "2024-03-04T14:30:00Z") {
				t.Errorf("%s epoch %s must be 2024-03-04 14:30Z, err = %v", name, epoch, err)
			}
		}
	}
	line := `{"timestamp_us":1709562600000,"is_snapshot":true,"sequence":1,"bids":[{"price":"100","qty":"1"}],"asks":[]}`
	if _, err := LoadOrderBookL2JSONL(strings.NewReader(line), "AAPL", instrument.MarketUS); !errors.Is(err, timeline.ErrInvalidTimestamp) {
		t.Errorf("milliseconds in timestamp_us: err = %v, want ErrInvalidTimestamp", err)
	}
}

func TestWrittenTimesFrom2100OnAreRefused(t *testing.T) {
	for _, stamp := range []string{"9999-12-31T00:00:00Z", "9999-12-31 23:59:59", "2100-01-01T00:00:00", "2100-01-01 09:30:00-05:00"} {
		for name, load := range instantLoaders {
			if _, err := load(stamp, instrument.MarketUS); !errors.Is(err, ErrInvalidCSV) || !errors.Is(err, timeline.ErrInvalidTimestamp) {
				t.Errorf("%s %q: err = %v, want ErrInvalidTimestamp", name, stamp, err)
			}
		}
	}
	for _, stamp := range []string{"9999-12-31", "9999-12-31 16:00:00"} {
		if _, err := LoadOHLCVCSV(strings.NewReader(dailyCSV("2024-01-02", stamp)), "SPY", instrument.MarketUS, WithInterval(instrument.Interval1D)); !errors.Is(err, timeline.ErrInvalidTimestamp) {
			t.Errorf("daily bar %q: err = %v, want ErrInvalidTimestamp", stamp, err)
		}
	}
}

func TestWrittenDailyStampsBefore1980Load(t *testing.T) {
	stream, err := LoadOHLCVCSV(strings.NewReader(dailyCSV("1975-01-02 16:00:00", "1975-01-03 16:00:00")), "SPY", instrument.MarketUS)
	if err != nil {
		t.Fatal(err)
	}
	if bars := streamPayloads[intpit.MarketBar](stream); len(bars) != 2 || bars[0].Date.ISO() != "1975-01-02" {
		t.Fatalf("bars = %+v, want the two sessions of 1975", bars)
	}
}

func TestOpeningBookSnapshotStaysBeforeItsFirstDelta(t *testing.T) {
	lines := `{"timestamp":"2024-01-02T09:00:00+09:00","is_snapshot":true,"sequence":1,"bids":[{"price":"70000","qty":"1"}],"asks":[{"price":"70100","qty":"1"}]}
{"timestamp":"2024-01-02T09:00:01+09:00","is_snapshot":false,"sequence":2,"bids":[{"price":"70000","qty":"2"}],"asks":[]}`
	stream, err := LoadOrderBookL2JSONL(strings.NewReader(lines), "005930", instrument.MarketKRXKOSPI)
	if err != nil {
		t.Fatal(err)
	}
	books := streamPayloads[intpit.OrderBookL2](stream)
	if len(books) != 2 || !books[0].IsSnapshot || books[1].Sequence != 2 {
		t.Fatalf("books = %+v, want the snapshot first", books)
	}
}

func dailyCSV(stamps ...string) string {
	var sb strings.Builder
	sb.WriteString("date,open,high,low,close,volume\n")
	for i, stamp := range stamps {
		px := 100 + i
		fmt.Fprintf(&sb, "%s,%d,%d,%d,%d,1000\n", stamp, px, px, px, px)
	}
	return sb.String()
}

func TestDailyBarsBecomeAvailableNoEarlierThanTheCloseOfTheirSession(t *testing.T) {
	for _, tc := range []struct {
		name    string
		markets []instrument.Market
		stamps  []string
		dates   []string
		avail   []string
	}{
		{"plain dates", everyMarket[:3], []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T06:30:00Z", "2024-01-03T06:30:00Z"}},
		{"local close", everyMarket[:3], []string{"2024-01-02 15:30", "2024-01-03 15:30"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T06:30:00Z", "2024-01-03T06:30:00Z"}},
		{"local midnight", everyMarket[:3], []string{"2024-01-02 00:00:00", "2024-01-03 00:00:00"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T06:30:00Z", "2024-01-03T06:30:00Z"}},
		{"midnight with offset", everyMarket[:3], []string{"2024-01-02T00:00:00+09:00", "2024-01-03T00:00:00+09:00"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T06:30:00Z", "2024-01-03T06:30:00Z"}},
		{"UTC midnight, the KRX open", everyMarket[:3], []string{"2024-01-02T00:00:00Z", "2024-01-03T00:00:00Z"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T06:30:00Z", "2024-01-03T06:30:00Z"}},
		{"epoch of local midnight", everyMarket[:3], []string{"1704121200", "1704207600"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T06:30:00Z", "2024-01-03T06:30:00Z"}},
		{"after the close", everyMarket[:3], []string{"2024-01-02 18:00", "2024-01-03 18:00"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T09:00:00Z", "2024-01-03T09:00:00Z"}},
		{"plain dates into summer time", everyMarket[3:4], []string{"2024-03-08", "2024-03-11"}, []string{"2024-03-08", "2024-03-11"}, []string{"2024-03-08T21:00:00Z", "2024-03-11T20:00:00Z"}},
		{"local midnight into summer time", everyMarket[3:4], []string{"2024-03-07 00:00:00", "2024-03-08 00:00:00", "2024-03-11 00:00:00"}, []string{"2024-03-07", "2024-03-08", "2024-03-11"}, []string{"2024-03-07T21:00:00Z", "2024-03-08T21:00:00Z", "2024-03-11T20:00:00Z"}},
		{"midnight with offset into winter time", everyMarket[3:4], []string{"2024-10-31T00:00:00-04:00", "2024-11-01T00:00:00-04:00", "2024-11-04T00:00:00-05:00"}, []string{"2024-10-31", "2024-11-01", "2024-11-04"}, []string{"2024-10-31T20:00:00Z", "2024-11-01T20:00:00Z", "2024-11-04T21:00:00Z"}},
		{"US open", everyMarket[3:4], []string{"2024-01-02 09:30:00", "2024-01-03 09:30:00"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T21:00:00Z", "2024-01-03T21:00:00Z"}},
		{"midnight with a space before the offset", everyMarket[3:4], []string{"2024-03-08 00:00:00-05:00", "2024-03-11 00:00:00-04:00", "2024-03-12 00:00:00-04:00"}, []string{"2024-03-08", "2024-03-11", "2024-03-12"}, []string{"2024-03-08T21:00:00Z", "2024-03-11T20:00:00Z", "2024-03-12T20:00:00Z"}},
		{"US last minute", everyMarket[3:4], []string{"2024-01-02 15:59", "2024-01-03 15:59"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T21:00:00Z", "2024-01-03T21:00:00Z"}},
		{"US close", everyMarket[3:4], []string{"2024-01-02 16:00", "2024-01-03 16:00"}, []string{"2024-01-02", "2024-01-03"}, []string{"2024-01-02T21:00:00Z", "2024-01-03T21:00:00Z"}},
		{"UTC days", everyMarket[4:], []string{"2024-01-06T00:00:00Z", "2024-01-07T00:00:00Z"}, []string{"2024-01-06", "2024-01-07"}, []string{"2024-01-06T23:59:59.999999Z", "2024-01-07T23:59:59.999999Z"}},
		{"epoch of UTC days", everyMarket[4:], []string{"1704499200", "1704585600"}, []string{"2024-01-06", "2024-01-07"}, []string{"2024-01-06T23:59:59.999999Z", "2024-01-07T23:59:59.999999Z"}},
		{"end of UTC days", everyMarket[4:], []string{"2024-01-06T23:59:59Z", "2024-01-07T23:59:59Z"}, []string{"2024-01-06", "2024-01-07"}, []string{"2024-01-06T23:59:59.999999Z", "2024-01-07T23:59:59.999999Z"}},
	} {
		for _, market := range tc.markets {
			t.Run(tc.name+"/"+marketName(t, market), func(t *testing.T) {
				stream, err := LoadOHLCVCSV(strings.NewReader(dailyCSV(tc.stamps...)), "005930", market)
				if err != nil {
					t.Fatal(err)
				}
				got := facts(stream)
				if len(got) != len(tc.dates) {
					t.Fatalf("loaded %d bars, want %d", len(got), len(tc.dates))
				}
				for i, f := range got {
					bar := f.Payload.(intpit.MarketBar)
					if bar.Date.ISO() != tc.dates[i] || f.TS.Available.Micros() != utc(t, tc.avail[i]) {
						t.Errorf("bar %d: date %s available at %s, want %s at %s", i, bar.Date.ISO(),
							time.UnixMicro(int64(f.TS.Available.Micros())).UTC().Format(time.RFC3339Nano), tc.dates[i], tc.avail[i])
					}
					if bar.Interval != instrument.Interval1D || bar.BarStartUs != 0 {
						t.Errorf("bar %d: interval %d start %d, want a plain daily bar", i, bar.Interval, bar.BarStartUs)
					}
				}
			})
		}
	}
}

func TestDailyStampsThatNameNoSessionAreRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		market instrument.Market
		stamps []string
	}{
		"UTC midnight is the previous evening in New York": {instrument.MarketUS, []string{"2024-01-02T00:00:00Z", "2024-01-03T00:00:00Z"}},
		"epoch of UTC midnight for a US bar":               {instrument.MarketUS, []string{"1704153600", "1704240000"}},
		"Seoul midnight for a US bar":                      {instrument.MarketUS, []string{"2024-01-03T00:00:00+09:00", "2024-01-04T00:00:00+09:00"}},
		"epoch of Seoul midnight for a US bar":             {instrument.MarketUS, []string{"1704207600", "1704294000"}},
		"Seoul midnight in UTC for a US bar":               {instrument.MarketUS, []string{"2024-07-02T15:00:00Z", "2024-07-03T15:00:00Z"}},
		"epoch of New York midnight for a KRX bar":         {instrument.MarketKRXKOSPI, []string{"1704171600", "1704258000"}},
		"middle of the US session":                         {instrument.MarketUS, []string{"2024-01-02 12:00:00", "2024-01-03 12:00:00"}},
		"before the US open":                               {instrument.MarketUS, []string{"2024-01-02 04:00:00", "2024-01-03 04:00:00"}},
		"before the KRX open":                              {instrument.MarketKRXETF, []string{"2024-01-02 08:00:00", "2024-01-03 08:00:00"}},
		"Seoul days of a crypto pair":                      {instrument.MarketCryptoSpot, []string{"2024-01-02T00:00:00+09:00", "2024-01-03T00:00:00+09:00"}},
		"middle of the UTC day":                            {instrument.MarketCryptoPerp, []string{"2024-01-02 15:00:00", "2024-01-03 15:00:00"}},
	} {
		if _, err := LoadOHLCVCSV(strings.NewReader(dailyCSV(tc.stamps...)), "005930", tc.market); !errors.Is(err, ErrInvalidCSV) {
			t.Errorf("%s: err = %v, want ErrInvalidCSV", name, err)
		}
	}
}

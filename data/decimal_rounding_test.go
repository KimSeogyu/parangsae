package data

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

func loadFlatPriceBar(price, volume string) (intpit.MarketBar, error) {
	csvText := fmt.Sprintf("date,open,high,low,close,volume\n2024-01-02,\"%s\",\"%s\",\"%s\",\"%s\",\"%s\"\n", price, price, price, price, volume)
	stream, err := LoadOHLCVCSV(strings.NewReader(csvText), "AAPL", instrument.MarketUS)
	if err != nil {
		return intpit.MarketBar{}, err
	}
	return streamPayloads[intpit.MarketBar](stream)[0], nil
}

func streamPayloads[T any](stream *timeline.Stream) []T {
	lastAv, _ := stream.LastAvailable()
	var out []T
	for _, f := range stream.CausalSlice(timeline.NewDecisionTime(lastAv.Micros())) {
		out = append(out, f.Value().Payload.(T))
	}
	return out
}

func TestImportedDecimalsRoundHalfAwayFromZeroInBothNotations(t *testing.T) {
	cases := []struct {
		text string
		want int64
	}{
		{"185.63999938", 185_63999938},
		{"765.719970703125", 765_71997070},
		{"185.63999938964844", 185_63999939},
		{"1.8563999938964844e2", 185_63999939},
		{"1.8563999938964844123456e+2", 185_63999939},
		{"18563999938964844E-14", 185_63999939},
		{"175.10000610351562", 175_10000610},
		{"1.7510000610351562e2", 175_10000610},
		{"0.123456785", 12345679},
		{"12.3456785e-2", 12345679},
		{"0.999999995", 1_00000000},
		{"0.000000005", 1},
		{"5e-9", 1},
		{"1.500000000000", 1_50000000},
		{"1.2e+06", 1_200_000_00000000},
		{"1,234.5", 1234_50000000},
		{"1,234,567.123456789", 1234567_12345679},
	}
	for _, tc := range cases {
		bar, err := loadFlatPriceBar(tc.text, "1000")
		if err != nil {
			t.Errorf("price %q: %v", tc.text, err)
			continue
		}
		if got := bar.RawClose.Ticks(); got != tc.want {
			t.Errorf("price %q = %d ticks, want %d", tc.text, got, tc.want)
		}
	}
}

func TestNegativeFundingRateRoundsAwayFromZero(t *testing.T) {
	csvText := strings.Join([]string{
		"calc_time,funding_interval_hours,last_funding_rate",
		"1704067200000,8,-0.000123455",
		"1704096000000,8,-1.23455e-4",
		"1704124800000,8,-0.000123454",
	}, "\n")
	stream, err := LoadBinanceVisionFunding(strings.NewReader(csvText), "BTCUSDT")
	if err != nil {
		t.Fatalf("LoadBinanceVisionFunding: %v", err)
	}
	want := []int64{-12346, -12346, -12345}
	for i, rec := range streamPayloads[intpit.SeriesRecord](stream) {
		if rec.Value != want[i] || rec.ScaleExp != -8 {
			t.Errorf("rate %d = %de%d, want %de-8", i, rec.Value, rec.ScaleExp, want[i])
		}
	}
}

func TestImportRejectsMalformedDecimals(t *testing.T) {
	for _, text := range []string{
		"1,5", "1.234,56", "1234,567", "12,34,567", ",100", "1,5e2", "1,23456e-2",
		"1.123456789x", "1.12345678.9", "1.12345678,9", "1.2.3e1", "1e", "e5", "1e19", "-", ".",
		"1.1234567 8", "1.        5", "1 2e-9", "1. e0", "1.123456\u00a08",
	} {
		bar, err := loadFlatPriceBar(text, "1000")
		if !errors.Is(err, fixed.ErrInvalidText) {
			t.Errorf("price %q = %d ticks, err %v; want ErrInvalidText", text, bar.RawClose.Ticks(), err)
		}
	}
}

func TestOrderBookJSONLRoundsFlatRecordsAndKeepsCanonicalRecordsExact(t *testing.T) {
	const flat = `{"symbol":"AAPL","timestamp_us":1704067200000000,"is_snapshot":true,"sequence":1,"bids":[{"price":"%s","qty":"1"}],"asks":[]}`
	const canonical = `{"kind":"order_book_l2","event_ts":1704067200000000,"available_ts":1704067200000000,"received_ts":1704067200000000,"symbol":"AAPL","order_book_l2":{"is_snapshot":true,"sequence":1,"bids":[{"price":"%s","qty":"1"}],"asks":[]}}`
	bidTicks := func(layout, price string) (int64, error) {
		stream, err := LoadOrderBookL2JSONL(strings.NewReader(fmt.Sprintf(layout, price)), "", instrument.MarketUS)
		if err != nil {
			return 0, err
		}
		return streamPayloads[intpit.OrderBookL2](stream)[0].Bids[0].Price.Ticks(), nil
	}
	for _, text := range []string{"100.123456789", "1.00123456789e2"} {
		if got, err := bidTicks(flat, text); err != nil || got != 100_12345679 {
			t.Errorf("flat price %q = %d ticks, err %v; want 10012345679", text, got, err)
		}
		if got, err := bidTicks(canonical, text); !errors.Is(err, fixed.ErrInvalidText) {
			t.Errorf("canonical price %q = %d ticks, err %v; want ErrInvalidText", text, got, err)
		}
	}
	if got, err := bidTicks(canonical, "100.12345679"); err != nil || got != 100_12345679 {
		t.Errorf("canonical price with 8 decimals = %d ticks, err %v; want 10012345679", got, err)
	}
}

func TestImportRejectsNonzeroQuantityThatWouldBecomeZero(t *testing.T) {
	for _, text := range []string{"0.000000004", "4e-9"} {
		if _, err := loadFlatPriceBar("100", text); !errors.Is(err, fixed.ErrInvalidText) {
			t.Errorf("volume %q: err %v, want ErrInvalidText", text, err)
		}
	}
	for _, text := range []string{"0", "0.0000000000", "0e5"} {
		bar, err := loadFlatPriceBar("100", text)
		if err != nil || !bar.Volume.IsZero() || !bar.IsHalted {
			t.Errorf("volume %q: bar %+v, err %v; want a halted zero-volume bar", text, bar, err)
		}
	}
}

func TestOversizedVolumeErrorNamesTheLimit(t *testing.T) {
	bar, err := loadFlatPriceBar("100", "92233720368.54775807")
	if err != nil || bar.Volume.Ticks() != 1<<63-1 {
		t.Fatalf("largest volume = %d ticks, err %v", bar.Volume.Ticks(), err)
	}
	for _, text := range []string{"100000000000", "1e14", "92233720368.547758075"} {
		_, err := loadFlatPriceBar("100", text)
		if !errors.Is(err, fixed.ErrOverflow) {
			t.Fatalf("volume %q: err %v, want ErrOverflow", text, err)
		}
		if msg := err.Error(); !strings.Contains(msg, text) || !strings.Contains(msg, "92233720368.54775807") {
			t.Errorf("volume %q: error %q does not name the value and the limit", text, msg)
		}
	}
}

func TestFetchYahooDailyAcceptsWidenedFloatPrices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"chart":{"result":[{
			"timestamp":[1704207600,1704294000],
			"indicators":{"quote":[{
				"open":[187.14999389648438,184.22000122070312],
				"high":[188.44000244140625,185.8800048828125],
				"low":[183.88999938964844,183.42999267578125],
				"close":[185.63999938964844,184.25],
				"volume":[82488700,58414500]
			}]}
		}],"error":null}}`))
	}))
	defer srv.Close()
	stream, err := FetchYahooDaily(context.Background(), YahooFetchConfig{
		Symbol: "AAPL", Market: instrument.MarketUS, BaseURL: srv.URL, Client: srv.Client(),
	})
	if err != nil {
		t.Fatalf("FetchYahooDaily: %v", err)
	}
	bars := streamPayloads[intpit.MarketBar](stream)
	if len(bars) != 2 {
		t.Fatalf("bars = %d, want 2", len(bars))
	}
	got := [4]int64{bars[0].RawOpen.Ticks(), bars[0].RawHigh.Ticks(), bars[0].RawLow.Ticks(), bars[0].RawClose.Ticks()}
	want := [4]int64{187_14999390, 188_44000244, 183_88999939, 185_63999939}
	if got != want {
		t.Fatalf("first bar ticks = %v, want %v", got, want)
	}
}

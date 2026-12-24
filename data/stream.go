// Package data provides zero-API-key market data loaders and canonical bitemporal JSONL writers.
//
// Loaders round the prices, quantities, and funding rates of CSV, Yahoo, and flat L2 JSONL input to
// 8 decimals, half away from zero, in both plain and exponent notation. They reject nonzero values
// that would round to zero, magnitudes above 92233720368.54775807, and commas that are not
// thousands separators. Canonical JSONL records are read exactly: a price or quantity with more
// than 8 decimals or in exponent notation is an error.
//
// Every loader reads a time of its input by the same rules:
//   - A date without a time of day, such as 2024-01-02, names a daily session of the market.
//   - A time without a zone, such as 2024-01-02 09:30:00, is the local time of the market: Korea Standard
//     Time for KRX markets, New York time with daylight saving for US, and UTC for crypto markets. A
//     time that New York skips or repeats when its clocks change is an error.
//   - A time with an offset, such as 2024-01-02T09:30:00-05:00, is that instant. In both forms a T or a
//     space separates the date from the time.
//   - An integer that is not a YYYYMMDD date is a Unix epoch in seconds, milliseconds or microseconds,
//     so 2024010209 is a second of the year 2034 and not an hour of 2024-01-02. An epoch before 1980
//     is an error, and so is one in nanoseconds.
//   - A date or time after the year 2099 is an error in every form.
package data

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/instrument"
	intforward "github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/timeline"
)

var (
	// ErrInvalidCSV indicates malformed CSV headers, rows, or OHLC values.
	ErrInvalidCSV = errors.New("data: invalid CSV input")

	// ErrFetchFailed indicates a network or API failure during remote data retrieval.
	ErrFetchFailed = errors.New("data: remote fetch failed")

	// ErrUnsupportedFormat indicates an unknown or unsupported data format or fact payload.
	ErrUnsupportedFormat = streamjsonl.ErrUnsupportedFormat
)

// WriteStreamJSONL encodes stream into canonical bitemporal JSONL lines at path. A bar of a KRX market
// whose symbol is not six digits or capital letters is an error, because no command could read it back.
func WriteStreamJSONL(path string, stream *timeline.Stream) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("%w: empty output path", ErrUnsupportedFormat)
	}
	if stream == nil {
		return fmt.Errorf("%w: nil stream", ErrUnsupportedFormat)
	}
	raw, err := streamjsonl.EncodeStream(stream)
	if err != nil {
		return err
	}
	return intforward.WriteFileAtomic(path, raw, 0o600)
}

func formatMarket(m instrument.Market) (string, error) {
	return instrument.FormatMarket(m)
}

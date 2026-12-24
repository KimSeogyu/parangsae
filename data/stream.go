// Package data provides zero-API-key market data loaders and reads and writes canonical bitemporal JSONL streams.
//
// Loaders round the prices, quantities, and funding rates of CSV, Yahoo, and flat L2 JSONL input to
// 8 decimals, half away from zero, in both plain and exponent notation. They reject nonzero values
// that would round to zero, magnitudes above 92233720368.54775807, and commas that are not
// thousands separators. Canonical JSONL records are read exactly: a price or quantity with more
// than 8 decimals or in exponent notation is an error.
//
// Every loader except LoadStreamJSONL, whose times are UTC microseconds, reads a time of its input by
// the same rules:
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
	"io"
	"strings"

	"github.com/KimSeogyu/parangsae/instrument"
	intforward "github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/timeline"
)

var (
	// ErrInvalidCSV indicates malformed CSV or JSONL input: headers, rows, records, or OHLC values.
	ErrInvalidCSV = errors.New("data: invalid CSV input")

	// ErrFetchFailed indicates a network or API failure during remote data retrieval.
	ErrFetchFailed = errors.New("data: remote fetch failed")

	// ErrUnsupportedFormat indicates an unknown or unsupported data format or fact payload.
	ErrUnsupportedFormat = streamjsonl.ErrUnsupportedFormat
)

// WriteStreamJSONL encodes stream into canonical bitemporal JSONL lines at path. A bar of a KRX market
// whose symbol is not six digits or capital letters is an error, because no command could read it back.
// So is a filing that LoadStreamJSONL has read, because the stream no longer holds its text. The
// provenance of a corporate action and the market of a fundamental or series are not written again.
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

// LoadStreamJSONL reads a stream in the canonical JSONL format, one record per line, which
// WriteStreamJSONL and the import and collect commands write. It reads every record kind: bars, trade
// ticks, L1 quotes, L2 books, series, fundamentals, filings, and corporate actions such as splits and
// cash dividends.
//
// The checks and the limit of 160 MiB per line are those of the command-line tool, and an error names
// the first bad line. The limit of 64 MiB for the whole input of the other loaders does not apply.
// Every line needs its date and, in UTC microseconds, event_ts, available_ts and received_ts. Empty
// input gives an empty stream. A filing whose core fields cannot be read is not an error: it stays in the
// stream as quarantined, and a court receipt counts it in provenance.quarantined_disclosures. The
// command-line tool also logs it.
//
// LoadStreamJSONL does not do what the court and compare commands add for their built-in strategies.
// It keeps facts from 2025-01-01 on, the sealed holdout period of this repository: set HoldoutStart
// in engine.Config to leave them out. It also does not refuse a stream that does not fit a strategy.
func LoadStreamJSONL(r io.Reader) (*timeline.Stream, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil reader", ErrInvalidCSV)
	}
	stream, _, err := streamjsonl.Decode(r)
	var readErr streamjsonl.ReadError
	if errors.As(err, &readErr) {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	return stream, nil
}

func formatMarket(m instrument.Market) (string, error) {
	return instrument.FormatMarket(m)
}

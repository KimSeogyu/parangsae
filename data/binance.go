package data

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intinst "github.com/KimSeogyu/parangsae/internal/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

// BinanceCSVKind selects the Binance Vision CSV schema to import.
type BinanceCSVKind uint8

const (
	// BinanceKlines selects Binance Vision spot or futures kline CSVs.
	BinanceKlines BinanceCSVKind = iota + 1

	// BinanceFunding selects Binance Vision perpetual funding-rate CSVs.
	BinanceFunding
)

// BinanceImportConfig configures importing a Binance Vision CSV file to canonical JSONL.
type BinanceImportConfig struct {
	// InputPath is the source Binance Vision CSV file path.
	InputPath string

	// OutputPath is the destination canonical JSONL file path.
	OutputPath string

	// Symbol is the trading pair symbol (e.g., BTCUSDT).
	Symbol string

	// Market is MarketCryptoSpot or MarketCryptoPerp. Any other value, zero included, is an error.
	Market instrument.Market

	// Kind selects BinanceKlines or BinanceFunding.
	Kind BinanceCSVKind
}

// LoadBinanceVisionKlines parses a Binance Vision kline CSV (13-digit ms or 16-digit us timestamps).
// The interval of a bar is the time from its open_time to its close_time and must be 1m, 5m, 15m, 1h or
// 1d. An intraday bar starts at open_time, a daily bar must start at 00:00 UTC, and both are available at
// close_time. The market must be MarketCryptoSpot or MarketCryptoPerp. As in LoadOHLCVCSV, a bar without
// volume counts as halted.
func LoadBinanceVisionKlines(r io.Reader, symbol string, market instrument.Market) (*timeline.Stream, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil reader", ErrInvalidCSV)
	}
	sym, err := validateSymbol(symbol)
	if err != nil {
		return nil, err
	}
	if err := requireCryptoMarket(market); err != nil {
		return nil, err
	}
	text, err := readBoundedText(r)
	if err != nil {
		return nil, err
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	rows, err := readBinanceKlineRows(cr, sym, market)
	if err != nil {
		return nil, err
	}
	return rowsToBarStream(rows)
}

// ImportBinanceVisionCSV loads a Binance Vision CSV file and writes a canonical JSONL stream.
func ImportBinanceVisionCSV(cfg BinanceImportConfig) (*timeline.Stream, error) {
	if err := requireCryptoMarket(cfg.Market); err != nil {
		return nil, err
	}
	f, err := os.Open(cfg.InputPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var stream *timeline.Stream
	switch cfg.Kind {
	case BinanceKlines:
		stream, err = LoadBinanceVisionKlines(f, cfg.Symbol, cfg.Market)
	case BinanceFunding:
		stream, err = LoadBinanceVisionFunding(f, cfg.Symbol)
	default:
		return nil, fmt.Errorf("%w: binance kind %d", ErrUnsupportedFormat, cfg.Kind)
	}
	if err != nil {
		return nil, err
	}
	if err := WriteStreamJSONL(cfg.OutputPath, stream); err != nil {
		return nil, err
	}
	return stream, nil
}

func requireCryptoMarket(m instrument.Market) error {
	if isCryptoMarket(m) {
		return nil
	}
	return fmt.Errorf("%w: a Binance file needs CRYPTO_SPOT or CRYPTO_PERP", instrument.ErrInvalidMarket)
}

func readBinanceKlineRows(cr *csv.Reader, sym string, market instrument.Market) ([]parsedBarRow, error) {
	var rows []parsedBarRow
	lineNo := 0
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		lineNo++
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		if isBlankRecord(rec) {
			continue
		}
		if lineNo == 1 && strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(rec[0], "\uFEFF")), "open_time") {
			continue
		}
		row, err := parseBinanceKlineRow(rec, sym, market)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no kline rows found", ErrInvalidCSV)
	}
	return rows, nil
}

func parseBinanceKlineRow(rec []string, sym string, market instrument.Market) (parsedBarRow, error) {
	if len(rec) < 7 {
		return parsedBarRow{}, fmt.Errorf("expected at least 7 kline columns, got %d", len(rec))
	}
	openUs, err := parseEpochCell(rec[0])
	if err != nil {
		return parsedBarRow{}, fmt.Errorf("open_time: %w", err)
	}
	closeUs, err := parseEpochCell(rec[6])
	if err != nil {
		return parsedBarRow{}, fmt.Errorf("close_time: %w", err)
	}
	interval, err := klineInterval(openUs, closeUs)
	if err != nil {
		return parsedBarRow{}, err
	}
	var prices [4]fixed.Price
	for i := range 4 {
		p, err := parsePriceDecimal(rec[i+1])
		if err != nil {
			return parsedBarRow{}, err
		}
		prices[i] = p
	}
	vol, err := parseQtyDecimal(rec[5])
	if err != nil {
		return parsedBarRow{}, err
	}
	dt := intinst.DateAt(closeUs, market)
	halted := prices[0].IsZero() || vol.IsZero()
	bar := intpit.MarketBar{
		Date:        dt,
		Symbol:      sym,
		Market:      market,
		Interval:    interval,
		RawOpen:     prices[0],
		RawHigh:     prices[1],
		RawLow:      prices[2],
		RawClose:    prices[3],
		Volume:      vol,
		IsHalted:    halted,
		VerifiedRaw: !halted,
	}
	if !isValidBarOHLC(bar) {
		return parsedBarRow{}, fmt.Errorf("invalid OHLC bounds on %s", dt.ISO())
	}
	if interval != instrument.Interval1D {
		bar.BarStartUs = openUs
	}
	return parsedBarRow{ts: closeUs, bar: bar}, nil
}

func klineInterval(openUs, closeUs timeline.UtcMicros) (instrument.BarInterval, error) {
	for _, lastUnit := range []timeline.UtcMicros{1, timeline.UtcMicros(microsPerMilli)} {
		interval, ok := intervalOfSpan(closeUs - openUs + lastUnit)
		if !ok {
			continue
		}
		if interval == instrument.Interval1D && !isLocalMidnight(openUs, instrument.MarketCryptoSpot) {
			return 0, fmt.Errorf("daily kline with open_time %d does not start at 00:00 UTC", openUs)
		}
		return interval, nil
	}
	return 0, fmt.Errorf("open_time (%d) to close_time (%d) is no supported interval: %s", openUs, closeUs, supportedIntervals)
}

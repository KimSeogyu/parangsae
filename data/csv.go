package data

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

type ohlcvCols struct {
	date      int
	open      int
	high      int
	low       int
	close     int
	volume    int
	prevClose int
	symbol    int
	maxCol    int
}

type csvLoadOpts struct {
	cols         ohlcvCols
	defaultSym   string
	market       instrument.Market
	skipNullRows bool
}

type rowValues struct {
	prices    [4]fixed.Price
	volume    fixed.Qty
	prevClose fixed.Price
}

type parsedBarRow struct {
	ts  timeline.UtcMicros
	bar intpit.MarketBar
}

// LoadOHLCVCSV parses an OHLCV CSV stream into a causal bitemporal Stream.
func LoadOHLCVCSV(r io.Reader, symbol string, market instrument.Market) (*timeline.Stream, error) {
	return loadOHLCVCSVWithOptions(r, symbol, market, false)
}

// ImportOHLCVCSV loads an OHLCV CSV file and writes a canonical bitemporal JSONL stream to outputPath.
func ImportOHLCVCSV(inputPath, outputPath, symbol string, market instrument.Market) (*timeline.Stream, error) {
	f, err := os.Open(inputPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	stream, err := LoadOHLCVCSV(f, symbol, market)
	if err != nil {
		return nil, err
	}
	if err := WriteStreamJSONL(outputPath, stream); err != nil {
		return nil, err
	}
	return stream, nil
}

func loadOHLCVCSVWithOptions(r io.Reader, symbol string, market instrument.Market, skipNullRows bool) (*timeline.Stream, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil reader", ErrInvalidCSV)
	}
	if err := validateMarket(market); err != nil {
		return nil, err
	}
	defaultSym := strings.TrimSpace(symbol)
	if defaultSym != "" {
		var err error
		defaultSym, err = validateSymbol(defaultSym)
		if err != nil {
			return nil, err
		}
	}
	text, err := readBoundedText(r)
	if err != nil {
		return nil, err
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("%w: header: %w", ErrInvalidCSV, err)
	}
	cols, err := parseOHLCVHeader(header)
	if err != nil {
		return nil, err
	}
	if defaultSym == "" && cols.symbol < 0 {
		return nil, fmt.Errorf("%w: symbol required when CSV has no symbol column", ErrInvalidCSV)
	}
	rows, err := readOHLCVRows(cr, csvLoadOpts{
		cols:         cols,
		defaultSym:   defaultSym,
		market:       market,
		skipNullRows: skipNullRows,
	})
	if err != nil {
		return nil, err
	}
	return rowsToBarStream(rows)
}

func parseOHLCVHeader(header []string) (ohlcvCols, error) {
	c := ohlcvCols{
		date: -1, open: -1, high: -1, low: -1, close: -1, volume: -1,
		prevClose: -1, symbol: -1,
	}
	for idx, raw := range header {
		col := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF")))
		assignOHLCVCol(&c, col, idx)
	}
	req := []struct {
		name string
		idx  int
	}{
		{"date", c.date}, {"open", c.open}, {"high", c.high},
		{"low", c.low}, {"close", c.close}, {"volume", c.volume},
	}
	for _, r := range req {
		if r.idx < 0 {
			return ohlcvCols{}, fmt.Errorf("%w: missing required column %q", ErrInvalidCSV, r.name)
		}
		c.maxCol = max(c.maxCol, r.idx)
	}
	c.maxCol = max(c.maxCol, c.prevClose)
	c.maxCol = max(c.maxCol, c.symbol)
	return c, nil
}

func assignOHLCVCol(c *ohlcvCols, col string, idx int) {
	switch col {
	case "date", "timestamp", "time", "datetime", "일자":
		c.date = idx
	case "open", "시가":
		c.open = idx
	case "high", "고가":
		c.high = idx
	case "low", "저가":
		c.low = idx
	case "close", "종가":
		c.close = idx
	case "volume", "거래량":
		c.volume = idx
	case "prev_close", "prevclose":
		c.prevClose = idx
	case "symbol", "ticker":
		c.symbol = idx
	}
}

func isBlankRecord(rec []string) bool {
	for _, cell := range rec {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}

func hasNullOHLCVCell(rec []string, cols ohlcvCols) bool {
	idxs := [5]int{cols.open, cols.high, cols.low, cols.close, cols.volume}
	for _, idx := range idxs {
		if strings.EqualFold(strings.TrimSpace(rec[idx]), "null") {
			return true
		}
	}
	return false
}

func readOHLCVRows(cr *csv.Reader, opts csvLoadOpts) ([]parsedBarRow, error) {
	var rows []parsedBarRow
	lineNo := 1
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
		if len(rec) <= opts.cols.maxCol {
			return nil, fmt.Errorf("%w: line %d: expected %d columns, got %d", ErrInvalidCSV, lineNo, opts.cols.maxCol+1, len(rec))
		}
		if opts.skipNullRows && hasNullOHLCVCell(rec, opts.cols) {
			continue
		}
		row, err := parseOHLCVRow(rec, opts.cols, opts.defaultSym, opts.market)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no OHLCV rows found", ErrInvalidCSV)
	}
	return rows, nil
}

func parseOHLCVRow(rec []string, cols ohlcvCols, defaultSym string, market instrument.Market) (parsedBarRow, error) {
	sym, err := resolveRowSymbol(rec, cols.symbol, defaultSym)
	if err != nil {
		return parsedBarRow{}, err
	}
	dt, tsUs, err := parseBarTimestamp(rec[cols.date], market)
	if err != nil {
		return parsedBarRow{}, err
	}
	vals, err := parseRowPricesAndVol(rec, cols)
	if err != nil {
		return parsedBarRow{}, err
	}
	halted := vals.prices[0].IsZero() || vals.volume.IsZero()
	bar := intpit.MarketBar{
		Date:        dt,
		Symbol:      sym,
		Market:      market,
		BarStartUs:  tsUs,
		RawOpen:     vals.prices[0],
		RawHigh:     vals.prices[1],
		RawLow:      vals.prices[2],
		RawClose:    vals.prices[3],
		PrevClose:   vals.prevClose,
		Volume:      vals.volume,
		IsHalted:    halted,
		VerifiedRaw: !halted,
	}
	if !isValidBarOHLC(bar) {
		return parsedBarRow{}, fmt.Errorf("invalid OHLC bounds for %s on %s", sym, dt.ISO())
	}
	return parsedBarRow{ts: tsUs, bar: bar}, nil
}

func resolveRowSymbol(rec []string, symCol int, defaultSym string) (string, error) {
	if symCol < 0 {
		return defaultSym, nil
	}
	cell := strings.TrimSpace(rec[symCol])
	if cell == "" {
		if defaultSym == "" {
			return "", fmt.Errorf("empty symbol column")
		}
		return defaultSym, nil
	}
	sym, err := validateSymbol(cell)
	if err != nil {
		return "", err
	}
	if defaultSym != "" && sym != defaultSym {
		return "", fmt.Errorf("row symbol %q mismatches %q", sym, defaultSym)
	}
	return sym, nil
}

func parseRowPricesAndVol(rec []string, cols ohlcvCols) (rowValues, error) {
	var out rowValues
	idx := [4]int{cols.open, cols.high, cols.low, cols.close}
	for i, c := range idx {
		p, err := parsePriceDecimal(rec[c])
		if err != nil {
			return rowValues{}, err
		}
		out.prices[i] = p
	}
	vol, err := parseQtyDecimal(rec[cols.volume])
	if err != nil {
		return rowValues{}, err
	}
	out.volume = vol
	if cols.prevClose >= 0 && strings.TrimSpace(rec[cols.prevClose]) != "" {
		prev, err := parsePriceDecimal(rec[cols.prevClose])
		if err != nil {
			return rowValues{}, err
		}
		out.prevClose = prev
	}
	return out, nil
}

func rowsToBarStream(rows []parsedBarRow) (*timeline.Stream, error) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].ts != rows[j].ts {
			return rows[i].ts < rows[j].ts
		}
		return rows[i].bar.Symbol < rows[j].bar.Symbol
	})
	bars := make([]intpit.MarketBar, 0, len(rows))
	for i, r := range rows {
		if i > 0 && rows[i-1].ts == r.ts && rows[i-1].bar.Symbol == r.bar.Symbol {
			if rows[i-1].bar != r.bar {
				return nil, fmt.Errorf("%w: conflicting duplicate bar for %s on %s", ErrInvalidCSV, r.bar.Symbol, r.bar.Date.ISO())
			}
			continue
		}
		bars = append(bars, r.bar)
	}
	return buildBarFactsStream(bars)
}

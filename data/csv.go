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
	cols             ohlcvCols
	defaultSym       string
	market           instrument.Market
	skipNullRows     bool
	interval         instrument.BarInterval
	intervalDeclared bool
}

type rowValues struct {
	prices    [4]fixed.Price
	volume    fixed.Qty
	prevClose fixed.Price
}

type parsedBarRow struct {
	ts      timeline.UtcMicros
	stampUs timeline.UtcMicros
	bar     intpit.MarketBar
}

type barKey struct {
	symbol  string
	day     timeline.Date
	startUs timeline.UtcMicros
}

// LoadOHLCVCSV parses an OHLCV CSV stream into a causal bitemporal Stream.
//
// The time column follows the package rules. A file holds bars of one interval:
//   - Rows without a time of day are daily bars, each available at the close of its session.
//   - In a file of timed rows, the spacing decides. Each symbol must have rows on consecutive days
//     (daily bars) or evenly spaced rows 1, 5, 15 or 60 minutes apart (intraday bars). Any other
//     spacing, one row for a symbol, and a mix of both forms are errors unless WithInterval is given.
//   - A timed daily bar must be stamped at local midnight, at the exact open of its session, or from
//     the last minute before the close (16:00 for US, 15:30 for KRX, the end of the UTC day for crypto)
//     on. It is available at that close, or at the stamp when that is later. Two rows of one symbol
//     with different times on one date are an error, not one bar. An epoch at midnight in a zone where
//     that falls after the close, such as London in summer for US bars, reads as the evening before.
//   - The time of an intraday bar is its start. The bar is available in its last microsecond, so an
//     order placed on it can fill on the bar that follows. Its PrevClose is the last close of the
//     previous date. Shift the times first when a source stamps the end of the bar.
//   - Without a prev_close column, PrevClose is zero on the first date of a symbol. A KRX bar that trades
//     at a single price then rejects orders as missing_prev_close, because it may be locked at a limit.
//   - A bar without volume counts as halted, also a minute in which nothing traded: no order fills on it,
//     and court refutes a run that ends holding a symbol whose last bar has no volume.
func LoadOHLCVCSV(r io.Reader, symbol string, market instrument.Market, opts ...CSVOption) (*timeline.Stream, error) {
	return loadBarCSV(r, symbol, newCSVLoadOpts(market, opts))
}

// ImportOHLCVCSV loads an OHLCV CSV file and writes a canonical bitemporal JSONL stream to outputPath.
// For a file that needs WithInterval, call LoadOHLCVCSV and WriteStreamJSONL.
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

func loadBarCSV(r io.Reader, symbol string, opts csvLoadOpts) (*timeline.Stream, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil reader", ErrInvalidCSV)
	}
	if err := validateMarket(opts.market); err != nil {
		return nil, err
	}
	var err error
	if opts.defaultSym, err = validateOptionalDefaultSymbol(symbol); err != nil {
		return nil, err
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
	opts.cols, err = parseOHLCVHeader(header)
	if err != nil {
		return nil, err
	}
	if opts.defaultSym == "" && opts.cols.symbol < 0 {
		return nil, fmt.Errorf("%w: symbol required when CSV has no symbol column", ErrInvalidCSV)
	}
	stamped, err := readOHLCVRows(cr, opts)
	if err != nil {
		return nil, err
	}
	rows, err := placeBars(stamped, opts)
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

func readOHLCVRows(cr *csv.Reader, opts csvLoadOpts) ([]stampedBar, error) {
	var rows []stampedBar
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
		row, err := parseOHLCVRow(rec, opts)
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

func parseOHLCVRow(rec []string, opts csvLoadOpts) (stampedBar, error) {
	sym, err := resolveRowSymbol(rec, opts.cols.symbol, opts.defaultSym)
	if err != nil {
		return stampedBar{}, err
	}
	stamp, err := parseRowStamp(rec[opts.cols.date], opts.market)
	if err != nil {
		return stampedBar{}, err
	}
	vals, err := parseRowPricesAndVol(rec, opts.cols)
	if err != nil {
		return stampedBar{}, err
	}
	halted := vals.prices[0].IsZero() || vals.volume.IsZero()
	bar := intpit.MarketBar{
		Symbol:      sym,
		Market:      opts.market,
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
		return stampedBar{}, fmt.Errorf("invalid OHLC bounds for %s on %s", sym, stamp.written.ISO())
	}
	return stampedBar{stamp: stamp, bar: bar}, nil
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
	first := make(map[barKey]parsedBarRow, len(rows))
	unique := make([]parsedBarRow, 0, len(rows))
	for _, r := range rows {
		key := barKey{symbol: r.bar.Symbol, day: r.bar.Date, startUs: r.bar.BarStartUs}
		if same, ok := first[key]; ok {
			if same != r {
				return nil, fmt.Errorf("%w: conflicting duplicate bar for %s on %s", ErrInvalidCSV, r.bar.Symbol, r.bar.Date.ISO())
			}
			continue
		}
		first[key] = r
		unique = append(unique, r)
	}
	return buildBarFactsStream(unique)
}

package data

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

type bookCSVInput struct {
	header []string
	rows   [][]string
	defSym string
}

func validateOptionalDefaultSymbol(symbol string) (string, error) {
	defSym := strings.TrimSpace(symbol)
	if defSym == "" {
		return "", nil
	}
	return validateSymbol(defSym)
}

func parseCSVBookRows(r io.Reader, symbol string, market instrument.Market) (bookCSVInput, error) {
	if r == nil {
		return bookCSVInput{}, fmt.Errorf("%w: nil reader", ErrInvalidCSV)
	}
	if err := validateMarket(market); err != nil {
		return bookCSVInput{}, err
	}
	defSym, err := validateOptionalDefaultSymbol(symbol)
	if err != nil {
		return bookCSVInput{}, err
	}
	text, err := readBoundedText(r)
	if err != nil {
		return bookCSVInput{}, err
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return bookCSVInput{}, fmt.Errorf("%w: header: %w", ErrInvalidCSV, err)
	}
	rows, err := cr.ReadAll()
	if err != nil {
		return bookCSVInput{}, fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	return bookCSVInput{header: header, rows: rows, defSym: defSym}, nil
}

type tradeTickCols struct {
	ts, price, qty, symbol, side, tradeID, maxCol int
}

func parseTradeTickHeader(header []string) (tradeTickCols, error) {
	c := tradeTickCols{ts: -1, price: -1, qty: -1, symbol: -1, side: -1, tradeID: -1}
	for i, raw := range header {
		switch strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))) {
		case "timestamp", "timestamp_us", "time", "datetime", "date":
			c.ts = i
		case "price":
			c.price = i
		case "qty", "size", "volume":
			c.qty = i
		case "symbol", "ticker":
			c.symbol = i
		case "side", "aggressor_side":
			c.side = i
		case "trade_id", "id":
			c.tradeID = i
		}
	}
	if c.ts < 0 || c.price < 0 || c.qty < 0 {
		return tradeTickCols{}, fmt.Errorf("%w: trade tick CSV requires timestamp, price, qty columns", ErrInvalidCSV)
	}
	c.maxCol = max(c.ts, max(c.price, max(c.qty, max(c.symbol, max(c.side, c.tradeID)))))
	return c, nil
}

type tradeTickRowSpec struct {
	cols   tradeTickCols
	defSym string
	market instrument.Market
}

// LoadTradeTicksCSV parses a trade-tick CSV stream into a causal bitemporal Stream. Times follow the
// package rules and are never moved, midnight included. A date without a time of day is an error.
func LoadTradeTicksCSV(r io.Reader, symbol string, market instrument.Market) (*timeline.Stream, error) {
	in, err := parseCSVBookRows(r, symbol, market)
	if err != nil {
		return nil, err
	}
	cols, err := parseTradeTickHeader(in.header)
	if err != nil {
		return nil, err
	}
	if in.defSym == "" && cols.symbol < 0 {
		return nil, fmt.Errorf("%w: symbol required when CSV has no symbol column", ErrInvalidCSV)
	}
	spec := tradeTickRowSpec{cols: cols, defSym: in.defSym, market: market}
	var facts []timeline.Fact
	for idx, rec := range in.rows {
		if isBlankRecord(rec) {
			continue
		}
		if len(rec) <= cols.maxCol {
			return nil, fmt.Errorf("%w: line %d: short row", ErrInvalidCSV, idx+2)
		}
		f, err := buildTradeTickFact(rec, spec, uint64(len(facts)+1))
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, idx+2, err)
		}
		facts = append(facts, f)
	}
	if len(facts) == 0 {
		return nil, fmt.Errorf("%w: no trade tick rows found", ErrInvalidCSV)
	}
	return timeline.NewStream(facts)
}

func buildTradeTickFact(rec []string, spec tradeTickRowSpec, seq uint64) (timeline.Fact, error) {
	sym, err := resolveRowSymbol(rec, spec.cols.symbol, spec.defSym)
	if err != nil {
		return timeline.Fact{}, err
	}
	tsUs, err := parseInstant(rec[spec.cols.ts], spec.market)
	if err != nil {
		return timeline.Fact{}, err
	}
	px, err := parsePriceDecimal(rec[spec.cols.price])
	if err != nil {
		return timeline.Fact{}, err
	}
	qty, err := parseQtyDecimal(rec[spec.cols.qty])
	if err != nil {
		return timeline.Fact{}, err
	}
	var side intpit.AggressorSide
	if spec.cols.side >= 0 {
		side, err = intpit.ParseAggressorSide(rec[spec.cols.side])
		if err != nil {
			return timeline.Fact{}, err
		}
	}
	var tradeID string
	if spec.cols.tradeID >= 0 {
		tradeID = strings.TrimSpace(rec[spec.cols.tradeID])
	}
	payload := intpit.TradeTick{
		Symbol: sym, Market: spec.market, Price: px, Qty: qty,
		AggressorSide: side, TradeID: tradeID, TimestampUs: tsUs,
	}
	if err := intpit.ValidateTradeTick(payload); err != nil {
		return timeline.Fact{}, err
	}
	return makeBookFact(bookFactMeta{ts: bookTimestamps(tsUs), seq: seq, sym: sym, kind: timeline.FactTradeTick}, payload), nil
}

// ImportTradeTicksCSV loads a trade-tick CSV file and writes canonical JSONL to outputPath.
func ImportTradeTicksCSV(inputPath, outputPath, symbol string, market instrument.Market) (*timeline.Stream, error) {
	f, err := os.Open(inputPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	stream, err := LoadTradeTicksCSV(f, symbol, market)
	if err != nil {
		return nil, err
	}
	if err := WriteStreamJSONL(outputPath, stream); err != nil {
		return nil, err
	}
	return stream, nil
}

type quoteL1Cols struct {
	ts, bidPx, bidQty, askPx, askQty, symbol, maxCol int
}

func parseQuoteL1Header(header []string) (quoteL1Cols, error) {
	c := quoteL1Cols{ts: -1, bidPx: -1, bidQty: -1, askPx: -1, askQty: -1, symbol: -1}
	for i, raw := range header {
		switch strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))) {
		case "timestamp", "timestamp_us", "time", "datetime", "date":
			c.ts = i
		case "bid_price", "bid":
			c.bidPx = i
		case "bid_qty", "bid_size":
			c.bidQty = i
		case "ask_price", "ask":
			c.askPx = i
		case "ask_qty", "ask_size":
			c.askQty = i
		case "symbol", "ticker":
			c.symbol = i
		}
	}
	if c.ts < 0 || (c.bidPx < 0 && c.askPx < 0) {
		return quoteL1Cols{}, fmt.Errorf("%w: quote L1 CSV requires timestamp and bid/ask columns", ErrInvalidCSV)
	}
	c.maxCol = max(c.ts, max(c.bidPx, max(c.bidQty, max(c.askPx, max(c.askQty, c.symbol)))))
	return c, nil
}

type quoteL1RowSpec struct {
	cols   quoteL1Cols
	defSym string
	market instrument.Market
}

// LoadQuotesL1CSV parses an L1 quote CSV stream into a causal bitemporal Stream. Times follow the
// package rules and are never moved, midnight included. A date without a time of day is an error.
func LoadQuotesL1CSV(r io.Reader, symbol string, market instrument.Market) (*timeline.Stream, error) {
	in, err := parseCSVBookRows(r, symbol, market)
	if err != nil {
		return nil, err
	}
	cols, err := parseQuoteL1Header(in.header)
	if err != nil {
		return nil, err
	}
	if in.defSym == "" && cols.symbol < 0 {
		return nil, fmt.Errorf("%w: symbol required when CSV has no symbol column", ErrInvalidCSV)
	}
	spec := quoteL1RowSpec{cols: cols, defSym: in.defSym, market: market}
	var facts []timeline.Fact
	for idx, rec := range in.rows {
		if isBlankRecord(rec) {
			continue
		}
		if len(rec) <= cols.maxCol {
			return nil, fmt.Errorf("%w: line %d: short row", ErrInvalidCSV, idx+2)
		}
		f, err := buildQuoteL1Fact(rec, spec, uint64(len(facts)+1))
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, idx+2, err)
		}
		facts = append(facts, f)
	}
	if len(facts) == 0 {
		return nil, fmt.Errorf("%w: no quote L1 rows found", ErrInvalidCSV)
	}
	return timeline.NewStream(facts)
}

func parseOptionalQuoteSide(rec []string, pxCol, qtyCol int) (fixed.Price, fixed.Qty, error) {
	var px fixed.Price
	var qty fixed.Qty
	if pxCol >= 0 && strings.TrimSpace(rec[pxCol]) != "" {
		var err error
		px, err = parsePriceDecimal(rec[pxCol])
		if err != nil {
			return fixed.Price{}, fixed.Qty{}, err
		}
	}
	if qtyCol >= 0 && strings.TrimSpace(rec[qtyCol]) != "" {
		var err error
		qty, err = parseQtyDecimal(rec[qtyCol])
		if err != nil {
			return fixed.Price{}, fixed.Qty{}, err
		}
	}
	return px, qty, nil
}

func buildQuoteL1Fact(rec []string, spec quoteL1RowSpec, seq uint64) (timeline.Fact, error) {
	sym, err := resolveRowSymbol(rec, spec.cols.symbol, spec.defSym)
	if err != nil {
		return timeline.Fact{}, err
	}
	tsUs, err := parseInstant(rec[spec.cols.ts], spec.market)
	if err != nil {
		return timeline.Fact{}, err
	}
	bidPx, bidQty, err := parseOptionalQuoteSide(rec, spec.cols.bidPx, spec.cols.bidQty)
	if err != nil {
		return timeline.Fact{}, err
	}
	askPx, askQty, err := parseOptionalQuoteSide(rec, spec.cols.askPx, spec.cols.askQty)
	if err != nil {
		return timeline.Fact{}, err
	}
	payload := intpit.QuoteL1{
		Symbol: sym, Market: spec.market,
		BidPrice: bidPx, BidQty: bidQty, AskPrice: askPx, AskQty: askQty,
		TimestampUs: tsUs,
	}
	if err := intpit.ValidateQuoteL1(payload); err != nil {
		return timeline.Fact{}, err
	}
	return makeBookFact(bookFactMeta{ts: bookTimestamps(tsUs), seq: seq, sym: sym, kind: timeline.FactQuoteL1}, payload), nil
}

// ImportQuotesL1CSV loads an L1 quote CSV file and writes canonical JSONL to outputPath.
func ImportQuotesL1CSV(inputPath, outputPath, symbol string, market instrument.Market) (*timeline.Stream, error) {
	f, err := os.Open(inputPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	stream, err := LoadQuotesL1CSV(f, symbol, market)
	if err != nil {
		return nil, err
	}
	if err := WriteStreamJSONL(outputPath, stream); err != nil {
		return nil, err
	}
	return stream, nil
}

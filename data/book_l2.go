package data

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

type bookLineDefaults struct {
	symbol string
	market instrument.Market
	seq    uint64
}

// LoadOrderBookL2JSONL parses L2 order book JSONL records (canonical StreamRecord or flat L2 JSON) into a causal Stream.
// The timestamp of a flat record follows the package rules and is never moved, midnight included. It is an
// error when it has no time of day, or neither a zone nor a market. The field timestamp_us is in microseconds.
func LoadOrderBookL2JSONL(r io.Reader, symbol string, market instrument.Market) (*timeline.Stream, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil reader", ErrInvalidCSV)
	}
	defSym, err := validateOptionalDefaultSymbol(symbol)
	if err != nil {
		return nil, err
	}
	if market != 0 {
		if err := validateMarket(market); err != nil {
			return nil, err
		}
	}
	bounded := &io.LimitedReader{R: r, N: maxImportBytes + 1}
	facts, err := scanBookJSONL(bounded, bookLineDefaults{symbol: defSym, market: market})
	if bounded.N == 0 {
		return nil, errInputTooLarge
	}
	if err != nil {
		return nil, err
	}
	if len(facts) == 0 {
		return nil, fmt.Errorf("%w: no order book JSONL records found", ErrInvalidCSV)
	}
	return timeline.NewStream(facts)
}

func scanBookJSONL(r io.Reader, def bookLineDefaults) ([]timeline.Fact, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	var facts []timeline.Fact
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		def.seq = uint64(len(facts) + 1)
		f, err := decodeBookJSONLLine(line, def)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		facts = append(facts, f)
	}
	return facts, sc.Err()
}

// ImportOrderBookL2JSONL reads an L2 JSONL file and writes canonical StreamRecord JSONL to outputPath.
func ImportOrderBookL2JSONL(inputPath, outputPath, symbol string, market instrument.Market) (*timeline.Stream, error) {
	f, err := os.Open(inputPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	stream, err := LoadOrderBookL2JSONL(f, symbol, market)
	if err != nil {
		return nil, err
	}
	if err := WriteStreamJSONL(outputPath, stream); err != nil {
		return nil, err
	}
	return stream, nil
}

func decodeBookJSONLLine(line []byte, def bookLineDefaults) (timeline.Fact, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var rec rawL2RecordJSON
	if err := dec.Decode(&rec); err != nil {
		return timeline.Fact{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return timeline.Fact{}, fmt.Errorf("unexpected trailing JSON data")
	}
	if rec.Kind != "" {
		return decodeCanonicalBookRecord(rec, def)
	}
	return decodeFlatL2Record(rec, def)
}

func resolveBookLineSymbolAndMarket(rec rawL2RecordJSON, def bookLineDefaults) (string, instrument.Market, error) {
	sym := strings.TrimSpace(rec.Symbol)
	if sym == "" {
		sym = def.symbol
	}
	sym, err := validateSymbol(sym)
	if err != nil {
		return "", 0, err
	}
	mkt := def.market
	if strings.TrimSpace(rec.Market) != "" {
		mkt, err = parseBookMarketName(rec.Market)
		if err != nil {
			return "", 0, err
		}
	}
	return sym, mkt, nil
}

func parseBookMarketName(raw string) (instrument.Market, error) {
	return instrument.ParseMarket(raw)
}

func decodeCanonicalBookRecord(rec rawL2RecordJSON, def bookLineDefaults) (timeline.Fact, error) {
	sym, mkt, err := resolveBookLineSymbolAndMarket(rec, def)
	if err != nil {
		return timeline.Fact{}, err
	}
	ts := timeline.Timestamps{Event: rec.EventTs, Available: rec.AvailableTs, Received: rec.ReceivedTs}
	if ts.Received.Micros() == 0 && ts.Available.Micros() > 0 {
		ts.Received = timeline.NewReceivedTs(ts.Available.Micros())
	}
	meta := bookFactMeta{ts: ts, seq: def.seq, sym: sym, mkt: mkt}
	switch rec.Kind {
	case "trade_tick":
		return canonicalTradeTickToFact(rec, meta)
	case "quote_l1":
		return canonicalQuoteL1ToFact(rec, meta)
	case "order_book_l2":
		return canonicalOrderBookL2ToFact(rec, meta)
	default:
		return timeline.Fact{}, fmt.Errorf("%w: unsupported book kind %q", ErrUnsupportedFormat, rec.Kind)
	}
}

func canonicalTradeTickToFact(rec rawL2RecordJSON, meta bookFactMeta) (timeline.Fact, error) {
	if rec.TradeTick == nil {
		return timeline.Fact{}, fmt.Errorf("missing trade_tick payload")
	}
	side, err := intpit.ParseAggressorSide(rec.TradeTick.AggressorSide)
	if err != nil {
		return timeline.Fact{}, err
	}
	tsUs := rec.TradeTick.TimestampUs
	if tsUs == 0 {
		tsUs = meta.ts.Event.Micros()
	}
	p := intpit.TradeTick{
		Symbol: meta.sym, Market: meta.mkt, Price: rec.TradeTick.Price, Qty: rec.TradeTick.Qty,
		AggressorSide: side, TradeID: rec.TradeTick.TradeID, TimestampUs: tsUs,
	}
	if err := intpit.ValidateTradeTick(p); err != nil {
		return timeline.Fact{}, err
	}
	meta.kind = timeline.FactTradeTick
	return makeBookFact(meta, p), nil
}

func canonicalQuoteL1ToFact(rec rawL2RecordJSON, meta bookFactMeta) (timeline.Fact, error) {
	if rec.QuoteL1 == nil {
		return timeline.Fact{}, fmt.Errorf("missing quote_l1 payload")
	}
	tsUs := rec.QuoteL1.TimestampUs
	if tsUs == 0 {
		tsUs = meta.ts.Event.Micros()
	}
	p := intpit.QuoteL1{
		Symbol: meta.sym, Market: meta.mkt,
		BidPrice: rec.QuoteL1.BidPrice, BidQty: rec.QuoteL1.BidQty,
		AskPrice: rec.QuoteL1.AskPrice, AskQty: rec.QuoteL1.AskQty,
		TimestampUs: tsUs,
	}
	if err := intpit.ValidateQuoteL1(p); err != nil {
		return timeline.Fact{}, err
	}
	meta.kind = timeline.FactQuoteL1
	return makeBookFact(meta, p), nil
}

func canonicalOrderBookL2ToFact(rec rawL2RecordJSON, meta bookFactMeta) (timeline.Fact, error) {
	if rec.OrderBookL2 == nil {
		return timeline.Fact{}, fmt.Errorf("missing order_book_l2 payload")
	}
	tsUs := rec.OrderBookL2.TimestampUs
	if tsUs == 0 {
		tsUs = meta.ts.Event.Micros()
	}
	p := intpit.OrderBookL2{
		Symbol: meta.sym, Market: meta.mkt,
		IsSnapshot: rec.OrderBookL2.IsSnapshot, Sequence: rec.OrderBookL2.Sequence,
		Bids: decodeStreamBookLevels(rec.OrderBookL2.Bids), Asks: decodeStreamBookLevels(rec.OrderBookL2.Asks),
		TimestampUs: tsUs,
	}
	if err := intpit.ValidateOrderBookL2(p); err != nil {
		return timeline.Fact{}, err
	}
	meta.kind = timeline.FactOrderBookL2
	return makeBookFact(meta, p), nil
}

func decodeStreamBookLevels(in []streamBookLevelJSON) []intpit.BookLevel {
	if len(in) == 0 {
		return nil
	}
	out := make([]intpit.BookLevel, len(in))
	for i, lv := range in {
		out[i] = intpit.BookLevel{Price: lv.Price, Qty: lv.Qty}
	}
	return out
}

func decodeRawBookLevels(in []rawBookLevelJSON) ([]intpit.BookLevel, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]intpit.BookLevel, len(in))
	for i, lv := range in {
		px, err := parsePriceDecimal(string(lv.Price))
		if err != nil {
			return nil, err
		}
		qty, err := parseQtyDecimal(string(lv.Qty))
		if err != nil {
			return nil, err
		}
		out[i] = intpit.BookLevel{Price: px, Qty: qty}
	}
	return out, nil
}

func decodeFlatL2Record(rec rawL2RecordJSON, def bookLineDefaults) (timeline.Fact, error) {
	sym, mkt, err := resolveBookLineSymbolAndMarket(rec, def)
	if err != nil {
		return timeline.Fact{}, err
	}
	tsUs := rec.TimestampUs
	if tsUs == 0 && strings.TrimSpace(rec.Timestamp) != "" {
		tsUs, err = parseInstant(rec.Timestamp, mkt)
		if err != nil {
			return timeline.Fact{}, err
		}
	} else if err := requirePlausibleEpoch(tsUs); err != nil {
		return timeline.Fact{}, err
	}
	bids, err := decodeRawBookLevels(rec.Bids)
	if err != nil {
		return timeline.Fact{}, err
	}
	asks, err := decodeRawBookLevels(rec.Asks)
	if err != nil {
		return timeline.Fact{}, err
	}
	p := intpit.OrderBookL2{
		Symbol: sym, Market: mkt, IsSnapshot: rec.IsSnapshot, Sequence: rec.Sequence,
		Bids: bids, Asks: asks, TimestampUs: tsUs,
	}
	if err := intpit.ValidateOrderBookL2(p); err != nil {
		return timeline.Fact{}, err
	}
	return makeBookFact(bookFactMeta{ts: bookTimestamps(tsUs), seq: def.seq, sym: sym, kind: timeline.FactOrderBookL2}, p), nil
}

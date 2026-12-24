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
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/timeline"
)

type bookLineDefaults struct {
	symbol string
	market instrument.Market
	seq    uint64
}

// LoadOrderBookL2JSONL parses order book JSONL into a causal Stream. A line is a flat L2 record or a canonical
// trade_tick, quote_l1 or order_book_l2 line. It accepts canonical lines that LoadStreamJSONL refuses: without
// received_ts it uses available_ts, and a date that is missing or differs from event_ts is not an error.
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

// ImportOrderBookL2JSONL reads an L2 JSONL file and writes a canonical JSONL stream to outputPath.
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
	key := streamjsonl.BookKey{Symbol: sym, Market: mkt, Event: ts.Event}
	meta := bookFactMeta{ts: ts, seq: def.seq, sym: sym}
	switch rec.Kind {
	case "trade_tick":
		if rec.TradeTick == nil {
			return timeline.Fact{}, fmt.Errorf("missing trade_tick payload")
		}
		meta.kind = timeline.FactTradeTick
		return observedBookFact(meta, key, rec.TradeTick.Observation)
	case "quote_l1":
		if rec.QuoteL1 == nil {
			return timeline.Fact{}, fmt.Errorf("missing quote_l1 payload")
		}
		meta.kind = timeline.FactQuoteL1
		return observedBookFact(meta, key, rec.QuoteL1.Observation)
	case "order_book_l2":
		if rec.OrderBookL2 == nil {
			return timeline.Fact{}, fmt.Errorf("missing order_book_l2 payload")
		}
		meta.kind = timeline.FactOrderBookL2
		return observedBookFact(meta, key, rec.OrderBookL2.Observation)
	default:
		return timeline.Fact{}, fmt.Errorf("%w: unsupported book kind %q", ErrUnsupportedFormat, rec.Kind)
	}
}

func observedBookFact[T any](meta bookFactMeta, key streamjsonl.BookKey, observe func(streamjsonl.BookKey) (T, error)) (timeline.Fact, error) {
	payload, err := observe(key)
	if err != nil {
		return timeline.Fact{}, err
	}
	return makeBookFact(meta, payload), nil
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

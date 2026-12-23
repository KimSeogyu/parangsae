package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type StreamTradeTick struct {
	Price         fixed.Price        `json:"price"`
	Qty           fixed.Qty          `json:"qty"`
	AggressorSide string             `json:"aggressor_side,omitempty"`
	TradeID       string             `json:"trade_id,omitempty"`
	TimestampUs   timeline.UtcMicros `json:"timestamp_us,omitempty"`
}

type StreamQuoteL1 struct {
	BidPrice    fixed.Price        `json:"bid_price,omitempty"`
	BidQty      fixed.Qty          `json:"bid_qty,omitempty"`
	AskPrice    fixed.Price        `json:"ask_price,omitempty"`
	AskQty      fixed.Qty          `json:"ask_qty,omitempty"`
	TimestampUs timeline.UtcMicros `json:"timestamp_us,omitempty"`
}

type StreamBookLevel struct {
	Price fixed.Price `json:"price"`
	Qty   fixed.Qty   `json:"qty"`
}

type StreamOrderBookL2 struct {
	IsSnapshot  bool               `json:"is_snapshot"`
	Sequence    uint64             `json:"sequence"`
	Bids        []StreamBookLevel  `json:"bids,omitempty"`
	Asks        []StreamBookLevel  `json:"asks,omitempty"`
	TimestampUs timeline.UtcMicros `json:"timestamp_us,omitempty"`
}

func validateBookRecordMeta(rec StreamRecord) (instrument.Market, error) {
	mkt, err := parseOptionalMarket(rec.Market)
	if err != nil {
		return 0, err
	}
	if err := validateOptionalSymbolForMarket(rec.Symbol, mkt); err != nil {
		return 0, err
	}
	if mkt == instrument.MarketUS {
		if timeline.DateFromNYMicros(rec.EventTs.Micros()) != rec.Date {
			return 0, fmt.Errorf("%s event_ts (%d) mismatches US date %s", rec.Kind, rec.EventTs.Micros(), rec.Date.ISO())
		}
		return mkt, nil
	}
	if timeline.DateFromKSTMicros(rec.EventTs.Micros()) != rec.Date {
		return 0, fmt.Errorf("%s event_ts (%d) mismatches KST date %s", rec.Kind, rec.EventTs.Micros(), rec.Date.ISO())
	}
	return mkt, nil
}

func tradeTickRecordToFact(rec StreamRecord, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.TradeTick == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"trade_tick\" requires only trade_tick payload")
	}
	mkt, err := validateBookRecordMeta(rec)
	if err != nil {
		return timeline.Fact{}, err
	}
	st := rec.TradeTick
	side, err := pit.ParseAggressorSide(st.AggressorSide)
	if err != nil {
		return timeline.Fact{}, err
	}
	tsUs := st.TimestampUs
	if tsUs == 0 {
		tsUs = rec.EventTs.Micros()
	}
	payload := pit.TradeTick{
		Symbol:        rec.Symbol,
		Market:        mkt,
		Price:         st.Price,
		Qty:           st.Qty,
		AggressorSide: side,
		TradeID:       st.TradeID,
		TimestampUs:   tsUs,
	}
	if err := pit.ValidateTradeTick(payload); err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Symbol: rec.Symbol, Kind: timeline.FactTradeTick, Payload: payload}, nil
}

func quoteL1RecordToFact(rec StreamRecord, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.QuoteL1 == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"quote_l1\" requires only quote_l1 payload")
	}
	mkt, err := validateBookRecordMeta(rec)
	if err != nil {
		return timeline.Fact{}, err
	}
	sq := rec.QuoteL1
	tsUs := sq.TimestampUs
	if tsUs == 0 {
		tsUs = rec.EventTs.Micros()
	}
	payload := pit.QuoteL1{
		Symbol:      rec.Symbol,
		Market:      mkt,
		BidPrice:    sq.BidPrice,
		BidQty:      sq.BidQty,
		AskPrice:    sq.AskPrice,
		AskQty:      sq.AskQty,
		TimestampUs: tsUs,
	}
	if err := pit.ValidateQuoteL1(payload); err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Symbol: rec.Symbol, Kind: timeline.FactQuoteL1, Payload: payload}, nil
}

func convertStreamBookLevels(levels []StreamBookLevel) []pit.BookLevel {
	if len(levels) == 0 {
		return nil
	}
	out := make([]pit.BookLevel, len(levels))
	for i, lv := range levels {
		out[i] = pit.BookLevel{Price: lv.Price, Qty: lv.Qty}
	}
	return out
}

func orderBookL2RecordToFact(rec StreamRecord, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.OrderBookL2 == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"order_book_l2\" requires only order_book_l2 payload")
	}
	mkt, err := validateBookRecordMeta(rec)
	if err != nil {
		return timeline.Fact{}, err
	}
	so := rec.OrderBookL2
	tsUs := so.TimestampUs
	if tsUs == 0 {
		tsUs = rec.EventTs.Micros()
	}
	payload := pit.OrderBookL2{
		Symbol:      rec.Symbol,
		Market:      mkt,
		IsSnapshot:  so.IsSnapshot,
		Sequence:    so.Sequence,
		Bids:        convertStreamBookLevels(so.Bids),
		Asks:        convertStreamBookLevels(so.Asks),
		TimestampUs: tsUs,
	}
	if err := pit.ValidateOrderBookL2(payload); err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Symbol: rec.Symbol, Kind: timeline.FactOrderBookL2, Payload: payload}, nil
}

func appendBoundedFrag(buf, frag []byte, maxBytes int) ([]byte, error) {
	if len(buf)+len(frag) > maxBytes {
		return nil, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
	}
	return append(buf, frag...), nil
}

func readBoundedJSONLLine(br *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if err == nil || errors.Is(err, io.EOF) {
			out, sizeErr := appendBoundedFrag(buf, frag, maxBytes)
			if sizeErr != nil {
				return nil, false, sizeErr
			}
			return out, errors.Is(err, io.EOF), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(buf)+len(frag) > maxBytes {
				return nil, false, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
			}
			buf = append(buf, frag...)
			continue
		}
		return nil, false, err
	}
}

type streamLineReader struct {
	br     *bufio.Reader
	lineNo int
}

type numberedLine struct {
	no  int
	raw []byte
}

func (lr *streamLineReader) nextLines() ([]numberedLine, bool, error) {
	var lines []numberedLine
	size := 0
	for size < streamDecodeWindowBytes {
		rawLine, atEOF, err := readBoundedJSONLLine(lr.br, maxStreamJSONLLineBytes)
		if err != nil {
			return lines, false, fmt.Errorf("line %d: %w", lr.lineNo+1, err)
		}
		if atEOF && len(rawLine) == 0 {
			return lines, false, nil
		}
		lr.lineNo++
		if line := bytes.TrimSpace(rawLine); len(line) != 0 {
			lines = append(lines, numberedLine{no: lr.lineNo, raw: line})
			size += len(line)
		}
		if atEOF {
			return lines, false, nil
		}
	}
	return lines, true, nil
}

func (lr *streamLineReader) nextWindow() ([]streamItem, bool, error) {
	lines, more, err := lr.nextLines()
	items := make([]streamItem, len(lines))
	for i, l := range lines {
		items[i].line, items[i].raw = l.no, l.raw
	}
	return items, more, err
}

func decodeStreamRecordLine(line []byte) (StreamRecord, error) {
	if rec, ok := decodePlainBarLine(line); ok {
		return rec, nil
	}
	return decodeStreamRecordJSON(line)
}

func decodeStreamRecordJSON(line []byte) (StreamRecord, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var rec StreamRecord
	if err := dec.Decode(&rec); err != nil {
		return StreamRecord{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return StreamRecord{}, errors.New("unexpected trailing JSON data")
	}
	return rec, nil
}

func DecodeStreamJSONL(r io.Reader) (*timeline.Stream, string, error) {
	h := sha256.New()
	lr := streamLineReader{br: bufio.NewReaderSize(io.TeeReader(r, h), 64*1024)}
	builder := newStreamFactBuilder()
	var facts []timeline.Fact
	for {
		window, more, readErr := lr.nextWindow()
		prepareStreamItems(window, true)
		var err error
		if facts, err = builder.commitWindow(facts, window); err != nil {
			return nil, "", err
		}
		if readErr != nil {
			return nil, "", readErr
		}
		if !more {
			break
		}
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		return nil, "", err
	}
	return stream, hex.EncodeToString(h.Sum(nil)), nil
}

func LoadStreamJSONL(path string) (*timeline.Stream, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = f.Close() }()
	return DecodeStreamJSONL(f)
}

package data

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intinst "github.com/KimSeogyu/parangsae/internal/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

type rawBookLevelJSON struct {
	Price jsonDecimalText `json:"price"`
	Qty   jsonDecimalText `json:"qty"`
}

type jsonDecimalText string

func (d *jsonDecimalText) UnmarshalJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*d = jsonDecimalText(s)
		return nil
	}
	*d = jsonDecimalText(string(trimmed))
	return nil
}

type rawL2RecordJSON struct {
	Kind        string                 `json:"kind,omitempty"`
	Date        timeline.Date          `json:"date,omitempty"`
	EventTs     timeline.EventTs       `json:"event_ts,omitempty"`
	AvailableTs timeline.AvailableTs   `json:"available_ts,omitempty"`
	ReceivedTs  timeline.ReceivedTs    `json:"received_ts,omitempty"`
	Symbol      string                 `json:"symbol,omitempty"`
	Market      string                 `json:"market,omitempty"`
	IsSnapshot  bool                   `json:"is_snapshot,omitempty"`
	Sequence    uint64                 `json:"sequence,omitempty"`
	Bids        []rawBookLevelJSON     `json:"bids,omitempty"`
	Asks        []rawBookLevelJSON     `json:"asks,omitempty"`
	TimestampUs timeline.UtcMicros     `json:"timestamp_us,omitempty"`
	Timestamp   string                 `json:"timestamp,omitempty"`
	TradeTick   *streamTradeTickJSON   `json:"trade_tick,omitempty"`
	QuoteL1     *streamQuoteL1JSON     `json:"quote_l1,omitempty"`
	OrderBookL2 *streamOrderBookL2JSON `json:"order_book_l2,omitempty"`
}

type streamTradeTickJSON struct {
	Price         fixed.Price        `json:"price"`
	Qty           fixed.Qty          `json:"qty"`
	AggressorSide string             `json:"aggressor_side,omitempty"`
	TradeID       string             `json:"trade_id,omitempty"`
	TimestampUs   timeline.UtcMicros `json:"timestamp_us,omitempty"`
}

type streamQuoteL1JSON struct {
	BidPrice    fixed.Price        `json:"bid_price,omitempty"`
	BidQty      fixed.Qty          `json:"bid_qty,omitempty"`
	AskPrice    fixed.Price        `json:"ask_price,omitempty"`
	AskQty      fixed.Qty          `json:"ask_qty,omitempty"`
	TimestampUs timeline.UtcMicros `json:"timestamp_us,omitempty"`
}

type streamBookLevelJSON struct {
	Price fixed.Price `json:"price"`
	Qty   fixed.Qty   `json:"qty"`
}

type streamOrderBookL2JSON struct {
	IsSnapshot  bool                  `json:"is_snapshot"`
	Sequence    uint64                `json:"sequence"`
	Bids        []streamBookLevelJSON `json:"bids,omitempty"`
	Asks        []streamBookLevelJSON `json:"asks,omitempty"`
	TimestampUs timeline.UtcMicros    `json:"timestamp_us,omitempty"`
}

func bookFactToStreamRecord(base streamRecordJSON, payload any) (streamRecordJSON, bool, error) {
	switch p := payload.(type) {
	case intpit.TradeTick:
		r, err := tradeTickFactRecord(base, p)
		return r, true, err
	case *intpit.TradeTick:
		if p == nil {
			return streamRecordJSON{}, true, fmt.Errorf("%w: nil trade tick payload", ErrUnsupportedFormat)
		}
		r, err := tradeTickFactRecord(base, *p)
		return r, true, err
	case intpit.QuoteL1:
		r, err := quoteL1FactRecord(base, p)
		return r, true, err
	case *intpit.QuoteL1:
		if p == nil {
			return streamRecordJSON{}, true, fmt.Errorf("%w: nil quote_l1 payload", ErrUnsupportedFormat)
		}
		r, err := quoteL1FactRecord(base, *p)
		return r, true, err
	case intpit.OrderBookL2:
		r, err := orderBookL2FactRecord(base, p)
		return r, true, err
	case *intpit.OrderBookL2:
		if p == nil {
			return streamRecordJSON{}, true, fmt.Errorf("%w: nil order_book_l2 payload", ErrUnsupportedFormat)
		}
		r, err := orderBookL2FactRecord(base, *p)
		return r, true, err
	default:
		return streamRecordJSON{}, false, nil
	}
}

func resolveBookRecordDateAndMarket(tsUs, avail timeline.UtcMicros, m instrument.Market) (timeline.Date, string, error) {
	mktStr := ""
	if m != 0 {
		var err error
		mktStr, err = formatMarket(m)
		if err != nil {
			return timeline.Date{}, "", err
		}
	}
	useUs := tsUs
	if useUs <= 0 {
		useUs = avail
	}
	return intinst.DateAt(useUs, m), mktStr, nil
}

func tradeTickFactRecord(base streamRecordJSON, t intpit.TradeTick) (streamRecordJSON, error) {
	dt, mktStr, err := resolveBookRecordDateAndMarket(t.TimestampUs, base.AvailableTs.Micros(), t.Market)
	if err != nil {
		return streamRecordJSON{}, err
	}
	base.Kind = "trade_tick"
	base.Date = dt
	base.Symbol = t.Symbol
	base.Market = mktStr
	base.TradeTick = &streamTradeTickJSON{
		Price:         t.Price,
		Qty:           t.Qty,
		AggressorSide: t.AggressorSide.String(),
		TradeID:       t.TradeID,
		TimestampUs:   t.TimestampUs,
	}
	return base, nil
}

func quoteL1FactRecord(base streamRecordJSON, q intpit.QuoteL1) (streamRecordJSON, error) {
	dt, mktStr, err := resolveBookRecordDateAndMarket(q.TimestampUs, base.AvailableTs.Micros(), q.Market)
	if err != nil {
		return streamRecordJSON{}, err
	}
	base.Kind = "quote_l1"
	base.Date = dt
	base.Symbol = q.Symbol
	base.Market = mktStr
	base.QuoteL1 = &streamQuoteL1JSON{
		BidPrice:    q.BidPrice,
		BidQty:      q.BidQty,
		AskPrice:    q.AskPrice,
		AskQty:      q.AskQty,
		TimestampUs: q.TimestampUs,
	}
	return base, nil
}

func orderBookL2FactRecord(base streamRecordJSON, ob intpit.OrderBookL2) (streamRecordJSON, error) {
	dt, mktStr, err := resolveBookRecordDateAndMarket(ob.TimestampUs, base.AvailableTs.Micros(), ob.Market)
	if err != nil {
		return streamRecordJSON{}, err
	}
	base.Kind = "order_book_l2"
	base.Date = dt
	base.Symbol = ob.Symbol
	base.Market = mktStr
	base.OrderBookL2 = &streamOrderBookL2JSON{
		IsSnapshot:  ob.IsSnapshot,
		Sequence:    ob.Sequence,
		Bids:        encodeStreamBookLevels(ob.Bids),
		Asks:        encodeStreamBookLevels(ob.Asks),
		TimestampUs: ob.TimestampUs,
	}
	return base, nil
}

func encodeStreamBookLevels(levels []intpit.BookLevel) []streamBookLevelJSON {
	if len(levels) == 0 {
		return nil
	}
	out := make([]streamBookLevelJSON, len(levels))
	for i, lv := range levels {
		out[i] = streamBookLevelJSON{Price: lv.Price, Qty: lv.Qty}
	}
	return out
}

type bookFactMeta struct {
	ts   timeline.Timestamps
	seq  uint64
	sym  string
	mkt  instrument.Market
	kind timeline.FactKind
}

func makeBookFact(meta bookFactMeta, payload any) timeline.Fact {
	return timeline.Fact{
		TS:      meta.ts,
		Seq:     meta.seq,
		Symbol:  meta.sym,
		Kind:    meta.kind,
		Payload: payload,
	}
}

func bookTimestamps(tsUs timeline.UtcMicros) timeline.Timestamps {
	return timeline.Timestamps{
		Event:     timeline.NewEventTs(tsUs),
		Available: timeline.NewAvailableTs(tsUs),
		Received:  timeline.NewReceivedTs(tsUs),
	}
}

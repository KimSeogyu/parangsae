package data

import (
	"bytes"
	"encoding/json"

	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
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
	Kind        string                   `json:"kind,omitempty"`
	Date        timeline.Date            `json:"date,omitempty"`
	EventTs     timeline.EventTs         `json:"event_ts,omitempty"`
	AvailableTs timeline.AvailableTs     `json:"available_ts,omitempty"`
	ReceivedTs  timeline.ReceivedTs      `json:"received_ts,omitempty"`
	Symbol      string                   `json:"symbol,omitempty"`
	Market      string                   `json:"market,omitempty"`
	IsSnapshot  bool                     `json:"is_snapshot,omitempty"`
	Sequence    uint64                   `json:"sequence,omitempty"`
	Bids        []rawBookLevelJSON       `json:"bids,omitempty"`
	Asks        []rawBookLevelJSON       `json:"asks,omitempty"`
	TimestampUs timeline.UtcMicros       `json:"timestamp_us,omitempty"`
	Timestamp   string                   `json:"timestamp,omitempty"`
	TradeTick   *streamjsonl.TradeTick   `json:"trade_tick,omitempty"`
	QuoteL1     *streamjsonl.QuoteL1     `json:"quote_l1,omitempty"`
	OrderBookL2 *streamjsonl.OrderBookL2 `json:"order_book_l2,omitempty"`
}

type bookFactMeta struct {
	ts   timeline.Timestamps
	seq  uint64
	sym  string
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

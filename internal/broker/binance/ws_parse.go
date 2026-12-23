package binance

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wsEnvelope struct {
	Stream    string          `json:"stream"`
	Data      json.RawMessage `json:"data"`
	Event     string          `json:"e"`
	EventTime json.RawMessage `json:"E"`
	Result    json.RawMessage `json:"result"`
	ID        int64           `json:"id"`
	Error     json.RawMessage `json:"error"`
}

type wsTradeMsg struct {
	Event    string `json:"e"`
	EventMs  int64  `json:"E"`
	Symbol   string `json:"s"`
	TradeID  int64  `json:"t"`
	AggID    int64  `json:"a"`
	Price    string `json:"p"`
	Qty      string `json:"q"`
	TradeMs  int64  `json:"T"`
	BuyerMkr bool   `json:"m"`
	Ignored  bool   `json:"M"`
}

type wsBookTickerMsg struct {
	Event    string `json:"e"`
	UpdateID int64  `json:"u"`
	EventMs  int64  `json:"E"`
	TradeMs  int64  `json:"T"`
	Symbol   string `json:"s"`
	BidPrice string `json:"b"`
	BidQty   string `json:"B"`
	AskPrice string `json:"a"`
	AskQty   string `json:"A"`
}

type wsDepthUpdateMsg struct {
	Event      string     `json:"e"`
	EventMs    int64      `json:"E"`
	TradeMs    int64      `json:"T"`
	Symbol     string     `json:"s"`
	FirstU     uint64     `json:"U"`
	FinalU     uint64     `json:"u"`
	PrevFinalU uint64     `json:"pu"`
	Bids       [][]string `json:"b"`
	Asks       [][]string `json:"a"`
}

type depthUpdateEvent struct {
	Symbol     string
	FirstU     uint64
	FinalU     uint64
	PrevFinalU uint64
	EventMs    int64
	Bids       []pit.BookLevel
	Asks       []pit.BookLevel
}

type parsedWSEvent struct {
	hasFact     bool
	fact        timeline.Fact
	hasDepth    bool
	depthUpdate depthUpdateEvent
}

type wsUnwrapped struct {
	payload []byte
	event   string
	isAck   bool
}

func unwrapWSEventPayload(raw []byte) (wsUnwrapped, error) {
	var env wsEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return wsUnwrapped{}, fmt.Errorf("%w: decode ws envelope: %w", execution.ErrPayloadInvalid, err)
	}
	if len(env.Data) > 0 && env.Data[0] == '{' {
		var inner wsEnvelope
		if err := json.Unmarshal(env.Data, &inner); err != nil {
			return wsUnwrapped{}, fmt.Errorf("%w: decode ws stream data: %w", execution.ErrPayloadInvalid, err)
		}
		return wsUnwrapped{payload: env.Data, event: inner.Event}, nil
	}
	if env.Event != "" {
		return wsUnwrapped{payload: raw, event: env.Event}, nil
	}
	if err := wsRefusal(raw, env.Error); err != nil {
		return wsUnwrapped{}, err
	}
	return wsUnwrapped{payload: raw, isAck: env.ID > 0}, nil
}

func wsRefusal(raw, nested []byte) error {
	for _, body := range [][]byte{nested, raw} {
		if code, msg, ok := extractAPIError(body); ok {
			return fmt.Errorf("%w: websocket request code=%d msg=%s", ErrAPIRejected, code, msg)
		}
	}
	return nil
}

func parseWSMessage(venue Venue, now time.Time, seq *atomic.Uint64, raw []byte) (parsedWSEvent, error) {
	u, err := unwrapWSEventPayload(raw)
	if err != nil || u.isAck {
		return parsedWSEvent{}, err
	}
	market := venueMarket(venue)
	switch u.event {
	case "trade", "aggTrade":
		return parseWSTrade(market, now, seq, u.payload)
	case "bookTicker":
		return parseWSBookTicker(market, now, seq, u.payload)
	case "depthUpdate":
		return parseWSDepthUpdate(u.payload)
	case "":
		return parseWSImplicitBookTicker(market, now, seq, u.payload)
	default:
		return parsedWSEvent{}, nil
	}
}

func parseWSTrade(market instrument.Market, now time.Time, seq *atomic.Uint64, payload []byte) (parsedWSEvent, error) {
	var msg wsTradeMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return parsedWSEvent{}, fmt.Errorf("%w: decode ws trade: %w", execution.ErrPayloadInvalid, err)
	}
	sym := strings.ToUpper(strings.TrimSpace(msg.Symbol))
	if err := validateBinanceSymbol(sym); err != nil {
		return parsedWSEvent{}, err
	}
	px, qty, err := parsePriceQtyPair(msg.Price, msg.Qty)
	if err != nil {
		return parsedWSEvent{}, err
	}
	eventMs := msg.TradeMs
	if eventMs <= 0 {
		eventMs = msg.EventMs
	}
	ts := buildCausalTimestamps(eventMs, now)
	agg := pit.AggressorBuy
	if msg.BuyerMkr {
		agg = pit.AggressorSell
	}
	id := msg.TradeID
	if id == 0 {
		id = msg.AggID
	}
	tick := pit.TradeTick{
		Symbol:        sym,
		Market:        market,
		Price:         px,
		Qty:           qty,
		AggressorSide: agg,
		TradeID:       strconv.FormatInt(id, 10),
		TimestampUs:   ts.Event.Micros(),
	}
	return parsedWSEvent{
		hasFact: true,
		fact: timeline.Fact{
			TS:      ts,
			Seq:     seq.Add(1),
			Symbol:  sym,
			Kind:    timeline.FactTradeTick,
			Payload: tick,
		},
	}, nil
}

func parseWSBookTicker(market instrument.Market, now time.Time, seq *atomic.Uint64, payload []byte) (parsedWSEvent, error) {
	var msg wsBookTickerMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return parsedWSEvent{}, fmt.Errorf("%w: decode ws bookTicker: %w", execution.ErrPayloadInvalid, err)
	}
	sym := strings.ToUpper(strings.TrimSpace(msg.Symbol))
	if err := validateBinanceSymbol(sym); err != nil {
		return parsedWSEvent{}, err
	}
	bidPx, bidQty, err := parsePriceQtyPair(msg.BidPrice, msg.BidQty)
	if err != nil {
		return parsedWSEvent{}, err
	}
	askPx, askQty, err := parsePriceQtyPair(msg.AskPrice, msg.AskQty)
	if err != nil {
		return parsedWSEvent{}, err
	}
	eventMs := msg.EventMs
	if eventMs <= 0 {
		eventMs = msg.TradeMs
	}
	ts := buildCausalTimestamps(eventMs, now)
	q := pit.QuoteL1{
		Symbol:      sym,
		Market:      market,
		BidPrice:    bidPx,
		BidQty:      bidQty,
		AskPrice:    askPx,
		AskQty:      askQty,
		TimestampUs: ts.Event.Micros(),
	}
	return parsedWSEvent{
		hasFact: true,
		fact: timeline.Fact{
			TS:      ts,
			Seq:     seq.Add(1),
			Symbol:  sym,
			Kind:    timeline.FactQuoteL1,
			Payload: q,
		},
	}, nil
}

func parseWSImplicitBookTicker(market instrument.Market, now time.Time, seq *atomic.Uint64, payload []byte) (parsedWSEvent, error) {
	var probe struct {
		UpdateID int64  `json:"u"`
		Symbol   string `json:"s"`
		BidPrice string `json:"b"`
		BidQty   string `json:"B"`
		AskPrice string `json:"a"`
		AskQty   string `json:"A"`
	}
	if err := json.Unmarshal(payload, &probe); err != nil || probe.UpdateID <= 0 || probe.Symbol == "" || (probe.BidPrice == "" && probe.AskPrice == "") {
		return parsedWSEvent{}, nil
	}
	return parseWSBookTicker(market, now, seq, payload)
}

func parseWSDepthUpdate(payload []byte) (parsedWSEvent, error) {
	var msg wsDepthUpdateMsg
	if err := json.Unmarshal(payload, &msg); err != nil {
		return parsedWSEvent{}, fmt.Errorf("%w: decode ws depthUpdate: %w", execution.ErrPayloadInvalid, err)
	}
	sym := strings.ToUpper(strings.TrimSpace(msg.Symbol))
	if err := validateBinanceSymbol(sym); err != nil {
		return parsedWSEvent{}, err
	}
	bids, err := parseBookLevels(msg.Bids, false)
	if err != nil {
		return parsedWSEvent{}, err
	}
	asks, err := parseBookLevels(msg.Asks, false)
	if err != nil {
		return parsedWSEvent{}, err
	}
	eventMs := msg.EventMs
	if eventMs <= 0 {
		eventMs = msg.TradeMs
	}
	return parsedWSEvent{
		hasDepth: true,
		depthUpdate: depthUpdateEvent{
			Symbol:     sym,
			FirstU:     msg.FirstU,
			FinalU:     msg.FinalU,
			PrevFinalU: msg.PrevFinalU,
			EventMs:    eventMs,
			Bids:       bids,
			Asks:       asks,
		},
	}, nil
}

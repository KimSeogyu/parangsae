package binance

import (
	"encoding/json"
	"errors"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var errListenKeyExpired = errors.New("binance: listenKey expired")

func unwrapWSPayload(raw []byte) (json.RawMessage, string, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, "", err
	}
	payload := raw
	if d, ok := top["data"]; ok && len(d) > 0 {
		payload = d
	} else if ev, ok := top["event"]; ok && len(ev) > 0 {
		payload = ev
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(payload, &obj); err != nil {
		return nil, "", err
	}
	var evType string
	if rawE, ok := obj["e"]; ok {
		_ = json.Unmarshal(rawE, &evType)
	}
	if evType == "" && len(obj["s"]) > 0 && len(obj["b"]) > 0 && len(obj["a"]) > 0 {
		evType = "bookTicker"
	}
	return payload, evType, nil
}

type wsParseResult struct {
	events  []execution.FeedEvent
	isDepth bool
	depth   json.RawMessage
	symbol  string
}

func parseWSMessage(raw []byte, realm spec.Realm, marketType spec.MarketType, cal spec.Calendar) (wsParseResult, error) {
	payload, evType, err := unwrapWSPayload(raw)
	if err != nil {
		return wsParseResult{}, err
	}
	switch evType {
	case "kline":
		return parseWSKline(payload, marketType, cal)
	case "markPriceUpdate":
		return parseWSMarkPrice(payload, marketType)
	case "bookTicker":
		return parseWSBookTicker(payload, marketType)
	case "depthUpdate":
		return extractDepthPayload(payload)
	case "executionReport":
		return parseSpotExecutionReport(payload, realm)
	case "ORDER_TRADE_UPDATE":
		return parsePerpOrderTradeUpdate(payload, realm)
	case "ACCOUNT_UPDATE":
		return parsePerpAccountUpdate(payload, realm)
	case "listenKeyExpired":
		return wsParseResult{}, errListenKeyExpired
	default:
		return wsParseResult{}, nil
	}
}

func boardForMarket(m spec.MarketType) spec.Board {
	if m == spec.MarketPerp {
		return spec.BoardPERP
	}
	return spec.BoardSPOT
}

func parseWSKline(payload []byte, marketType spec.MarketType, cal spec.Calendar) (wsParseResult, error) {
	var msg struct {
		EventType string `json:"e"`
		EventTime int64  `json:"E"`
		Symbol    string `json:"s"`
		K         struct {
			OpenTime  int64  `json:"t"`
			CloseTime int64  `json:"T"`
			Open      string `json:"o"`
			High      string `json:"h"`
			Low       string `json:"l"`
			Close     string `json:"c"`
			Volume    string `json:"v"`
			Closed    bool   `json:"x"`
		} `json:"k"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return wsParseResult{}, err
	}
	if !msg.K.Closed {
		return wsParseResult{}, nil
	}
	vals, err := parseDecimals([5]string{msg.K.Open, msg.K.High, msg.K.Low, msg.K.Close, msg.K.Volume})
	if err != nil {
		return wsParseResult{}, err
	}
	flags := timeline.FactFlagBarVerifiedRaw
	if vals[0].IsZero() || vals[4].IsZero() {
		flags = timeline.FactFlagBarHalted
	}
	closeUs := msg.K.CloseTime * 1000
	ts := timeline.Timestamps{SourceEvent: msg.K.OpenTime * 1000, SourceAvailable: closeUs, LocalReceived: max(closeUs, msg.EventTime*1000)}
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: marketType, NativeSymbol: msg.Symbol}
	bar := timeline.BarPayload{
		Symbol: msg.Symbol, Date: cal.TradingDateAt(closeUs),
		Open: vals[0], High: vals[1], Low: vals[2], Close: vals[3], Volume: vals[4], Flags: flags,
	}
	return wsParseResult{events: []execution.FeedEvent{{InstrumentID: id, Board: boardForMarket(marketType), Fact: timeline.NewBarFact(ts, 0, bar)}}}, nil
}

func parseWSMarkPrice(payload []byte, marketType spec.MarketType) (wsParseResult, error) {
	var msg struct {
		EventType  string `json:"e"`
		EventTime  int64  `json:"E"`
		Symbol     string `json:"s"`
		MarkPrice  string `json:"p"`
		IndexPrice string `json:"i"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return wsParseResult{}, err
	}
	mark, err := parseBinanceDecimal(msg.MarkPrice)
	if err != nil {
		return wsParseResult{}, err
	}
	idx, err := parseBinanceDecimal(msg.IndexPrice)
	if err != nil {
		return wsParseResult{}, err
	}
	tsUs := msg.EventTime * 1000
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: marketType, NativeSymbol: msg.Symbol}
	f := timeline.NewMarkIndexFact(ts, 0, timeline.MarkIndexPayload{Mark: mark, Index: idx})
	return wsParseResult{events: []execution.FeedEvent{{InstrumentID: id, Board: boardForMarket(marketType), Fact: f}}}, nil
}

func parseWSBookTicker(payload []byte, marketType spec.MarketType) (wsParseResult, error) {
	var msg struct {
		EventType string `json:"e"`
		EventTime int64  `json:"E"`
		Symbol    string `json:"s"`
		BidPrice  string `json:"b"`
		BidQty    string `json:"B"`
		AskPrice  string `json:"a"`
		AskQty    string `json:"A"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return wsParseResult{}, err
	}
	vals, err := parseDecimals4([4]string{msg.BidPrice, msg.BidQty, msg.AskPrice, msg.AskQty})
	if err != nil {
		return wsParseResult{}, err
	}
	tsUs := msg.EventTime * 1000
	if tsUs <= 0 {
		return wsParseResult{}, nil
	}
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: marketType, NativeSymbol: msg.Symbol}
	f := timeline.NewQuoteL1Fact(ts, 0, timeline.QuoteL1Payload{BidPrice: vals[0], BidQty: vals[1], AskPrice: vals[2], AskQty: vals[3]})
	return wsParseResult{events: []execution.FeedEvent{{InstrumentID: id, Board: boardForMarket(marketType), Fact: f}}}, nil
}

func extractDepthPayload(payload []byte) (wsParseResult, error) {
	var head struct {
		Symbol string `json:"s"`
	}
	if err := json.Unmarshal(payload, &head); err != nil {
		return wsParseResult{}, err
	}
	return wsParseResult{isDepth: true, depth: payload, symbol: head.Symbol}, nil
}

func parseDecimals(raw [5]string) ([5]fixed.Int128, error) {
	var out [5]fixed.Int128
	for i := range 5 {
		v, err := parseBinanceDecimal(raw[i])
		if err != nil {
			return [5]fixed.Int128{}, err
		}
		out[i] = v
	}
	return out, nil
}

func parseDecimals4(raw [4]string) ([4]fixed.Int128, error) {
	var out [4]fixed.Int128
	for i := range 4 {
		v, err := parseBinanceDecimal(raw[i])
		if err != nil {
			return [4]fixed.Int128{}, err
		}
		out[i] = v
	}
	return out, nil
}

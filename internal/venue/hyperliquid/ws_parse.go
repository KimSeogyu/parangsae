package hyperliquid

import (
	"encoding/json"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wireCandle struct {
	OpenMs   int64  `json:"t"`
	CloseMs  int64  `json:"T"`
	Symbol   string `json:"s"`
	Interval string `json:"i"`
	Open     string `json:"o"`
	Close    string `json:"c"`
	High     string `json:"h"`
	Low      string `json:"l"`
	Volume   string `json:"v"`
	Closed   bool   `json:"x"`
}

func (f *WSFeed) parseWSMessage(raw []byte, lastCandles map[string]wireCandle) ([]execution.FeedEvent, error) {
	var env struct {
		Channel string          `json:"channel"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	switch env.Channel {
	case "candle":
		return f.parseWSCandle(env.Data, lastCandles)
	case "l2Book":
		return f.parseWSL2Book(env.Data)
	case "activeAssetCtx":
		return f.parseWSActiveAssetCtx(env.Data)
	case "userFills":
		return f.parseWSUserFills(env.Data)
	case "orderUpdates":
		return f.parseWSOrderUpdates(env.Data)
	default:
		return nil, nil
	}
}

func (f *WSFeed) parseWSCandle(data json.RawMessage, lastCandles map[string]wireCandle) ([]execution.FeedEvent, error) {
	var c wireCandle
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	var out []execution.FeedEvent
	if prev, ok := lastCandles[c.Symbol]; ok && c.OpenMs > prev.OpenMs {
		ev, err := f.candleToFeedEvent(prev)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	if c.Closed {
		delete(lastCandles, c.Symbol)
		ev, err := f.candleToFeedEvent(c)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
		return out, nil
	}
	lastCandles[c.Symbol] = c
	return out, nil
}

func (f *WSFeed) candleToFeedEvent(c wireCandle) (execution.FeedEvent, error) {
	openPx, err := parseHyperDecimal(c.Open)
	if err != nil {
		return execution.FeedEvent{}, err
	}
	highPx, err := parseHyperDecimal(c.High)
	if err != nil {
		return execution.FeedEvent{}, err
	}
	lowPx, err := parseHyperDecimal(c.Low)
	if err != nil {
		return execution.FeedEvent{}, err
	}
	closePx, err := parseHyperDecimal(c.Close)
	if err != nil {
		return execution.FeedEvent{}, err
	}
	vol, err := parseHyperDecimal(c.Volume)
	if err != nil {
		return execution.FeedEvent{}, err
	}
	flags := timeline.FactFlagBarVerifiedRaw
	if openPx.IsZero() || vol.IsZero() {
		flags = timeline.FactFlagBarHalted
	}
	closeUs := c.CloseMs * 1000
	ts := timeline.Timestamps{SourceEvent: c.OpenMs * 1000, SourceAvailable: closeUs, LocalReceived: closeUs}
	id := f.client.instrumentFromWireCoin(c.Symbol)
	bar := timeline.BarPayload{
		Symbol: id.NativeSymbol, Date: f.cal.TradingDateAt(closeUs),
		Open: openPx, High: highPx, Low: lowPx, Close: closePx, Volume: vol, Flags: flags,
	}
	return execution.FeedEvent{InstrumentID: id, Board: spec.BoardPERP, Fact: timeline.NewBarFact(ts, 0, bar)}, nil
}

func (f *WSFeed) parseWSL2Book(data json.RawMessage) ([]execution.FeedEvent, error) {
	var book struct {
		Coin   string `json:"coin"`
		Time   int64  `json:"time"`
		Levels [][]struct {
			Px string `json:"px"`
			Sz string `json:"sz"`
		} `json:"levels"`
	}
	if err := json.Unmarshal(data, &book); err != nil {
		return nil, err
	}
	if len(book.Levels) < 2 {
		return nil, nil
	}
	bids, err := parseHLL2Side(book.Levels[0])
	if err != nil {
		return nil, err
	}
	asks, err := parseHLL2Side(book.Levels[1])
	if err != nil {
		return nil, err
	}
	tsUs := book.Time * 1000
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
	id := f.client.instrumentFromWireCoin(book.Coin)
	out := []execution.FeedEvent{{
		InstrumentID: id, Board: spec.BoardPERP,
		Fact: timeline.NewBookL2SnapshotFact(ts, 0, uint64(book.Time), timeline.BookL2Payload{Bids: bids, Asks: asks}),
	}}
	if len(bids) > 0 && len(asks) > 0 {
		out = append(out, execution.FeedEvent{
			InstrumentID: id, Board: spec.BoardPERP,
			Fact: timeline.NewQuoteL1Fact(ts, 0, timeline.QuoteL1Payload{
				BidPrice: bids[0].Price, BidQty: bids[0].Qty, AskPrice: asks[0].Price, AskQty: asks[0].Qty,
			}),
		})
	}
	return out, nil
}

func parseHLL2Side(raw []struct {
	Px string `json:"px"`
	Sz string `json:"sz"`
}) ([]timeline.BookLevel, error) {
	out := make([]timeline.BookLevel, 0, len(raw))
	for _, lv := range raw {
		px, err := parseHyperDecimal(lv.Px)
		if err != nil {
			return nil, err
		}
		sz, err := parseHyperDecimal(lv.Sz)
		if err != nil {
			return nil, err
		}
		out = append(out, timeline.BookLevel{Price: px, Qty: sz})
	}
	return out, nil
}

func (f *WSFeed) parseWSActiveAssetCtx(data json.RawMessage) ([]execution.FeedEvent, error) {
	var msg struct {
		Coin string `json:"coin"`
		Time int64  `json:"time"`
		Ctx  struct {
			MarkPx   string `json:"markPx"`
			OraclePx string `json:"oraclePx"`
			Funding  string `json:"funding"`
		} `json:"ctx"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, err
	}
	markPx, err := parseHyperDecimal(msg.Ctx.MarkPx)
	if err != nil {
		return nil, err
	}
	oraclePx, err := parseHyperDecimal(msg.Ctx.OraclePx)
	if err != nil {
		return nil, err
	}
	tsUs := msg.Time * 1000
	if tsUs <= 0 {
		tsUs = f.client.nowUs()
	}
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
	id := f.client.instrumentFromWireCoin(msg.Coin)
	out := []execution.FeedEvent{{
		InstrumentID: id, Board: spec.BoardPERP,
		Fact: timeline.NewMarkIndexFact(ts, 0, timeline.MarkIndexPayload{Mark: markPx, Index: oraclePx}),
	}}
	if msg.Ctx.Funding != "" {
		rate, err := parseHyperDecimal(msg.Ctx.Funding)
		if err != nil {
			return nil, err
		}
		out = append(out, execution.FeedEvent{
			InstrumentID: id, Board: spec.BoardPERP,
			Fact: timeline.NewFundingRateFact(ts, 0, rate, fixed.Int128{}),
		})
	}
	return out, nil
}

func (f *WSFeed) parseWSUserFills(data json.RawMessage) ([]execution.FeedEvent, error) {
	var msg struct {
		IsSnapshot bool           `json:"isSnapshot"`
		Fills      []wireUserFill `json:"fills"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, err
	}
	if msg.IsSnapshot {
		return nil, nil
	}
	out := make([]execution.FeedEvent, 0, len(msg.Fills))
	for _, wf := range msg.Fills {
		fr, _, err := convertWireFill(wf)
		if err != nil {
			return nil, err
		}
		tsUs := wf.Time * 1000
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		id := f.client.instrumentFromWireCoin(wf.Coin)
		meta := timeline.ControlMeta{
			RealmKey: f.client.cfg.Realm.String(), ClientOrderID: f.client.resolveCloid(wf.Cloid),
			VenueOrderID: formatUintID(wf.OID), VenueFillID: fr.VenueFillID,
			FeeAsset: string(fr.FeeAsset), Qty: fr.Qty, Price: fr.Price, Fee: fr.Fee,
		}
		kind := timeline.FactOrderFill
		if wf.Liquidation != nil && string(*wf.Liquidation) != "null" {
			kind = timeline.FactLiquidationOrADL
			meta.VenueEventID = formatLiqEventID(wf.TID)
		}
		out = append(out, execution.FeedEvent{
			InstrumentID: id, Board: spec.BoardPERP, Fact: timeline.NewControlFact(ts, kind, 0, meta),
		})
	}
	return out, nil
}

func formatLiqEventID(tid uint64) string {
	return "hl:liq:" + formatUintID(tid)
}

func (f *WSFeed) parseWSOrderUpdates(data json.RawMessage) ([]execution.FeedEvent, error) {
	var updates []struct {
		Order struct {
			Coin  string `json:"coin"`
			OID   uint64 `json:"oid"`
			Cloid string `json:"cloid"`
		} `json:"order"`
		Status          string `json:"status"`
		StatusTimestamp int64  `json:"statusTimestamp"`
	}
	if err := json.Unmarshal(data, &updates); err != nil {
		return nil, err
	}
	var out []execution.FeedEvent
	for _, u := range updates {
		kind, ok := mapHLWSUpdateKind(u.Status)
		if !ok {
			continue
		}
		tsUs := u.StatusTimestamp * 1000
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		id := f.client.instrumentFromWireCoin(u.Order.Coin)
		meta := timeline.ControlMeta{
			RealmKey: f.client.cfg.Realm.String(), ClientOrderID: f.client.resolveCloid(u.Order.Cloid),
			VenueOrderID: formatUintID(u.Order.OID), ReasonCode: u.Status,
		}
		out = append(out, execution.FeedEvent{
			InstrumentID: id, Board: spec.BoardPERP, Fact: timeline.NewControlFact(ts, kind, 0, meta),
		})
	}
	return out, nil
}

func mapHLWSUpdateKind(status string) (timeline.FactKind, bool) {
	lower := strings.ToLower(status)
	switch {
	case lower == "open":
		return timeline.FactOrderAck, true
	case strings.Contains(lower, "canceled") || lower == "scheduledcancel":
		return timeline.FactOrderCancel, true
	case strings.Contains(lower, "rejected"):
		return timeline.FactOrderReject, true
	default:
		return 0, false
	}
}

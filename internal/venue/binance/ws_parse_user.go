package binance

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type execReportArgs struct {
	orderID   int64
	execType  string
	tradeID   int64
	lastQty   string
	lastPx    string
	comm      string
	commAsset string
	reason    string
	ts        timeline.Timestamps
	meta      timeline.ControlMeta
}

func parseSpotExecutionReport(payload []byte, realm spec.Realm) (wsParseResult, error) {
	var msg struct {
		EventType    string `json:"e"`
		EventTime    int64  `json:"E"`
		TransactTime int64  `json:"T"`
		Symbol       string `json:"s"`
		ClientOID    string `json:"c"`
		OrigCID      string `json:"C"`
		ExecType     string `json:"x"`
		OrderID      int64  `json:"i"`
		TradeID      int64  `json:"t"`
		LastQty      string `json:"l"`
		LastPx       string `json:"L"`
		Commission   string `json:"n"`
		CommAsset    string `json:"N"`
		RejectReason string `json:"r"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return wsParseResult{}, err
	}
	cid := msg.ClientOID
	if (msg.ExecType == "CANCELED" || msg.ExecType == "EXPIRED") && msg.OrigCID != "" {
		cid = msg.OrigCID
	}
	tsUs := max(msg.TransactTime, msg.EventTime) * 1000
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: max(tsUs, msg.EventTime*1000)}
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: msg.Symbol}
	meta := timeline.ControlMeta{
		RealmKey: realm.String(), ClientOrderID: cid, VenueOrderID: strconv.FormatInt(msg.OrderID, 10),
	}
	f, ok, err := buildExecFactFromReport(execReportArgs{
		orderID: msg.OrderID, execType: msg.ExecType, tradeID: msg.TradeID, lastQty: msg.LastQty,
		lastPx: msg.LastPx, comm: msg.Commission, commAsset: msg.CommAsset, reason: msg.RejectReason, ts: ts, meta: meta,
	})
	if err != nil || !ok {
		return wsParseResult{}, err
	}
	return wsParseResult{events: []execution.FeedEvent{{InstrumentID: id, Board: spec.BoardSPOT, Fact: f}}}, nil
}

func parsePerpOrderTradeUpdate(payload []byte, realm spec.Realm) (wsParseResult, error) {
	var msg struct {
		EventType    string `json:"e"`
		EventTime    int64  `json:"E"`
		TransactTime int64  `json:"T"`
		O            struct {
			Symbol       string `json:"s"`
			ClientOID    string `json:"c"`
			ExecType     string `json:"x"`
			OrderID      int64  `json:"i"`
			TradeID      int64  `json:"t"`
			TradeTime    int64  `json:"T"`
			LastQty      string `json:"l"`
			LastPx       string `json:"L"`
			Commission   string `json:"n"`
			CommAsset    string `json:"N"`
			RejectReason string `json:"r"`
		} `json:"o"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return wsParseResult{}, err
	}
	o := msg.O
	tsUs := max(msg.TransactTime, msg.EventTime) * 1000
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: max(tsUs, msg.EventTime*1000)}
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: o.Symbol}
	meta := timeline.ControlMeta{
		RealmKey: realm.String(), ClientOrderID: o.ClientOID, VenueOrderID: strconv.FormatInt(o.OrderID, 10),
	}
	args := execReportArgs{
		orderID: o.OrderID, execType: o.ExecType, tradeID: o.TradeID, lastQty: o.LastQty,
		lastPx: o.LastPx, comm: o.Commission, commAsset: o.CommAsset, reason: o.RejectReason, ts: ts, meta: meta,
	}
	if o.ExecType == "CALCULATED" {
		return buildPerpLiquidationEvent(id, args)
	}
	f, ok, err := buildExecFactFromReport(args)
	if err != nil || !ok {
		return wsParseResult{}, err
	}
	return wsParseResult{events: []execution.FeedEvent{{InstrumentID: id, Board: spec.BoardPERP, Fact: f}}}, nil
}

func buildExecFactFromReport(a execReportArgs) (timeline.Fact, bool, error) {
	switch strings.ToUpper(a.execType) {
	case "NEW":
		return timeline.NewControlFact(a.ts, timeline.FactOrderAck, 0, a.meta), true, nil
	case "TRADE":
		qty, err := parseBinanceDecimal(a.lastQty)
		if err != nil {
			return timeline.Fact{}, false, err
		}
		px, err := parseBinanceDecimal(a.lastPx)
		if err != nil {
			return timeline.Fact{}, false, err
		}
		fee, err := parseBinanceDecimal(a.comm)
		if err != nil {
			return timeline.Fact{}, false, err
		}
		a.meta.Qty, a.meta.Price, a.meta.Fee, a.meta.FeeAsset = qty, px, fee, a.commAsset
		if a.tradeID > 0 {
			a.meta.VenueFillID = strconv.FormatInt(a.tradeID, 10)
		}
		return timeline.NewControlFact(a.ts, timeline.FactOrderFill, 0, a.meta), true, nil
	case "CANCELED", "EXPIRED":
		a.meta.ReasonCode = a.reason
		return timeline.NewControlFact(a.ts, timeline.FactOrderCancel, 0, a.meta), true, nil
	case "REJECTED":
		a.meta.ReasonCode = a.reason
		return timeline.NewControlFact(a.ts, timeline.FactOrderReject, 0, a.meta), true, nil
	default:
		return timeline.Fact{}, false, nil
	}
}

func buildPerpLiquidationEvent(id spec.InstrumentID, a execReportArgs) (wsParseResult, error) {
	qty, err := parseBinanceDecimal(a.lastQty)
	if err != nil {
		return wsParseResult{}, err
	}
	px, err := parseBinanceDecimal(a.lastPx)
	if err != nil {
		return wsParseResult{}, err
	}
	fee, err := parseBinanceDecimal(a.comm)
	if err != nil {
		return wsParseResult{}, err
	}
	a.meta.Qty, a.meta.Price, a.meta.Fee, a.meta.FeeAsset = qty, px, fee, a.commAsset
	a.meta.VenueEventID = fmt.Sprintf("binance:ws:liq:%d:%d", a.orderID, a.tradeID)
	f := timeline.NewControlFact(a.ts, timeline.FactLiquidationOrADL, 0, a.meta)
	return wsParseResult{events: []execution.FeedEvent{{InstrumentID: id, Board: spec.BoardPERP, Fact: f}}}, nil
}

func parsePerpAccountUpdate(payload []byte, realm spec.Realm) (wsParseResult, error) {
	var msg struct {
		EventType string `json:"e"`
		EventTime int64  `json:"E"`
		A         struct {
			Reason   string `json:"m"`
			Balances []struct {
				Asset  string `json:"a"`
				Change string `json:"bc"`
			} `json:"B"`
		} `json:"a"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return wsParseResult{}, err
	}
	if msg.A.Reason != "DEPOSIT" && msg.A.Reason != "WITHDRAW" {
		return wsParseResult{}, nil
	}
	tsUs := msg.EventTime * 1000
	ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
	var out []execution.FeedEvent
	for _, b := range msg.A.Balances {
		delta, err := parseBinanceDecimal(b.Change)
		if err != nil || delta.IsZero() {
			continue
		}
		raw, _ := json.Marshal(ledgerCashFlowPayload{Asset: spec.AssetID(b.Asset), Delta: delta})
		meta := timeline.ControlMeta{
			ControlSource: timeline.ControlSourceReconcile,
			RealmKey:      realm.String(),
			ReasonCode:    "external_cashflow",
			VenueEventID:  fmt.Sprintf("binance:ws:xfer:%d:%s", msg.EventTime, b.Asset),
			RawJSON:       raw,
		}
		out = append(out, execution.FeedEvent{Fact: timeline.NewControlFact(ts, timeline.FactRiskControlEvent, 0, meta)})
	}
	return wsParseResult{events: out}, nil
}

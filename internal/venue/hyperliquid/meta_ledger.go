package hyperliquid

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type wireUserFundingItem struct {
	Time  int64 `json:"time"`
	Delta struct {
		Coin string `json:"coin"`
		USDC string `json:"usdc"`
	} `json:"delta"`
}

type wireUserFill struct {
	Coin        string           `json:"coin"`
	Px          string           `json:"px"`
	Sz          string           `json:"sz"`
	Side        string           `json:"side"`
	Time        int64            `json:"time"`
	Fee         string           `json:"fee"`
	FeeToken    string           `json:"feeToken"`
	OID         uint64           `json:"oid"`
	TID         uint64           `json:"tid"`
	Cloid       string           `json:"cloid"`
	Liquidation *json.RawMessage `json:"liquidation"`
}

type wireNonFundingLedger struct {
	Time  int64  `json:"time"`
	Hash  string `json:"hash"`
	Delta struct {
		Type   string `json:"type"`
		USDC   string `json:"usdc"`
		Amount string `json:"amount"`
		ToPerp *bool  `json:"toPerp"`
		Coin   string `json:"coin"`
	} `json:"delta"`
}

func (c *Client) QueryDowntimeLedgerEvents(ctx context.Context, fromUs, toUs int64) ([]execution.DowntimeLedgerEvent, error) {
	fundEvs, err := c.fetchUserFundingEvents(ctx, fromUs, toUs)
	if err != nil {
		return nil, err
	}
	liqEvs, err := c.fetchUserLiqFillEvents(ctx, fromUs, toUs)
	if err != nil {
		return nil, err
	}
	nonFundEvs, err := c.fetchNonFundingEvents(ctx, fromUs, toUs)
	if err != nil {
		return nil, err
	}
	out := append(append(fundEvs, liqEvs...), nonFundEvs...)
	slices.SortFunc(out, func(a, b execution.DowntimeLedgerEvent) int {
		return cmp.Or(cmp.Compare(a.AvailUs, b.AvailUs), cmp.Compare(a.VenueEventID, b.VenueEventID))
	})
	return out, nil
}

func (c *Client) fetchUserFundingEvents(ctx context.Context, fromUs, toUs int64) ([]execution.DowntimeLedgerEvent, error) {
	body, _ := json.Marshal(timeRangeUserReq("userFunding", c.cfg.Creds.TradingAddress(), fromUs, toUs))
	res, err := c.http.postInfo(ctx, body)
	if err != nil {
		return nil, err
	}
	var items []wireUserFundingItem
	if err := json.Unmarshal(res.body, &items); err != nil {
		return nil, err
	}
	out := make([]execution.DowntimeLedgerEvent, 0, len(items))
	for _, it := range items {
		amt, err := parseHyperDecimal(it.Delta.USDC)
		if err != nil {
			return nil, err
		}
		id := c.instrumentFromWireCoin(it.Delta.Coin)
		out = append(out, execution.DowntimeLedgerEvent{
			VenueEventID: fmt.Sprintf("hl:fund:%s:%d", it.Delta.Coin, it.Time),
			EventKind:    "funding", InstrumentID: id, Asset: spec.AssetUSDC, Amount: amt, AvailUs: it.Time * 1000,
		})
	}
	return out, nil
}

func (c *Client) fetchUserLiqFillEvents(ctx context.Context, fromUs, toUs int64) ([]execution.DowntimeLedgerEvent, error) {
	fills, err := c.fetchUserFillsByTime(ctx, fromUs, toUs)
	if err != nil {
		return nil, err
	}
	var out []execution.DowntimeLedgerEvent
	for _, f := range fills {
		if f.Liquidation == nil || string(*f.Liquidation) == "null" {
			continue
		}
		qty, err := parseHyperDecimal(f.Sz)
		if err != nil {
			return nil, err
		}
		px, err := parseHyperDecimal(f.Px)
		if err != nil {
			return nil, err
		}
		fee, err := parseHyperDecimal(f.Fee)
		if err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(struct {
			FeeAsset string       `json:"fee_asset"`
			Qty      fixed.Int128 `json:"qty"`
			Price    fixed.Int128 `json:"price"`
			Fee      fixed.Int128 `json:"fee"`
		}{FeeAsset: f.FeeToken, Qty: qty, Price: px, Fee: fee})
		out = append(out, execution.DowntimeLedgerEvent{
			VenueEventID: fmt.Sprintf("hl:liq:%d", f.TID), EventKind: "liquidation_or_adl",
			InstrumentID: c.instrumentFromWireCoin(f.Coin), AvailUs: f.Time * 1000, PayloadJSON: raw,
		})
	}
	return out, nil
}

func (c *Client) fetchNonFundingEvents(ctx context.Context, fromUs, toUs int64) ([]execution.DowntimeLedgerEvent, error) {
	body, _ := json.Marshal(timeRangeUserReq("userNonFundingLedgerUpdates", c.cfg.Creds.TradingAddress(), fromUs, toUs))
	res, err := c.http.postInfo(ctx, body)
	if err != nil {
		return nil, err
	}
	var items []wireNonFundingLedger
	if err := json.Unmarshal(res.body, &items); err != nil {
		return nil, err
	}
	var out []execution.DowntimeLedgerEvent
	for _, it := range items {
		ev, ok, err := c.convertNonFundingLedger(it)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (c *Client) convertNonFundingLedger(it wireNonFundingLedger) (execution.DowntimeLedgerEvent, bool, error) {
	rawAmt := it.Delta.USDC
	if rawAmt == "" {
		rawAmt = it.Delta.Amount
	}
	amt, err := parseHyperDecimal(rawAmt)
	if err != nil {
		return execution.DowntimeLedgerEvent{}, false, err
	}
	evID := fmt.Sprintf("hl:ledger:%s:%d:%s", it.Delta.Type, it.Time, it.Hash)
	switch it.Delta.Type {
	case "withdraw":
		if amt.Sign() > 0 {
			amt, _ = amt.Neg()
		}
		return buildCashflowLedgerEvent(evID, amt, it.Time), true, nil
	case "deposit", "accountClassTransfer", "subAccountTransfer", "internalTransfer":
		if it.Delta.ToPerp != nil && !*it.Delta.ToPerp && amt.Sign() > 0 {
			amt, _ = amt.Neg()
		}
		return buildCashflowLedgerEvent(evID, amt, it.Time), true, nil
	case "isolatedTransfer":
		id := c.instrumentFromWireCoin(it.Delta.Coin)
		raw, _ := json.Marshal(struct {
			InstrumentID spec.InstrumentID `json:"instrument_id"`
			Delta        fixed.Int128      `json:"delta"`
		}{InstrumentID: id, Delta: amt})
		return execution.DowntimeLedgerEvent{
			VenueEventID: evID, EventKind: "isolated_collateral_adjusted",
			InstrumentID: id, Asset: spec.AssetUSDC, Amount: amt, AvailUs: it.Time * 1000, PayloadJSON: raw,
		}, true, nil
	case "liquidation":
		return execution.DowntimeLedgerEvent{
			VenueEventID: evID, EventKind: "liquidation_or_adl",
			InstrumentID: c.instrumentFromWireCoin(it.Delta.Coin), AvailUs: it.Time * 1000,
		}, true, nil
	default:
		return execution.DowntimeLedgerEvent{}, false, nil
	}
}

func buildCashflowLedgerEvent(evID string, amt fixed.Int128, timeMs int64) execution.DowntimeLedgerEvent {
	raw, _ := json.Marshal(struct {
		Asset spec.AssetID `json:"asset"`
		Delta fixed.Int128 `json:"delta"`
	}{Asset: spec.AssetUSDC, Delta: amt})
	return execution.DowntimeLedgerEvent{
		VenueEventID: evID, EventKind: "external_cashflow",
		Asset: spec.AssetUSDC, Amount: amt, AvailUs: timeMs * 1000, PayloadJSON: raw,
	}
}

func timeRangeUserReq(kind, user string, fromUs, toUs int64) map[string]any {
	m := map[string]any{"type": kind, "user": user}
	if fromUs > 0 {
		m["startTime"] = fromUs / 1000
	}
	if toUs > 0 {
		m["endTime"] = toUs / 1000
	}
	return m
}

func (c *Client) fetchUserFillsByTime(ctx context.Context, fromUs, toUs int64) ([]wireUserFill, error) {
	body, _ := json.Marshal(timeRangeUserReq("userFillsByTime", c.cfg.Creds.TradingAddress(), fromUs, toUs))
	res, err := c.http.postInfo(ctx, body)
	if err != nil {
		return nil, err
	}
	var fills []wireUserFill
	if err := json.Unmarshal(res.body, &fills); err != nil {
		return nil, err
	}
	return fills, nil
}

func (c *Client) instrumentFromWireCoin(coin string) spec.InstrumentID {
	c.metaMu.RLock()
	id, ok := c.metaByCoin[coin]
	c.metaMu.RUnlock()
	if ok {
		return id
	}
	return spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: stripDexPrefix(coin, "")}
}

func makeIDFilter(ids []spec.InstrumentID) map[spec.InstrumentID]bool {
	if len(ids) == 0 {
		return nil
	}
	out := make(map[spec.InstrumentID]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func parseUint64Str(s string) (uint64, bool) {
	v, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	return v, err == nil
}

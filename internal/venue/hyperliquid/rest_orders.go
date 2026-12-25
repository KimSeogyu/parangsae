package hyperliquid

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type wireOrderStatusResp struct {
	Status string `json:"status"`
	Order  *struct {
		Order struct {
			Coin       string `json:"coin"`
			Side       string `json:"side"`
			LimitPx    string `json:"limitPx"`
			Sz         string `json:"sz"`
			OrigSz     string `json:"origSz"`
			OID        uint64 `json:"oid"`
			Cloid      string `json:"cloid"`
			Timestamp  int64  `json:"timestamp"`
			ReduceOnly bool   `json:"reduceOnly"`
		} `json:"order"`
		Status          string `json:"status"`
		StatusTimestamp int64  `json:"statusTimestamp"`
	} `json:"order"`
}

type wireOpenOrderItem struct {
	Coin      string `json:"coin"`
	Side      string `json:"side"`
	LimitPx   string `json:"limitPx"`
	Sz        string `json:"sz"`
	OrigSz    string `json:"origSz"`
	OID       uint64 `json:"oid"`
	Timestamp int64  `json:"timestamp"`
	Cloid     string `json:"cloid"`
}

func (c *Client) QueryOrder(ctx context.Context, req execution.QueryOrderReq) (execution.OrderStatusReport, error) {
	c.rememberCloid(req.ClientOrderID)
	oidOrCloid, cloid128, err := resolveOrderLookupID(req)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	body, _ := json.Marshal(map[string]any{
		"type": "orderStatus",
		"user": c.cfg.Creds.TradingAddress(),
		"oid":  oidOrCloid,
	})
	res, err := c.http.postInfo(ctx, body)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	var out wireOrderStatusResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return execution.OrderStatusReport{}, err
	}
	if out.Status == "unknownOid" || out.Order == nil {
		return c.queryOrderFromFillsFallback(ctx, req, cloid128)
	}
	return c.convertWireOrderStatus(ctx, req, out)
}

func resolveOrderLookupID(req execution.QueryOrderReq) (any, string, error) {
	var cloid128 string
	if req.ClientOrderID != "" {
		var err error
		if cloid128, err = execution.NormalizeCloid128(req.ClientOrderID); err != nil {
			return nil, "", err
		}
	}
	if oid, ok := parseUint64Str(req.VenueOrderID); ok && oid > 0 {
		return oid, cloid128, nil
	}
	if cloid128 == "" {
		return nil, "", execution.UsageError("QueryOrder requires ClientOrderID or VenueOrderID")
	}
	return cloid128, cloid128, nil
}

func (c *Client) queryOrderFromFillsFallback(ctx context.Context, req execution.QueryOrderReq, cloid128 string) (execution.OrderStatusReport, error) {
	fromUs := req.SubmittedAtUs - execution.DefaultClockMarginMs*1000
	if fromUs < 0 {
		fromUs = 0
	}
	fills, err := c.fetchUserFillsByTime(ctx, fromUs, 0)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	matched := filterFillsByOrder(fills, req.VenueOrderID, cloid128)
	if len(matched) == 0 {
		return execution.OrderStatusReport{}, fmt.Errorf("%w: unknownOid %s", execution.ErrOrderNotFound, req.ClientOrderID)
	}
	rep, err := aggregateFillsToReport(req, matched)
	if err == nil && rep.ClientOrderID == "" && matched[0].Cloid != "" {
		rep.ClientOrderID = c.resolveCloid(matched[0].Cloid)
	}
	return rep, err
}

func (c *Client) convertWireOrderStatus(ctx context.Context, req execution.QueryOrderReq, out wireOrderStatusResp) (execution.OrderStatusReport, error) {
	o := out.Order.Order
	origSz, err := parseHyperDecimal(o.OrigSz)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	remSz, err := parseHyperDecimal(o.Sz)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	limitPx, err := parseHyperDecimal(o.LimitPx)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	filledQty, _ := origSz.Sub(remSz)
	if filledQty.Sign() < 0 {
		filledQty = fixed.Int128{}
	}
	id := req.InstrumentID
	if id.IsZero() {
		id = c.instrumentFromWireCoin(o.Coin)
	}
	clientOrderID := req.ClientOrderID
	if clientOrderID == "" && o.Cloid != "" {
		clientOrderID = c.resolveCloid(o.Cloid)
	}
	rep := execution.OrderStatusReport{
		ClientOrderID: clientOrderID, VenueOrderID: formatUintID(o.OID), InstrumentID: id,
		Side: mapHLWireSide(o.Side), OrderType: spec.OrderLimit, State: mapHLOrderStatus(out.Order.Status, filledQty),
		Qty: origSz, LimitPrice: limitPx, FilledQty: filledQty,
		CreatedAtUs: o.Timestamp * 1000, UpdatedAtUs: out.Order.StatusTimestamp * 1000,
	}
	if filledQty.Sign() > 0 {
		if err := c.attachOrderFills(ctx, req, o.OID, &rep); err != nil {
			return execution.OrderStatusReport{}, err
		}
	}
	return rep, nil
}

func (c *Client) attachOrderFills(ctx context.Context, req execution.QueryOrderReq, oid uint64, rep *execution.OrderStatusReport) error {
	fromUs := req.SubmittedAtUs - execution.DefaultClockMarginMs*1000
	if fromUs < 0 {
		fromUs = 0
	}
	fills, err := c.fetchUserFillsByTime(ctx, fromUs, 0)
	if err != nil {
		return err
	}
	var cloid128 string
	if req.ClientOrderID != "" {
		cloid128, _ = execution.NormalizeCloid128(req.ClientOrderID)
	}
	matched := filterFillsByOrder(fills, formatUintID(oid), cloid128)
	if len(matched) == 0 {
		return nil
	}
	agg, err := aggregateFillsToReport(req, matched)
	if err != nil {
		return err
	}
	rep.Fills, rep.Fee, rep.FeeAsset, rep.AvgFillPrice = agg.Fills, agg.Fee, agg.FeeAsset, agg.AvgFillPrice
	return nil
}

func (c *Client) QueryOpenOrders(ctx context.Context, ids []spec.InstrumentID) ([]execution.OrderStatusReport, error) {
	dexes := c.activeOpenOrderDexes(ids)
	filter := makeIDFilter(ids)
	var out []execution.OrderStatusReport
	for _, dex := range dexes {
		items, err := c.fetchOpenOrdersForDex(ctx, dex)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			rep, keep, err := c.convertOpenOrderItem(item, dex, filter)
			if err != nil {
				return nil, err
			}
			if keep {
				out = append(out, rep)
			}
		}
	}
	return out, nil
}

func (c *Client) activeOpenOrderDexes(ids []spec.InstrumentID) []string {
	seen := map[string]bool{"": true}
	if c.cfg.HIP3Dex != "" {
		seen[c.cfg.HIP3Dex] = true
	}
	for _, id := range c.effectiveIDs(ids) {
		if d := c.cfg.DexByInstrument[id]; d != "" {
			seen[d] = true
		}
	}
	c.metaMu.RLock()
	for _, m := range c.metaByID {
		if m.Dex != "" {
			seen[m.Dex] = true
		}
	}
	c.metaMu.RUnlock()
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

func (c *Client) fetchOpenOrdersForDex(ctx context.Context, dex string) ([]wireOpenOrderItem, error) {
	reqMap := map[string]string{"type": "frontendOpenOrders", "user": c.cfg.Creds.TradingAddress()}
	if dex != "" {
		reqMap["dex"] = dex
	}
	body, _ := json.Marshal(reqMap)
	res, err := c.http.postInfo(ctx, body)
	if err != nil {
		return nil, err
	}
	var items []wireOpenOrderItem
	if err := json.Unmarshal(res.body, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func (*Client) QueryUnattributedOrders(_ context.Context, _, _ int64) ([]execution.OrderStatusReport, error) {
	return nil, nil
}

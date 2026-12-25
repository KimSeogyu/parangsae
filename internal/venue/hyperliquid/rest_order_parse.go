package hyperliquid

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func filterFillsByOrder(fills []wireUserFill, venueOrderID, cloid128 string) []wireUserFill {
	wantOID, hasOID := parseUint64Str(venueOrderID)
	var out []wireUserFill
	for _, f := range fills {
		if cloid128 != "" && strings.EqualFold(f.Cloid, cloid128) {
			out = append(out, f)
			continue
		}
		if hasOID && wantOID > 0 && f.OID == wantOID {
			out = append(out, f)
		}
	}
	return out
}

func aggregateFillsToReport(req execution.QueryOrderReq, matched []wireUserFill) (execution.OrderStatusReport, error) {
	var totalQty, totalNotional, totalFee fixed.Int128
	var feeAsset spec.AssetID
	var side spec.Side
	var oid uint64
	var lastTs int64
	reports := make([]execution.FillReport, 0, len(matched))
	for _, f := range matched {
		fr, pxNotional, err := convertWireFill(f)
		if err != nil {
			return execution.OrderStatusReport{}, err
		}
		totalQty, _ = totalQty.Add(fr.Qty)
		totalNotional, _ = totalNotional.Add(pxNotional)
		totalFee, _ = totalFee.Add(fr.Fee)
		if feeAsset == "" && fr.FeeAsset != "" {
			feeAsset = fr.FeeAsset
		}
		if f.OID > 0 {
			oid = f.OID
		}
		if f.Time*1000 > lastTs {
			lastTs = f.Time * 1000
		}
		side = mapHLWireSide(f.Side)
		reports = append(reports, fr)
	}
	avgPx, _ := totalNotional.MulDivFloor(fixed.ScaleInt128, totalQty)
	return execution.OrderStatusReport{
		ClientOrderID: req.ClientOrderID, VenueOrderID: formatUintID(oid), InstrumentID: req.InstrumentID,
		Side: side, OrderType: spec.OrderLimit, State: spec.StateFilled,
		Qty: totalQty, FilledQty: totalQty, AvgFillPrice: avgPx, Fee: totalFee, FeeAsset: feeAsset,
		Fills: reports, UpdatedAtUs: lastTs,
	}, nil
}

func convertWireFill(f wireUserFill) (execution.FillReport, fixed.Int128, error) {
	qty, err := parseHyperDecimal(f.Sz)
	if err != nil {
		return execution.FillReport{}, fixed.Int128{}, err
	}
	px, err := parseHyperDecimal(f.Px)
	if err != nil {
		return execution.FillReport{}, fixed.Int128{}, err
	}
	fee, err := parseHyperDecimal(f.Fee)
	if err != nil {
		return execution.FillReport{}, fixed.Int128{}, err
	}
	notional, err := qty.MulDivFloor(px, fixed.ScaleInt128)
	if err != nil {
		return execution.FillReport{}, fixed.Int128{}, err
	}
	asset := spec.AssetID(f.FeeToken)
	if asset == "" {
		asset = spec.AssetUSDC
	}
	return execution.FillReport{
		VenueFillID: formatUintID(f.TID), Qty: qty, Price: px, Fee: fee, FeeAsset: asset, ExecutedAtUs: f.Time * 1000,
	}, notional, nil
}

func mapHLWireSide(s string) spec.Side {
	if strings.EqualFold(s, "B") || strings.EqualFold(s, "buy") {
		return spec.SideBuy
	}
	return spec.SideSell
}

func mapHLOrderStatus(raw string, filledQty fixed.Int128) spec.OrderState {
	lower := strings.ToLower(raw)
	switch {
	case lower == "open":
		if filledQty.Sign() > 0 {
			return spec.StatePartialFill
		}
		return spec.StateAcked
	case lower == "filled":
		return spec.StateFilled
	case strings.Contains(lower, "canceled") || lower == "scheduledcancel":
		return spec.StateCanceled
	case strings.Contains(lower, "rejected"):
		return spec.StateRejected
	default:
		return spec.StateUnknownSubmit
	}
}

func (c *Client) convertOpenOrderItem(it wireOpenOrderItem, dex string, filter map[spec.InstrumentID]bool) (execution.OrderStatusReport, bool, error) {
	id := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: stripDexPrefix(it.Coin, dex)}
	if len(filter) > 0 && !filter[id] {
		return execution.OrderStatusReport{}, false, nil
	}
	if !c.allowCoinForDex(id, dex) {
		return execution.OrderStatusReport{}, false, nil
	}
	remSz, err := parseHyperDecimal(it.Sz)
	if err != nil {
		return execution.OrderStatusReport{}, false, err
	}
	origSz := remSz
	if it.OrigSz != "" {
		if origSz, err = parseHyperDecimal(it.OrigSz); err != nil {
			return execution.OrderStatusReport{}, false, err
		}
	}
	limitPx, err := parseHyperDecimal(it.LimitPx)
	if err != nil {
		return execution.OrderStatusReport{}, false, err
	}
	filledQty, _ := origSz.Sub(remSz)
	state := spec.StateAcked
	if filledQty.Sign() > 0 {
		state = spec.StatePartialFill
	}
	return execution.OrderStatusReport{
		ClientOrderID: c.resolveCloid(it.Cloid), VenueOrderID: formatUintID(it.OID), InstrumentID: id,
		Side: mapHLWireSide(it.Side), OrderType: spec.OrderLimit, State: state,
		Qty: origSz, LimitPrice: limitPx, FilledQty: filledQty,
		CreatedAtUs: it.Timestamp * 1000, UpdatedAtUs: it.Timestamp * 1000,
	}, true, nil
}

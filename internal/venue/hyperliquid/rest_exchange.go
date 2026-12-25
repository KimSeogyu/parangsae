package hyperliquid

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

func (c *Client) SubmitOrder(ctx context.Context, req execution.SubmitOrderReq) (execution.SubmitOrderResp, error) {
	if req.Nonce == 0 || req.ExpiresAfterMs == 0 {
		return execution.SubmitOrderResp{}, execution.UsageError("direct SubmitOrder requires non-zero Nonce and ExpiresAfterMs")
	}
	if err := c.ensureAssetMeta(ctx, req.InstrumentID); err != nil {
		return execution.SubmitOrderResp{}, err
	}
	tx, err := c.PrepareAndSignOrder(req)
	if err != nil {
		return execution.SubmitOrderResp{}, err
	}
	return c.BroadcastSigned(ctx, tx)
}

func (c *Client) CancelOrder(ctx context.Context, req execution.CancelOrderReq) error {
	if req.Nonce == 0 {
		return execution.UsageError("direct CancelOrder requires non-zero Nonce")
	}
	if err := c.ensureAssetMeta(ctx, req.InstrumentID); err != nil {
		return err
	}
	tx, err := c.PrepareAndSignCancel(req)
	if err != nil {
		return err
	}
	_, err = c.BroadcastSigned(ctx, tx)
	return err
}

func (c *Client) PrepareAndSignCancel(req execution.CancelOrderReq) (execution.SignedTx, error) {
	if req.Nonce == 0 {
		return execution.SignedTx{}, &execution.VenueRejectError{
			Code: "missing_nonce", Message: "non-zero nonce required for cancel", Base: execution.ErrCancelRejected,
		}
	}
	meta, err := c.resolveAssetMeta(req.InstrumentID)
	if err != nil {
		return execution.SignedTx{}, &execution.VenueRejectError{Code: "unknown_asset", Message: err.Error(), Base: execution.ErrCancelRejected}
	}
	msgpackBytes, actionJSON, err := buildCancelPayload(meta.AssetID, req)
	if err != nil {
		return execution.SignedTx{}, err
	}
	c.rememberCloid(req.ClientOrderID)
	raw, err := c.signAndWrapEnvelope(signedWrapReq{
		actionJSON: actionJSON, msgpackBytes: msgpackBytes, nonce: req.Nonce,
	})
	if err != nil {
		return execution.SignedTx{}, err
	}
	return execution.SignedTx{ClientOrderID: req.ClientOrderID, Nonce: req.Nonce, RawPayload: raw}, nil
}

func buildCancelPayload(assetID uint32, req execution.CancelOrderReq) ([]byte, map[string]any, error) {
	if req.ClientOrderID != "" {
		cloid, err := execution.NormalizeCloid128(req.ClientOrderID)
		if err != nil {
			return nil, nil, &execution.VenueRejectError{Code: "invalid_cloid", Message: err.Error(), Base: execution.ErrCancelRejected}
		}
		wire := CancelByCloidWire{Asset: assetID, Cloid: cloid}
		return EncodeCancelByCloidAction([]CancelByCloidWire{wire}), map[string]any{
			"type":    "cancelByCloid",
			"cancels": []map[string]any{{"asset": assetID, "cloid": cloid}},
		}, nil
	}
	oid, ok := parseUint64Str(req.VenueOrderID)
	if !ok || oid == 0 {
		return nil, nil, &execution.VenueRejectError{Code: "missing_cancel_id", Message: "client_order_id or numeric venue_order_id required", Base: execution.ErrCancelRejected}
	}
	wire := CancelByOIDWire{Asset: assetID, OID: oid}
	return EncodeCancelByOIDAction([]CancelByOIDWire{wire}), map[string]any{
		"type":    "cancel",
		"cancels": []map[string]any{{"a": assetID, "o": oid}},
	}, nil
}

func (c *Client) PrepareAndSignScheduleCancel(nonce, deadlineMs uint64) (execution.SignedTx, error) {
	if nonce == 0 || deadlineMs == 0 {
		return execution.SignedTx{}, &execution.VenueRejectError{
			Code: "missing_nonce_or_deadline", Message: "non-zero nonce and deadlineMs required", Base: execution.ErrCancelRejected,
		}
	}
	msgpackBytes := EncodeScheduleCancelAction(deadlineMs)
	actionJSON := map[string]any{"type": "scheduleCancel", "time": deadlineMs}
	raw, err := c.signAndWrapEnvelope(signedWrapReq{
		actionJSON: actionJSON, msgpackBytes: msgpackBytes, nonce: nonce,
	})
	if err != nil {
		return execution.SignedTx{}, err
	}
	return execution.SignedTx{Nonce: nonce, RawPayload: raw}, nil
}

func (c *Client) BroadcastSigned(ctx context.Context, tx execution.SignedTx) (execution.SubmitOrderResp, error) {
	isCancel := isPriorityActionPayload(tx.RawPayload)
	rejectBase := execution.ErrOrderRejected
	if isCancel {
		rejectBase = execution.ErrCancelRejected
	}
	res, err := c.http.postExchange(ctx, tx.RawPayload, isCancel)
	if err != nil {
		if res.statusCode >= 400 && res.statusCode < 500 && res.statusCode != http.StatusTooManyRequests && res.statusCode != 418 {
			return execution.SubmitOrderResp{}, &execution.VenueRejectError{Code: fmt.Sprintf("http_%d", res.statusCode), Message: err.Error(), Base: rejectBase}
		}
		return execution.SubmitOrderResp{}, err
	}
	return decodeExchangeResponse(res.body, rejectBase, c.nowUs())
}

func isPriorityActionPayload(raw []byte) bool {
	var env struct {
		Action struct {
			Type string `json:"type"`
		} `json:"action"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return false
	}
	return env.Action.Type == "cancel" || env.Action.Type == "cancelByCloid" || env.Action.Type == "scheduleCancel"
}

func decodeExchangeResponse(body []byte, rejectBase error, nowUs int64) (execution.SubmitOrderResp, error) {
	var env struct {
		Status   string          `json:"status"`
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return execution.SubmitOrderResp{}, err
	}
	if env.Status != "ok" {
		var msg string
		if err := json.Unmarshal(env.Response, &msg); err != nil {
			msg = string(env.Response)
		}
		return execution.SubmitOrderResp{}, &execution.VenueRejectError{Code: "exchange_rejected", Message: msg, Base: rejectBase}
	}
	return parseExchangeOKData(env.Response, rejectBase, nowUs)
}

func parseExchangeOKData(rawResp json.RawMessage, rejectBase error, nowUs int64) (execution.SubmitOrderResp, error) {
	var body struct {
		Type string `json:"type"`
		Data struct {
			Statuses []json.RawMessage `json:"statuses"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawResp, &body); err != nil {
		return execution.SubmitOrderResp{}, err
	}
	if len(body.Data.Statuses) == 0 {
		return execution.SubmitOrderResp{AcceptedAtUs: nowUs}, nil
	}
	stRaw := strings.TrimSpace(string(body.Data.Statuses[0]))
	if stRaw == `"success"` {
		return execution.SubmitOrderResp{AcceptedAtUs: nowUs}, nil
	}
	var stObj struct {
		Resting *struct {
			OID uint64 `json:"oid"`
		} `json:"resting"`
		Filled *struct {
			OID uint64 `json:"oid"`
		} `json:"filled"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body.Data.Statuses[0], &stObj); err != nil {
		return execution.SubmitOrderResp{}, err
	}
	if stObj.Error != "" {
		return execution.SubmitOrderResp{}, &execution.VenueRejectError{Code: "order_rejected", Message: stObj.Error, Base: rejectBase}
	}
	var oid uint64
	if stObj.Resting != nil {
		oid = stObj.Resting.OID
	} else if stObj.Filled != nil {
		oid = stObj.Filled.OID
	}
	var venueOID string
	if oid > 0 {
		venueOID = formatUintID(oid)
	}
	return execution.SubmitOrderResp{VenueOrderID: venueOID, AcceptedAtUs: nowUs}, nil
}

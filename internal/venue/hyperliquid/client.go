package hyperliquid

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type Client struct {
	cfg        Config
	http       *httpTransport
	cloids     *cloidMap
	metaMu     sync.RWMutex
	metaByID   map[spec.InstrumentID]assetMetaEntry
	metaByCoin map[string]spec.InstrumentID
	nowFn      func() int64
}

func NewClient(cfg Config) (*Client, error) {
	if err := cfg.ValidateAndNormalize(); err != nil {
		return nil, err
	}
	tr, err := newHTTPTransport(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{
		cfg:        cfg,
		http:       tr,
		cloids:     newCloidMap(),
		metaByID:   make(map[spec.InstrumentID]assetMetaEntry),
		metaByCoin: make(map[string]spec.InstrumentID),
		nowFn:      func() int64 { return time.Now().UTC().UnixMicro() },
	}, nil
}

func NewVenuePorts(cfg Config) (execution.VenuePorts, error) {
	c, err := NewClient(cfg)
	if err != nil {
		return execution.VenuePorts{}, err
	}
	return execution.VenuePorts{
		Exec:   c,
		Signed: c,
		Feed:   NewWSFeed(c),
	}, nil
}

func (c *Client) rememberCloid(orig string) {
	if c != nil && c.cloids != nil {
		c.cloids.Remember(orig)
	}
}

func (c *Client) resolveCloid(wire string) string {
	if c != nil && c.cloids != nil {
		return c.cloids.Resolve(wire)
	}
	if wire == "" {
		return ""
	}
	norm, err := execution.NormalizeCloid128(wire)
	if err != nil {
		return wire
	}
	return norm
}

func (c *Client) nowUs() int64 {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now().UTC().UnixMicro()
}

func (c *Client) effectiveIDs(ids []spec.InstrumentID) []spec.InstrumentID {
	if len(ids) > 0 {
		return ids
	}
	return c.cfg.Universe
}

func (c *Client) resolveAssetMeta(id spec.InstrumentID) (assetMetaEntry, error) {
	c.metaMu.RLock()
	entry, ok := c.metaByID[id]
	c.metaMu.RUnlock()
	if ok {
		return entry, nil
	}
	return assetMetaEntry{}, &execution.VenueRejectError{
		Code: "unknown_asset", Message: fmt.Sprintf("hyperliquid asset metadata not loaded for %s", id), Base: execution.ErrOrderRejected,
	}
}

func (c *Client) ensureAssetMeta(ctx context.Context, id spec.InstrumentID) error {
	if _, err := c.resolveAssetMeta(id); err == nil {
		return nil
	}
	_, err := c.FetchVenueMeta(ctx, []spec.InstrumentID{id})
	return err
}

func (c *Client) PrepareAndSignOrder(req execution.SubmitOrderReq) (execution.SignedTx, error) {
	if req.Nonce == 0 || req.ExpiresAfterMs == 0 {
		return execution.SignedTx{}, &execution.VenueRejectError{
			Code: "missing_nonce_or_expiry", Message: "non-zero nonce and expiresAfter required", Base: execution.ErrOrderRejected,
		}
	}
	meta, err := c.resolveAssetMeta(req.InstrumentID)
	if err != nil {
		return execution.SignedTx{}, err
	}
	ow, err := c.buildOrderWire(req, meta)
	if err != nil {
		return execution.SignedTx{}, err
	}
	c.rememberCloid(req.ClientOrderID)
	msgpackBytes := EncodeOrderAction([]OrderWire{ow})
	actionJSON := buildOrderActionJSON(ow)
	raw, err := c.signAndWrapEnvelope(signedWrapReq{
		actionJSON: actionJSON, msgpackBytes: msgpackBytes, nonce: req.Nonce, expiresAfterMs: req.ExpiresAfterMs,
	})
	if err != nil {
		return execution.SignedTx{}, err
	}
	return execution.SignedTx{
		ClientOrderID: req.ClientOrderID, Nonce: req.Nonce, ExpiresAfterMs: req.ExpiresAfterMs, RawPayload: raw,
	}, nil
}

func (c *Client) buildOrderWire(req execution.SubmitOrderReq, meta assetMetaEntry) (OrderWire, error) {
	if req.OrderType == spec.OrderStopLimit {
		return OrderWire{}, &execution.VenueRejectError{Code: "unsupported_order_type", Message: "stop_limit unsupported", Base: execution.ErrOrderRejected}
	}
	limitPx, wireTIF, err := c.resolveOrderPriceAndTIF(req)
	if err != nil {
		return OrderWire{}, err
	}
	isBuy := req.Side == spec.SideBuy
	pxStr, err := FormatWirePrice(limitPx, meta.SzDecimals, isBuy, false)
	if err != nil {
		return OrderWire{}, err
	}
	szStr, err := FormatWireSize(req.Qty, meta.SzDecimals)
	if err != nil {
		return OrderWire{}, err
	}
	var cloid string
	if req.ClientOrderID != "" {
		if cloid, err = execution.NormalizeCloid128(req.ClientOrderID); err != nil {
			return OrderWire{}, &execution.VenueRejectError{Code: "invalid_cloid", Message: err.Error(), Base: execution.ErrOrderRejected}
		}
	}
	return OrderWire{
		Asset: meta.AssetID, IsBuy: isBuy, LimitPx: pxStr, Size: szStr, ReduceOnly: req.ReduceOnly, TIF: wireTIF, Cloid: cloid,
	}, nil
}

func (c *Client) resolveOrderPriceAndTIF(req execution.SubmitOrderReq) (fixed.Int128, string, error) {
	if req.OrderType == spec.OrderMarket {
		if req.MarkPrice.Sign() <= 0 {
			return fixed.Int128{}, "", &execution.VenueRejectError{Code: "missing_mark_price", Message: "market order requires positive MarkPrice", Base: execution.ErrOrderRejected}
		}
		slip := req.MaxSlippageBps
		if slip.Int64() <= 0 {
			slip = c.cfg.MaxSlippageBps
		}
		px, err := req.MarkPrice.ApplySlippage(slip, req.Side == spec.SideBuy)
		if err != nil {
			return fixed.Int128{}, "", &execution.VenueRejectError{Code: "invalid_price", Message: err.Error(), Base: execution.ErrOrderRejected}
		}
		return px, "Ioc", nil
	}
	if req.LimitPrice.Sign() <= 0 {
		return fixed.Int128{}, "", &execution.VenueRejectError{Code: "invalid_limit_price", Message: "limit order requires positive LimitPrice", Base: execution.ErrOrderRejected}
	}
	wireTIF, ok := mapHyperliquidTIF(req.TIF)
	if !ok {
		return fixed.Int128{}, "", &execution.VenueRejectError{Code: "unsupported_tif", Message: fmt.Sprintf("unsupported tif %q", req.TIF), Base: execution.ErrOrderRejected}
	}
	return req.LimitPrice, wireTIF, nil
}

func mapHyperliquidTIF(tif spec.TimeInForce) (string, bool) {
	switch tif {
	case spec.TIFGTC:
		return "Gtc", true
	case spec.TIFIOC:
		return "Ioc", true
	case spec.TIFPostOnly:
		return "Alo", true
	default:
		return "", false
	}
}

type signedWrapReq struct {
	actionJSON     map[string]any
	msgpackBytes   []byte
	nonce          uint64
	expiresAfterMs uint64
}

func (c *Client) signAndWrapEnvelope(r signedWrapReq) ([]byte, error) {
	vaultBytes, err := c.cfg.Creds.VaultBytes()
	if err != nil {
		return nil, err
	}
	sig, _, err := SignL1Action(c.cfg.Creds.AgentPrivateKey, SignActionReq{
		Env: c.cfg.Realm.Env, MsgpackAction: r.msgpackBytes, Nonce: r.nonce,
		VaultBytes: vaultBytes, ExpiresAfterMs: r.expiresAfterMs,
	})
	if err != nil {
		return nil, err
	}
	env := map[string]any{
		"action":    r.actionJSON,
		"nonce":     r.nonce,
		"signature": sig,
	}
	if c.cfg.Creds.VaultAddress != "" {
		env["vaultAddress"] = strings.ToLower(c.cfg.Creds.VaultAddress)
	}
	if r.expiresAfterMs > 0 {
		env["expiresAfter"] = r.expiresAfterMs
	}
	return json.Marshal(env)
}

func buildOrderActionJSON(ow OrderWire) map[string]any {
	orderObj := map[string]any{
		"a": ow.Asset,
		"b": ow.IsBuy,
		"p": ow.LimitPx,
		"s": ow.Size,
		"r": ow.ReduceOnly,
		"t": map[string]any{"limit": map[string]any{"tif": ow.TIF}},
	}
	if ow.Cloid != "" {
		orderObj["c"] = ow.Cloid
	}
	return map[string]any{
		"type":     "order",
		"orders":   []map[string]any{orderObj},
		"grouping": "na",
	}
}

package kis

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type kisOrderResponse struct {
	RtCd   string `json:"rt_cd"`
	MsgCd  string `json:"msg_cd"`
	Msg1   string `json:"msg1"`
	Output struct {
		KrxfwdgOrdOrgno string `json:"KRX_FWDG_ORD_ORGNO"`
		Odno            string `json:"ODNO"`
	} `json:"output"`
}

func resolveOrderTRID(env spec.Env, side spec.Side) (string, error) {
	switch side {
	case spec.SideBuy:
		if env == spec.EnvLive {
			return "TTTC0802U", nil
		}
		return "VTTC0802U", nil
	case spec.SideSell:
		if env == spec.EnvLive {
			return "TTTC0801U", nil
		}
		return "VTTC0801U", nil
	default:
		return "", fmt.Errorf("invalid order side %q", side)
	}
}

func limitOrdDvsn(tif spec.TimeInForce) (string, error) {
	switch tif {
	case "", spec.TIFDay, spec.TIFMOO:
		return "00", nil
	case spec.TIFIOC:
		return "11", nil
	case spec.TIFFOK:
		return "12", nil
	case spec.TIFMOC:
		return "02", nil
	default:
		return "", fmt.Errorf("unsupported limit time-in-force %q", tif)
	}
}

func marketOrdDvsn(tif spec.TimeInForce) (string, error) {
	switch tif {
	case "", spec.TIFDay, spec.TIFMOO, spec.TIFMOC:
		return "01", nil
	case spec.TIFIOC:
		return "13", nil
	case spec.TIFFOK:
		return "14", nil
	default:
		return "", fmt.Errorf("unsupported market time-in-force %q", tif)
	}
}

func resolveLimitOrderPricing(req execution.SubmitOrderReq, board spec.Board) (string, string, error) {
	won, err := req.LimitPrice.WholeInt64()
	exact, _ := fixed.Int128FromInt(won)
	if err != nil || won <= 0 || exact != req.LimitPrice {
		return "", "", fmt.Errorf("limit order requires positive integer KRW limit price")
	}
	effBoard := board
	if effBoard == "" {
		effBoard = spec.BoardKOSPI
		if req.InstrumentID.MarketType == spec.MarketETF {
			effBoard = spec.BoardETF
		}
	}
	if !spec.IsOnKRXTickGrid(req.LimitPrice, effBoard, currentKSTDate()) {
		return "", "", fmt.Errorf("limit price %s off KRX tick grid for %s", req.LimitPrice, effBoard)
	}
	dvsn, err := limitOrdDvsn(req.TIF)
	if err != nil {
		return "", "", err
	}
	return dvsn, strconv.FormatInt(won, 10), nil
}

func resolveOrderPricing(req execution.SubmitOrderReq, board spec.Board) (string, string, error) {
	switch req.OrderType {
	case spec.OrderLimit:
		return resolveLimitOrderPricing(req, board)
	case spec.OrderMarket:
		if !req.LimitPrice.IsZero() {
			return "", "", fmt.Errorf("market order must not set limit price")
		}
		dvsn, err := marketOrdDvsn(req.TIF)
		if err != nil {
			return "", "", err
		}
		return dvsn, "0", nil
	default:
		return "", "", fmt.Errorf("unsupported order type %q", req.OrderType)
	}
}

type OrderWireParams struct {
	WholeQty int64
	OrdDvsn  string
	OrdUnpr  string
}

func ValidateOrderConstraints(req execution.SubmitOrderReq, board spec.Board) (OrderWireParams, error) {
	if req.InstrumentID.VenueID != spec.VenueIDKRX {
		return OrderWireParams{}, fmt.Errorf("unsupported venue %q", req.InstrumentID.VenueID)
	}
	if req.InstrumentID.MarketType != spec.MarketEquity && req.InstrumentID.MarketType != spec.MarketETF {
		return OrderWireParams{}, fmt.Errorf("unsupported KRX market type %q", req.InstrumentID.MarketType)
	}
	if err := validateKRXSymbol(req.InstrumentID.NativeSymbol); err != nil {
		return OrderWireParams{}, err
	}
	if !req.StopPrice.IsZero() {
		return OrderWireParams{}, fmt.Errorf("stop price unsupported by KIS cash order API")
	}
	wholeQty, err := req.Qty.WholeInt64()
	exactQty, _ := fixed.Int128FromInt(wholeQty)
	if err != nil || wholeQty <= 0 || exactQty != req.Qty {
		return OrderWireParams{}, fmt.Errorf("invalid KRX integer share qty %s", req.Qty)
	}
	ordDvsn, ordUnpr, err := resolveOrderPricing(req, board)
	if err != nil {
		return OrderWireParams{}, err
	}
	return OrderWireParams{WholeQty: wholeQty, OrdDvsn: ordDvsn, OrdUnpr: ordUnpr}, nil
}

func (c *Client) decodeOrderPostResponse(op string, res httpResult) (kisOrderResponse, bool, error) {
	if res.statusCode != http.StatusOK {
		if res.statusCode == http.StatusUnauthorized || isExpiredTokenBody(res.body) {
			c.invalidateToken(res.token)
		}
		return kisOrderResponse{}, false, c.apiErrorWithToken(op, res)
	}
	var out kisOrderResponse
	if err := json.Unmarshal(res.body, &out); err != nil {
		return kisOrderResponse{}, false, err
	}
	if out.RtCd == "0" {
		return out, false, nil
	}
	if isExpiredTokenCode(out.MsgCd) || isExpiredTokenBody(res.body) {
		c.invalidateToken(res.token)
		return kisOrderResponse{}, false, c.apiErrorWithToken(op, res)
	}
	if !isDefinitiveOrderReject(out.MsgCd, out.Msg1) {
		return kisOrderResponse{}, false, c.apiErrorWithToken(op, res)
	}
	return out, true, nil
}

func orderRejectError(code, msg string, base error) error {
	return &execution.VenueRejectError{Code: code, Message: msg, Base: base}
}

func (c *Client) SubmitOrder(ctx context.Context, req execution.SubmitOrderReq) (execution.SubmitOrderResp, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.ClientOrderID) == "" {
		return execution.SubmitOrderResp{}, orderRejectError("INVALID_ORDER", "empty client_order_id", execution.ErrOrderRejected)
	}
	board := c.cfg.boards[req.InstrumentID]
	wire, err := ValidateOrderConstraints(req, board)
	if err != nil {
		return execution.SubmitOrderResp{}, orderRejectError("INVALID_ORDER", err.Error(), execution.ErrOrderRejected)
	}
	trID, err := resolveOrderTRID(c.cfg.env, req.Side)
	if err != nil {
		return execution.SubmitOrderResp{}, orderRejectError("INVALID_ORDER", err.Error(), execution.ErrOrderRejected)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	payload := map[string]string{
		"CANO":         c.cfg.accountNo,
		"ACNT_PRDT_CD": c.cfg.prodCode,
		"PDNO":         req.InstrumentID.NativeSymbol,
		"ORD_DVSN":     wire.OrdDvsn,
		"ORD_QTY":      strconv.FormatInt(wire.WholeQty, 10),
		"ORD_UNPR":     wire.OrdUnpr,
	}
	post, err := c.buildTradingPost(ctx, "/uapi/domestic-stock/v1/trading/order-cash", trID, payload)
	if err != nil {
		return execution.SubmitOrderResp{}, err
	}
	res, err := c.sendTradingPost(post)
	if err != nil {
		return execution.SubmitOrderResp{}, err
	}
	out, rejected, err := c.decodeOrderPostResponse("order", res)
	if err != nil {
		return execution.SubmitOrderResp{}, err
	}
	if rejected {
		reason := c.scrubWithToken(formatKISRejectReason(out.MsgCd, out.Msg1), res.token)
		return execution.SubmitOrderResp{}, orderRejectError(strings.TrimSpace(out.MsgCd), reason, execution.ErrOrderRejected)
	}
	odno := strings.TrimSpace(out.Output.Odno)
	if odno == "" {
		return execution.SubmitOrderResp{}, fmt.Errorf("%w: empty ODNO in order response", ErrAPIRejected)
	}
	return execution.SubmitOrderResp{
		VenueOrderID: formatVenueOrderID(out.Output.KrxfwdgOrdOrgno, odno),
		AcceptedAtUs: time.Now().UTC().UnixMicro(),
	}, nil
}

func (c *Client) CancelOrder(ctx context.Context, req execution.CancelOrderReq) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.ClientOrderID) == "" {
		return orderRejectError("INVALID_CANCEL", "empty client_order_id", execution.ErrCancelRejected)
	}
	orgNo, odno := splitVenueOrderID(req.VenueOrderID)
	if odno == "" {
		return orderRejectError("INVALID_CANCEL", "empty venue_order_id", execution.ErrCancelRejected)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	trID := "VTTC0803U"
	if c.cfg.env == spec.EnvLive {
		trID = "TTTC0803U"
	}
	payload := map[string]string{
		"CANO":               c.cfg.accountNo,
		"ACNT_PRDT_CD":       c.cfg.prodCode,
		"KRX_FWDG_ORD_ORGNO": orgNo,
		"ORGN_ODNO":          odno,
		"ORD_DVSN":           "00",
		"RVSE_CNCL_DVSN_CD":  "02",
		"ORD_QTY":            "0",
		"ORD_UNPR":           "0",
		"QTY_ALL_ORD_YN":     "Y",
	}
	post, err := c.buildPriorityTradingPost(ctx, "/uapi/domestic-stock/v1/trading/order-rvsecncl", trID, payload)
	if err != nil {
		return err
	}
	res, err := c.sendTradingPost(post)
	if err != nil {
		return err
	}
	out, rejected, err := c.decodeOrderPostResponse("cancel", res)
	if err != nil {
		return err
	}
	if rejected {
		reason := c.scrubWithToken(formatKISRejectReason(out.MsgCd, out.Msg1), res.token)
		return orderRejectError(strings.TrimSpace(out.MsgCd), reason, execution.ErrCancelRejected)
	}
	return nil
}

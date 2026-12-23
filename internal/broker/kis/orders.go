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
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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

func resolveOrderTRID(mode execution.Mode, side ledger.Side) (string, error) {
	switch side {
	case ledger.SideBuy:
		if mode == execution.ModeLive {
			return "TTTC0802U", nil
		}
		return "VTTC0802U", nil
	case ledger.SideSell:
		if mode == execution.ModeLive {
			return "TTTC0801U", nil
		}
		return "VTTC0801U", nil
	default:
		return "", fmt.Errorf("%w: invalid order side %d", execution.ErrInvalidOrder, side)
	}
}

func resolveOrderPricing(req execution.OrderRequest) (string, string, error) {
	switch req.Type {
	case execution.OrderLimit:
		if req.LimitPrice.Ticks() <= 0 || req.LimitPrice.Ticks()%fixed.Scale != 0 {
			return "", "", fmt.Errorf("%w: limit order requires positive integer KRW limit price", execution.ErrInvalidOrder)
		}
		effMarket := req.Market
		if effMarket == 0 {
			effMarket = instrument.MarketKRXKOSPI
		}
		effDate := req.Date
		if effDate.IsZero() {
			effDate = currentKSTDate()
		}
		if !instrument.IsOnKRXTickGrid(req.LimitPrice, effMarket, effDate) {
			return "", "", fmt.Errorf("%w: limit price %d off KRX tick grid", execution.ErrInvalidOrder, req.LimitPrice.Ticks())
		}
		return "00", strconv.FormatInt(req.LimitPrice.Ticks()/fixed.Scale, 10), nil
	case execution.OrderMarket:
		if !req.LimitPrice.IsZero() {
			return "", "", fmt.Errorf("%w: market order must not set limit price", execution.ErrInvalidOrder)
		}
		return "01", "0", nil
	default:
		return "", "", fmt.Errorf("%w: invalid order type %d", execution.ErrInvalidOrder, req.Type)
	}
}

func ValidateOrderConstraints(req execution.OrderRequest) error {
	if err := validateKRXSymbol(req.Symbol); err != nil {
		return fmt.Errorf("%w: %w", execution.ErrInvalidOrder, err)
	}
	if strings.TrimSpace(req.LocateID) != "" {
		return fmt.Errorf("%w: locate_id unsupported by KIS cash order API", execution.ErrInvalidOrder)
	}
	if req.ReduceOnly && req.Side == ledger.SideBuy {
		return fmt.Errorf("%w: reduce_only buy unsupported by KIS cash order API", execution.ErrInvalidOrder)
	}
	if !req.StopPrice.IsZero() {
		return fmt.Errorf("%w: stop price unsupported by KIS cash order API", execution.ErrInvalidOrder)
	}
	if req.Market != 0 && !instrument.IsKRXExchangeMarket(req.Market) {
		return fmt.Errorf("%w: unsupported KRX market %d", execution.ErrInvalidOrder, req.Market)
	}
	if req.Qty.Ticks() <= 0 || req.Qty.Ticks()%fixed.Scale != 0 {
		return fmt.Errorf("%w: invalid KRX order qty ticks %d", execution.ErrInvalidOrder, req.Qty.Ticks())
	}
	if req.TIF == execution.TIFGTC || (req.TIF != 0 && req.TIF != execution.TIFDay) {
		return fmt.Errorf("%w: unsupported time-in-force %d", execution.ErrInvalidOrder, req.TIF)
	}
	return nil
}

type kisOrderParams struct {
	trID    string
	ordDvsn string
	ordUnpr string
}

func (c *Client) orderParams(req execution.OrderRequest) (kisOrderParams, error) {
	if err := ValidateOrderConstraints(req); err != nil {
		return kisOrderParams{}, err
	}
	trID, err := resolveOrderTRID(c.cfg.Mode, req.Side)
	if err != nil {
		return kisOrderParams{}, err
	}
	ordDvsn, ordUnpr, err := resolveOrderPricing(req)
	if err != nil {
		return kisOrderParams{}, err
	}
	return kisOrderParams{trID: trID, ordDvsn: ordDvsn, ordUnpr: ordUnpr}, nil
}

func (c *Client) ValidateOrder(req execution.OrderRequest) error {
	_, err := c.orderParams(req)
	return err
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

func (c *Client) SubmitOrder(ctx context.Context, reqOrder execution.OrderRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	params, err := c.orderParams(reqOrder)
	if err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: %w", execution.ErrOrderNotSent, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	payload := map[string]string{
		"CANO":         c.cfg.AccountNo,
		"ACNT_PRDT_CD": c.cfg.ProdCode,
		"PDNO":         reqOrder.Symbol,
		"ORD_DVSN":     params.ordDvsn,
		"ORD_QTY":      strconv.FormatInt(reqOrder.Qty.WholeInt(), 10),
		"ORD_UNPR":     params.ordUnpr,
	}
	post, err := c.prepareTradingPost(ctx, "/uapi/domestic-stock/v1/trading/order-cash", params.trID, payload)
	if err != nil {
		return execution.OrderReport{}, err
	}
	res, err := c.sendTradingPost(post)
	if err != nil {
		return execution.OrderReport{}, err
	}
	out, rejected, err := c.decodeOrderPostResponse("order", res)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if rejected {
		reason := c.scrubWithToken(formatKISRejectReason(out.MsgCd, out.Msg1), res.token)
		return execution.OrderReport{
			ClientOrderID: reqOrder.ClientOrderID,
			State:         execution.StateRejected,
			RejectReason:  reason,
		}, fmt.Errorf("%w: %w: %s", execution.ErrOrderRejected, ErrAPIRejected, reason)
	}
	odno := strings.TrimSpace(out.Output.Odno)
	if odno == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: empty ODNO in order response", ErrAPIRejected)
	}
	return execution.OrderReport{
		ClientOrderID: reqOrder.ClientOrderID,
		BrokerOrgNo:   strings.TrimSpace(out.Output.KrxfwdgOrdOrgno),
		BrokerOrderID: odno,
		State:         execution.StateAcked,
		Timestamp:     timeline.UtcMicros(time.Now().UTC().UnixMicro()),
	}, nil
}

func (c *Client) queryCanceledReport(ctx context.Context, req execution.CancelRequest, orgNo, brokerOrdID string) (execution.OrderReport, error) {
	qRep, err := c.QueryOrder(ctx, execution.QueryOrderRequest{
		ClientOrderID: req.ClientOrderID,
		BrokerOrgNo:   orgNo,
		BrokerOrderID: brokerOrdID,
		Date:          req.Date,
	})
	if err != nil {
		return execution.OrderReport{}, err
	}
	outOrg := qRep.BrokerOrgNo
	if outOrg == "" {
		outOrg = orgNo
	}
	return execution.OrderReport{
		ClientOrderID:   req.ClientOrderID,
		BrokerOrgNo:     outOrg,
		BrokerOrderID:   brokerOrdID,
		State:           qRep.State,
		FilledQty:       qRep.FilledQty,
		AvgFillPrice:    qRep.AvgFillPrice,
		CumFillNotional: qRep.CumFillNotional,
		Timestamp:       timeline.UtcMicros(time.Now().UTC().UnixMicro()),
	}, nil
}

func (c *Client) CancelOrder(ctx context.Context, req execution.CancelRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.ClientOrderID) == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	brokerOrdID := strings.TrimSpace(req.BrokerOrderID)
	if brokerOrdID == "" {
		return execution.OrderReport{}, fmt.Errorf("%w: empty broker order id", execution.ErrInvalidOrder)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	trID := "VTTC0803U"
	if c.cfg.Mode == execution.ModeLive {
		trID = "TTTC0803U"
	}
	orgNo := strings.TrimSpace(req.BrokerOrgNo)
	payload := map[string]string{
		"CANO":               c.cfg.AccountNo,
		"ACNT_PRDT_CD":       c.cfg.ProdCode,
		"KRX_FWDG_ORD_ORGNO": orgNo,
		"ORGN_ODNO":          brokerOrdID,
		"ORD_DVSN":           "00",
		"RVSE_CNCL_DVSN_CD":  "02",
		"ORD_QTY":            "0",
		"ORD_UNPR":           "0",
		"QTY_ALL_ORD_YN":     "Y",
	}
	post, err := c.prepareTradingPost(ctx, "/uapi/domestic-stock/v1/trading/order-rvsecncl", trID, payload)
	if err != nil {
		return execution.OrderReport{}, err
	}
	res, err := c.sendTradingPost(post)
	if err != nil {
		return execution.OrderReport{}, err
	}
	out, rejected, err := c.decodeOrderPostResponse("cancel", res)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if rejected {
		return execution.OrderReport{}, fmt.Errorf("%w: %s", execution.ErrCancelDenied, c.scrubWithToken(formatKISRejectReason(out.MsgCd, out.Msg1), res.token))
	}
	if orgNo == "" {
		orgNo = strings.TrimSpace(out.Output.KrxfwdgOrdOrgno)
	}
	return c.queryCanceledReport(ctx, req, orgNo, brokerOrdID)
}

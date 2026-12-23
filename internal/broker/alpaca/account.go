package alpaca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type alpacaAccountResponse struct {
	Currency string       `json:"currency"`
	Cash     decimalTicks `json:"cash"`
}

type alpacaPositionResponse struct {
	Symbol string       `json:"symbol"`
	Qty    decimalTicks `json:"qty"`
	Side   string       `json:"side"`
}

func (c *Client) fetchAccountCash(ctx context.Context) (fixed.Cash, error) {
	res, err := c.doGet(ctx, c.cfg.BaseURL+"/v2/account")
	if err != nil {
		return fixed.Cash{}, err
	}
	if res.statusCode != http.StatusOK {
		return fixed.Cash{}, c.apiError("account", res.statusCode, res.body)
	}
	var out alpacaAccountResponse
	if err := json.Unmarshal(res.body, &out); err != nil {
		return fixed.Cash{}, fmt.Errorf("%w: decode account: %w", execution.ErrPayloadInvalid, err)
	}
	if ccy := strings.ToUpper(strings.TrimSpace(out.Currency)); ccy != "" && ccy != string(ledger.CurrencyUSD) {
		return fixed.Cash{}, fmt.Errorf("%w: unsupported Alpaca account currency %q", execution.ErrPayloadInvalid, out.Currency)
	}
	if !out.Cash.set {
		return fixed.Cash{}, fmt.Errorf("%w: missing cash field in account response", execution.ErrPayloadInvalid)
	}
	return fixed.NewCash(out.Cash.ticks), nil
}

func (c *Client) fetchPositions(ctx context.Context) (map[string]fixed.Qty, map[string]fixed.SignedQty, error) {
	res, err := c.doGet(ctx, c.cfg.BaseURL+"/v2/positions")
	if err != nil {
		return nil, nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, nil, c.apiError("positions", res.statusCode, res.body)
	}
	var rows []alpacaPositionResponse
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return nil, nil, fmt.Errorf("%w: decode positions: %w", execution.ErrPayloadInvalid, err)
	}
	pos := make(map[string]fixed.Qty)
	signed := make(map[string]fixed.SignedQty)
	for _, r := range rows {
		sym := strings.TrimSpace(r.Symbol)
		if sym == "" {
			return nil, nil, fmt.Errorf("%w: position row with empty symbol", execution.ErrPayloadInvalid)
		}
		if _, dup := signed[sym]; dup {
			return nil, nil, fmt.Errorf("%w: duplicate position row for %s", execution.ErrPayloadInvalid, sym)
		}
		if err := applyPositionRow(pos, signed, sym, r); err != nil {
			return nil, nil, err
		}
	}
	return pos, signed, nil
}

func applyPositionRow(pos map[string]fixed.Qty, signed map[string]fixed.SignedQty, sym string, r alpacaPositionResponse) error {
	ticks := r.Qty.ticks
	if strings.EqualFold(strings.TrimSpace(r.Side), "short") && ticks > 0 {
		ticks = -ticks
	}
	if ticks == 0 {
		return nil
	}
	signed[sym] = fixed.NewSignedQty(ticks)
	if ticks > 0 {
		q, err := fixed.NewQty(ticks)
		if err != nil {
			return err
		}
		pos[sym] = q
	}
	return nil
}

func parseOrderSide(raw string) (ledger.Side, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "buy":
		return ledger.SideBuy, nil
	case "sell":
		return ledger.SideSell, nil
	default:
		return 0, fmt.Errorf("%w: unknown order side %q", execution.ErrPayloadInvalid, raw)
	}
}

func (c *Client) fetchOpenOrders(ctx context.Context) ([]execution.OpenBrokerOrder, error) {
	u := fmt.Sprintf("%s/v2/orders?status=open&limit=%d", c.cfg.BaseURL, maxOpenOrders)
	res, err := c.doGet(ctx, u)
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, c.apiError("open_orders", res.statusCode, res.body)
	}
	var rows []alpacaOrderResponse
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return nil, fmt.Errorf("%w: decode open orders: %w", execution.ErrPayloadInvalid, err)
	}
	out := make([]execution.OpenBrokerOrder, 0, len(rows))
	for _, r := range rows {
		o, include, err := openOrderFromAlpaca(r)
		if err != nil {
			return nil, err
		}
		if include {
			out = append(out, o)
		}
	}
	return out, nil
}

func openOrderFromAlpaca(r alpacaOrderResponse) (execution.OpenBrokerOrder, bool, error) {
	side, err := parseOrderSide(r.Side)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	ordQty, err := fixed.NewQty(r.Qty.ticks)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	fillQty, err := fixed.NewQty(r.FilledQty.ticks)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	remTicks := ordQty.Ticks() - fillQty.Ticks()
	if remTicks <= 0 {
		return execution.OpenBrokerOrder{}, false, nil
	}
	remQty, err := fixed.NewQty(remTicks)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	return execution.OpenBrokerOrder{
		BrokerOrderID: strings.TrimSpace(r.ID),
		Symbol:        strings.TrimSpace(r.Symbol),
		Side:          side,
		OrderQty:      ordQty,
		FilledQty:     fillQty,
		RemainingQty:  remQty,
	}, true, nil
}

func (c *Client) FetchAccountState(ctx context.Context) (execution.AccountState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cash, err := c.fetchAccountCash(ctx)
	if err != nil {
		return execution.AccountState{}, err
	}
	positions, signedPositions, err := c.fetchPositions(ctx)
	if err != nil {
		return execution.AccountState{}, err
	}
	openOrders, err := c.fetchOpenOrders(ctx)
	if err != nil {
		return execution.AccountState{}, err
	}
	return execution.AccountState{
		Cash: cash,
		CurrencyCash: map[ledger.Currency]fixed.Cash{
			ledger.CurrencyUSD: cash,
		},
		Positions:       positions,
		SignedPositions: signedPositions,
		OpenOrders:      openOrders,
	}, nil
}

func (c *Client) QueryUnattributedOrder(ctx context.Context, q execution.UnattributedOrderQuery) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(q.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	if strings.TrimSpace(q.Symbol) == "" || (q.Side != ledger.SideBuy && q.Side != ledger.SideSell) || q.OrderQty.Ticks() <= 0 {
		return execution.OrderReport{}, execution.ErrInvalidOrder
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	ao, err := c.lookupOrderByClientID(ctx, cid)
	if err == nil {
		if q.ExcludeBrokerOrderIDs == nil || !q.ExcludeBrokerOrderIDs[strings.TrimSpace(ao.ID)] {
			return orderReportFromAlpaca(ao, cid, false)
		}
		return execution.OrderReport{}, execution.ErrOrderNotFound
	}
	if !errors.Is(err, execution.ErrOrderNotFound) {
		return execution.OrderReport{}, err
	}
	return c.searchUnattributedOrders(ctx, cid, q)
}

func (c *Client) searchUnattributedOrders(ctx context.Context, cid string, q execution.UnattributedOrderQuery) (execution.OrderReport, error) {
	u := fmt.Sprintf("%s/v2/orders?status=all&symbols=%s&limit=%d", c.cfg.BaseURL, url.QueryEscape(strings.TrimSpace(q.Symbol)), maxOpenOrders)
	res, err := c.doGet(ctx, u)
	if err != nil {
		return execution.OrderReport{}, err
	}
	if res.statusCode != http.StatusOK {
		return execution.OrderReport{}, c.apiError("search_orders", res.statusCode, res.body)
	}
	var rows []alpacaOrderResponse
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return execution.OrderReport{}, fmt.Errorf("%w: decode orders: %w", execution.ErrPayloadInvalid, err)
	}
	var matches []alpacaOrderResponse
	for _, r := range rows {
		if matchUnattributedAlpaca(r, q) {
			matches = append(matches, r)
		}
	}
	switch len(matches) {
	case 0:
		return execution.OrderReport{}, execution.ErrOrderNotFound
	case 1:
		return orderReportFromAlpaca(matches[0], cid, false)
	default:
		return execution.OrderReport{}, fmt.Errorf("%w: %d matching unattributed Alpaca orders", execution.ErrAmbiguousOrder, len(matches))
	}
}

func matchUnattributedAlpaca(r alpacaOrderResponse, q execution.UnattributedOrderQuery) bool {
	if q.ExcludeBrokerOrderIDs != nil && q.ExcludeBrokerOrderIDs[strings.TrimSpace(r.ID)] {
		return false
	}
	if strings.TrimSpace(r.Symbol) != strings.TrimSpace(q.Symbol) {
		return false
	}
	side, err := parseOrderSide(r.Side)
	if err != nil || side != q.Side || r.Qty.ticks != q.OrderQty.Ticks() {
		return false
	}
	if q.SentAtMicros <= 0 {
		return true
	}
	tsRaw := r.SubmittedAt
	if tsRaw == "" {
		tsRaw = r.CreatedAt
	}
	if strings.TrimSpace(tsRaw) == "" {
		return false
	}
	ts, err := time.Parse(time.RFC3339Nano, tsRaw)
	if err != nil {
		return false
	}
	us := int64(timeline.UtcMicros(ts.UTC().UnixMicro()))
	return us >= int64(q.SentAtMicros)-unattributedSkewBeforeUs && us <= int64(q.SentAtMicros)+unattributedSkewAfterUs
}

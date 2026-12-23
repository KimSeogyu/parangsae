package binance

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
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

type spotBalanceRow struct {
	Asset  string `json:"asset"`
	Free   string `json:"free"`
	Locked string `json:"locked"`
}

type spotAccountResp struct {
	Balances []spotBalanceRow `json:"balances"`
}

type perpAssetRow struct {
	Asset         string `json:"asset"`
	WalletBalance string `json:"walletBalance"`
}

type perpPositionRow struct {
	Symbol      string `json:"symbol"`
	PositionAmt string `json:"positionAmt"`
}

type perpAccountResp struct {
	Assets    []perpAssetRow    `json:"assets"`
	Positions []perpPositionRow `json:"positions"`
}

func (c *Client) FetchAccountState(ctx context.Context) (execution.AccountState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var state execution.AccountState
	var err error
	if c.cfg.Venue == VenuePerp {
		state, err = c.fetchPerpAccountState(ctx)
	} else {
		state, err = c.fetchSpotAccountState(ctx)
	}
	if err != nil {
		return execution.AccountState{}, err
	}
	openOrders, err := c.fetchOpenBrokerOrders(ctx)
	if err != nil {
		return execution.AccountState{}, err
	}
	state.OpenOrders = openOrders
	return state, nil
}

func (c *Client) resolveSpotSymbol(asset string) string {
	upper := strings.ToUpper(strings.TrimSpace(asset))
	c.symMu.RLock()
	mapped := c.assetSymbols[upper]
	c.symMu.RUnlock()
	if mapped != "" {
		return mapped
	}
	return upper + string(c.cfg.QuoteCurrency)
}

func (c *Client) fetchSpotAccountState(ctx context.Context) (execution.AccountState, error) {
	res, err := c.getSigned(ctx, "/api/v3/account", nil)
	if err != nil {
		return execution.AccountState{}, err
	}
	if res.statusCode != http.StatusOK {
		return execution.AccountState{}, c.apiError("spot_account", res)
	}
	var out spotAccountResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return execution.AccountState{}, fmt.Errorf("%w: decode spot account: %w", execution.ErrPayloadInvalid, err)
	}
	return c.buildSpotAccountState(out)
}

func (c *Client) buildSpotAccountState(out spotAccountResp) (execution.AccountState, error) {
	quoteCcy := c.cfg.QuoteCurrency
	ccyCash := map[ledger.Currency]fixed.Cash{quoteCcy: {}}
	positions := make(map[string]fixed.Qty)
	signedPos := make(map[string]fixed.SignedQty)

	for _, b := range out.Balances {
		asset := strings.ToUpper(strings.TrimSpace(b.Asset))
		if asset == "" {
			continue
		}
		totalTicks, err := sumFreeLockedTicks(b.Free, b.Locked, asset)
		if err != nil {
			return execution.AccountState{}, err
		}
		ccy := ledger.Currency(asset)
		if ledger.ValidCurrency(ccy) {
			if err := accumulateCurrencyCash(ccyCash, ccy, totalTicks); err != nil {
				return execution.AccountState{}, err
			}
			continue
		}
		if totalTicks <= 0 {
			continue
		}
		if err := accumulateSpotPosition(positions, signedPos, c.resolveSpotSymbol(asset), totalTicks); err != nil {
			return execution.AccountState{}, err
		}
	}
	return execution.AccountState{
		Cash:            ccyCash[quoteCcy],
		CurrencyCash:    ccyCash,
		Positions:       positions,
		SignedPositions: signedPos,
	}, nil
}

func sumFreeLockedTicks(freeRaw, lockedRaw, asset string) (int64, error) {
	freeTicks, err := parseBinanceDecimalTrunc(freeRaw)
	if err != nil {
		return 0, fmt.Errorf("%w: balance %s free %q: %w", execution.ErrPayloadInvalid, asset, freeRaw, err)
	}
	lockedTicks, err := parseBinanceDecimalTrunc(lockedRaw)
	if err != nil {
		return 0, fmt.Errorf("%w: balance %s locked %q: %w", execution.ErrPayloadInvalid, asset, lockedRaw, err)
	}
	return fixed.CheckedAdd(freeTicks, lockedTicks)
}

func accumulateCurrencyCash(dst map[ledger.Currency]fixed.Cash, ccy ledger.Currency, delta int64) error {
	next, err := fixed.CheckedAdd(dst[ccy].Ticks(), delta)
	if err != nil {
		return err
	}
	dst[ccy] = fixed.NewCash(next)
	return nil
}

func accumulateSpotPosition(pos map[string]fixed.Qty, signed map[string]fixed.SignedQty, sym string, delta int64) error {
	nextTicks, err := fixed.CheckedAdd(pos[sym].Ticks(), delta)
	if err != nil {
		return err
	}
	q, err := fixed.NewQty(nextTicks)
	if err != nil {
		return err
	}
	pos[sym] = q
	signed[sym] = q.Signed()
	return nil
}

func (c *Client) fetchPerpAccountState(ctx context.Context) (execution.AccountState, error) {
	res, err := c.getSigned(ctx, "/fapi/v2/account", nil)
	if err != nil {
		return execution.AccountState{}, err
	}
	if res.statusCode != http.StatusOK {
		return execution.AccountState{}, c.apiError("perp_account", res)
	}
	var out perpAccountResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return execution.AccountState{}, fmt.Errorf("%w: decode perp account: %w", execution.ErrPayloadInvalid, err)
	}
	return c.buildPerpAccountState(out)
}

func (c *Client) buildPerpAccountState(out perpAccountResp) (execution.AccountState, error) {
	quoteCcy := c.cfg.QuoteCurrency
	ccyCash := map[ledger.Currency]fixed.Cash{quoteCcy: {}}
	positions := make(map[string]fixed.Qty)
	signedPos := make(map[string]fixed.SignedQty)
	if err := applyPerpAssets(ccyCash, out.Assets); err != nil {
		return execution.AccountState{}, err
	}
	if err := applyPerpPositions(positions, signedPos, out.Positions); err != nil {
		return execution.AccountState{}, err
	}
	return execution.AccountState{
		Cash:            ccyCash[quoteCcy],
		CurrencyCash:    ccyCash,
		Positions:       positions,
		SignedPositions: signedPos,
	}, nil
}

func applyPerpAssets(ccyCash map[ledger.Currency]fixed.Cash, assets []perpAssetRow) error {
	for _, a := range assets {
		asset := strings.ToUpper(strings.TrimSpace(a.Asset))
		ccy := ledger.Currency(asset)
		if !ledger.ValidCurrency(ccy) {
			continue
		}
		ticks, err := parseBinanceDecimalTrunc(a.WalletBalance)
		if err != nil {
			return fmt.Errorf("%w: asset %s walletBalance %q: %w", execution.ErrPayloadInvalid, asset, a.WalletBalance, err)
		}
		if err := accumulateCurrencyCash(ccyCash, ccy, ticks); err != nil {
			return err
		}
	}
	return nil
}

func applyPerpPositions(positions map[string]fixed.Qty, signedPos map[string]fixed.SignedQty, rows []perpPositionRow) error {
	for _, p := range rows {
		sym := strings.ToUpper(strings.TrimSpace(p.Symbol))
		if sym == "" {
			continue
		}
		amtTicks, err := parseBinanceDecimal(p.PositionAmt)
		if err != nil {
			return fmt.Errorf("%w: position %s positionAmt %q: %w", execution.ErrPayloadInvalid, sym, p.PositionAmt, err)
		}
		if amtTicks == 0 {
			continue
		}
		if _, exists := signedPos[sym]; exists {
			return fmt.Errorf("%w: more than one open position row for %s", execution.ErrPayloadInvalid, sym)
		}
		signedPos[sym] = fixed.NewSignedQty(amtTicks)
		if amtTicks > 0 {
			q, err := fixed.NewQty(amtTicks)
			if err != nil {
				return err
			}
			positions[sym] = q
		}
	}
	return nil
}

func (c *Client) fetchOpenBrokerOrders(ctx context.Context) ([]execution.OpenBrokerOrder, error) {
	res, err := c.getSigned(ctx, c.openOrdersPath(), nil)
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, c.apiError("open_orders", res)
	}
	var rows []binanceOrderResponse
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return nil, fmt.Errorf("%w: decode openOrders: %w", execution.ErrPayloadInvalid, err)
	}
	orders := make([]execution.OpenBrokerOrder, 0, len(rows))
	for _, r := range rows {
		ob, keep, err := toOpenBrokerOrder(r)
		if err != nil {
			return nil, err
		}
		if !keep {
			continue
		}
		c.rememberOrderSymbol(resolveRespClientOrderID("", r), ob.BrokerOrderID, ob.Symbol)
		orders = append(orders, ob)
	}
	return orders, nil
}

func toOpenBrokerOrder(r binanceOrderResponse) (execution.OpenBrokerOrder, bool, error) {
	origTicks, err := parseBinanceDecimal(r.OrigQty)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, fmt.Errorf("%w: open order origQty %q: %w", execution.ErrPayloadInvalid, r.OrigQty, err)
	}
	execTicks, err := parseBinanceDecimal(r.ExecutedQty)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, fmt.Errorf("%w: open order executedQty %q: %w", execution.ErrPayloadInvalid, r.ExecutedQty, err)
	}
	remTicks, err := fixed.CheckedSub(origTicks, execTicks)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	if remTicks <= 0 {
		return execution.OpenBrokerOrder{}, false, nil
	}
	orderQty, err := fixed.NewQty(origTicks)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	filledQty, err := fixed.NewQty(execTicks)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	remQty, err := fixed.NewQty(remTicks)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	sym := strings.TrimSpace(r.Symbol)
	return execution.OpenBrokerOrder{
		BrokerOrgNo:   sym,
		BrokerOrderID: strconv.FormatInt(r.OrderID, 10),
		Symbol:        sym,
		Side:          parseBinanceSide(r.Side),
		OrderQty:      orderQty,
		FilledQty:     filledQty,
		RemainingQty:  remQty,
	}, true, nil
}

package ibkr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

type ibkrLedgerCashEntry struct {
	Currency    string       `json:"currency"`
	CashBalance decimalTicks `json:"cashbalance"`
}

type ibkrSummaryAmount struct {
	Currency string       `json:"currency"`
	Amount   decimalTicks `json:"amount"`
}

type ibkrPortfolioSummary struct {
	TotalCashValue ibkrSummaryAmount `json:"totalcashvalue"`
	SettledCash    ibkrSummaryAmount `json:"settledcash"`
}

type ibkrPositionRow struct {
	ContractDesc string       `json:"contractDesc"`
	Ticker       string       `json:"ticker"`
	Position     decimalTicks `json:"position"`
	Currency     string       `json:"currency"`
}

func (c *Client) fetchPortfolioCash(ctx context.Context) (fixed.Cash, error) {
	acct := url.PathEscape(c.cfg.AccountID)
	res, err := c.doGet(ctx, c.cfg.BaseURL+"/v1/api/portfolio/"+acct+"/summary")
	if err != nil {
		return fixed.Cash{}, err
	}
	if res.statusCode != http.StatusOK {
		return fixed.Cash{}, c.apiError("portfolio_summary", res.statusCode, res.body)
	}
	if cash, ok, err := parseSummaryCash(res.body); err != nil {
		return fixed.Cash{}, err
	} else if ok {
		return cash, nil
	}
	return c.fetchLedgerFallbackCash(ctx)
}

func parseSummaryCash(body []byte) (fixed.Cash, bool, error) {
	var sum ibkrPortfolioSummary
	if err := json.Unmarshal(body, &sum); err != nil {
		return fixed.Cash{}, false, fmt.Errorf("%w: decode portfolio summary: %w", execution.ErrPayloadInvalid, err)
	}
	if sum.TotalCashValue.Amount.set {
		if err := validateUSDCurrency(sum.TotalCashValue.Currency); err != nil {
			return fixed.Cash{}, false, err
		}
		return fixed.NewCash(sum.TotalCashValue.Amount.ticks), true, nil
	}
	if sum.SettledCash.Amount.set {
		if err := validateUSDCurrency(sum.SettledCash.Currency); err != nil {
			return fixed.Cash{}, false, err
		}
		return fixed.NewCash(sum.SettledCash.Amount.ticks), true, nil
	}
	return fixed.Cash{}, false, nil
}

func validateUSDCurrency(raw string) error {
	ccy := strings.ToUpper(strings.TrimSpace(raw))
	if ccy != "" && ccy != string(ledger.CurrencyUSD) {
		return fmt.Errorf("%w: unsupported IBKR account currency %q", execution.ErrPayloadInvalid, raw)
	}
	return nil
}

func (c *Client) fetchLedgerFallbackCash(ctx context.Context) (fixed.Cash, error) {
	acct := url.PathEscape(c.cfg.AccountID)
	res, err := c.doGet(ctx, c.cfg.BaseURL+"/v1/api/portfolio/"+acct+"/ledger")
	if err != nil {
		return fixed.Cash{}, err
	}
	if res.statusCode != http.StatusOK {
		return fixed.Cash{}, c.apiError("portfolio_ledger", res.statusCode, res.body)
	}
	var led map[string]ibkrLedgerCashEntry
	if err := json.Unmarshal(res.body, &led); err != nil {
		return fixed.Cash{}, fmt.Errorf("%w: decode portfolio ledger: %w", execution.ErrPayloadInvalid, err)
	}
	entry, ok := led["USD"]
	if !ok {
		entry, ok = led["BASE"]
	}
	if !ok || !entry.CashBalance.set {
		return fixed.Cash{}, fmt.Errorf("%w: missing USD cash in IBKR portfolio summary/ledger", execution.ErrPayloadInvalid)
	}
	return fixed.NewCash(entry.CashBalance.ticks), nil
}

func (c *Client) fetchPositions(ctx context.Context) (map[string]fixed.Qty, map[string]fixed.SignedQty, error) {
	pos := make(map[string]fixed.Qty)
	signed := make(map[string]fixed.SignedQty)
	acct := url.PathEscape(c.cfg.AccountID)
	for page := 0; page < maxPositionPages; page++ {
		u := fmt.Sprintf("%s/v1/api/portfolio/%s/positions/%d", c.cfg.BaseURL, acct, page)
		res, err := c.doGet(ctx, u)
		if err != nil {
			return nil, nil, err
		}
		if res.statusCode != http.StatusOK {
			return nil, nil, c.apiError("portfolio_positions", res.statusCode, res.body)
		}
		var rows []ibkrPositionRow
		if err := json.Unmarshal(res.body, &rows); err != nil {
			return nil, nil, fmt.Errorf("%w: decode positions: %w", execution.ErrPayloadInvalid, err)
		}
		if len(rows) == 0 {
			return pos, signed, nil
		}
		if err := applyIBKRPositionRows(pos, signed, rows); err != nil {
			return nil, nil, err
		}
	}
	return nil, nil, fmt.Errorf("%w: exceeded max position pages (%d)", ErrAPIRejected, maxPositionPages)
}

func applyIBKRPositionRows(pos map[string]fixed.Qty, signed map[string]fixed.SignedQty, rows []ibkrPositionRow) error {
	for _, r := range rows {
		sym := strings.TrimSpace(r.Ticker)
		if sym == "" {
			sym = strings.TrimSpace(r.ContractDesc)
		}
		if sym == "" {
			return fmt.Errorf("%w: position row missing symbol", execution.ErrPayloadInvalid)
		}
		if r.Position.ticks == 0 {
			continue
		}
		if _, dup := signed[sym]; dup {
			return fmt.Errorf("%w: duplicate position row for %s", execution.ErrPayloadInvalid, sym)
		}
		signed[sym] = fixed.NewSignedQty(r.Position.ticks)
		if r.Position.ticks > 0 {
			q, err := fixed.NewQty(r.Position.ticks)
			if err != nil {
				return err
			}
			pos[sym] = q
		}
	}
	return nil
}

func isOpenIBKRStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "presubmitted", "submitted", "pendingsubmit", "pendingcancel", "partiallyfilled", "partially_filled":
		return true
	default:
		return false
	}
}

func (c *Client) fetchOpenOrders(ctx context.Context) ([]execution.OpenBrokerOrder, error) {
	rows, err := c.fetchLiveOrders(ctx)
	if err != nil {
		return nil, err
	}
	var open []execution.OpenBrokerOrder
	for _, r := range rows {
		if !isOpenIBKRStatus(r.effectiveStatus()) {
			continue
		}
		o, include, err := openOrderFromRow(r)
		if err != nil {
			return nil, err
		}
		if include {
			open = append(open, o)
		}
	}
	return open, nil
}

func openOrderFromRow(r ibkrLiveOrderRow) (execution.OpenBrokerOrder, bool, error) {
	side, err := parseIBKRSide(r.Side)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	if !r.TotalSize.set || !r.FilledQuantity.set {
		return execution.OpenBrokerOrder{}, false, fmt.Errorf("%w: open order %s has no total size or filled quantity", execution.ErrPayloadInvalid, r.effectiveOrderID())
	}
	ordQty, err := fixed.NewQty(r.TotalSize.ticks)
	if err != nil {
		return execution.OpenBrokerOrder{}, false, err
	}
	fillQty, err := fixed.NewQty(r.FilledQuantity.ticks)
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
		BrokerOrderID: r.effectiveOrderID(),
		Symbol:        strings.TrimSpace(r.Ticker),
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

	cash, err := c.fetchPortfolioCash(ctx)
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

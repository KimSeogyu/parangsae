package binance

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func validateBinanceSymbol(symbol string) error {
	if len(symbol) == 0 || len(symbol) > 20 {
		return fmt.Errorf("%w: invalid symbol length %q", execution.ErrInvalidOrder, symbol)
	}
	for i := 0; i < len(symbol); i++ {
		ch := symbol[i]
		isUpper := ch >= 'A' && ch <= 'Z'
		isDigit := ch >= '0' && ch <= '9'
		if !isUpper && !isDigit {
			return fmt.Errorf("%w: invalid binance symbol %q", execution.ErrInvalidOrder, symbol)
		}
	}
	return nil
}

func validateClientOrderID(venue Venue, cid string) error {
	if strings.TrimSpace(cid) == "" {
		return execution.ErrEmptyClientOrderID
	}
	if len(cid) > 36 {
		return fmt.Errorf("%w: client order id exceeds 36 chars", execution.ErrInvalidOrder)
	}
	for i := 0; i < len(cid); i++ {
		if !isAllowedClientOrderIDChar(venue, cid[i]) {
			return fmt.Errorf("%w: invalid character in client order id %q", execution.ErrInvalidOrder, cid)
		}
	}
	return nil
}

func isAllowedClientOrderIDChar(venue Venue, ch byte) bool {
	if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
		return true
	}
	if venue == VenuePerp && (ch == '.' || ch == ':' || ch == '/') {
		return true
	}
	return false
}

func validateOrderMarket(venue Venue, m instrument.Market) error {
	if m == 0 {
		return nil
	}
	if venue == VenueSpot && m != instrument.MarketCryptoSpot {
		return fmt.Errorf("%w: spot client rejects market %d", execution.ErrInvalidOrder, m)
	}
	if venue == VenuePerp && m != instrument.MarketCryptoPerp {
		return fmt.Errorf("%w: perp client rejects market %d", execution.ErrInvalidOrder, m)
	}
	return nil
}

func validateOrderTerms(venue Venue, req execution.OrderRequest) error {
	if err := validateClientOrderID(venue, req.ClientOrderID); err != nil {
		return err
	}
	if err := validateBinanceSymbol(req.Symbol); err != nil {
		return err
	}
	if err := validateOrderMarket(venue, req.Market); err != nil {
		return err
	}
	if req.Qty.Ticks() <= 0 {
		return fmt.Errorf("%w: non-positive order qty", execution.ErrInvalidOrder)
	}
	if req.ReduceOnly && venue == VenueSpot && req.Side != ledger.SideSell {
		return fmt.Errorf("%w: spot reduce-only orders must be sells", execution.ErrInvalidOrder)
	}
	if strings.TrimSpace(req.LocateID) != "" {
		return fmt.Errorf("%w: locate_id unsupported by binance", execution.ErrInvalidOrder)
	}
	return validateOrderPrices(req)
}

func validateOrderPrices(req execution.OrderRequest) error {
	switch req.Type {
	case execution.OrderMarket:
		if !req.LimitPrice.IsZero() || !req.StopPrice.IsZero() {
			return fmt.Errorf("%w: market order must not set limit or stop price", execution.ErrInvalidOrder)
		}
	case execution.OrderLimit:
		if req.LimitPrice.Ticks() <= 0 || !req.StopPrice.IsZero() {
			return fmt.Errorf("%w: limit order requires positive limit price and zero stop price", execution.ErrInvalidOrder)
		}
	case execution.OrderStop:
		if req.StopPrice.Ticks() <= 0 || !req.LimitPrice.IsZero() {
			return fmt.Errorf("%w: stop order requires positive stop price and zero limit price", execution.ErrInvalidOrder)
		}
	case execution.OrderStopLimit:
		if req.LimitPrice.Ticks() <= 0 || req.StopPrice.Ticks() <= 0 {
			return fmt.Errorf("%w: stop-limit order requires positive limit and stop prices", execution.ErrInvalidOrder)
		}
	}
	return nil
}

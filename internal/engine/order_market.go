package engine

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

var (
	ErrPerpUnsupported = errors.New("engine: perpetual futures are not supported by the engine")
	ErrForeignCurrency = errors.New("engine: order currency is not the account currency")
)

func (rs *runState) checkSubmittedOrderMarkets(req execution.OrderRequest) error {
	fromBar, fromBook := rs.latestBars[req.Symbol].Market, rs.books.marketOf(req.Symbol)
	declared := cmp.Or(req.Market, fromBar, fromBook, rs.cfg.Costs.Market)
	for _, m := range [...]instrument.Market{declared, cmp.Or(fromBar, declared), cmp.Or(fromBook, declared)} {
		if err := rs.checkOrderMarket(req, m); err != nil {
			return err
		}
	}
	return nil
}

func (rs *runState) checkOrderMarket(req execution.OrderRequest, m instrument.Market) error {
	if m == instrument.MarketCryptoPerp {
		return fmt.Errorf("%w: order %s for %s in CRYPTO_PERP", ErrPerpUnsupported, req.ClientOrderID, req.Symbol)
	}
	account, traded := rs.led.BaseCurrency, ledger.MarketCurrency(m)
	for _, quote := range [...]ledger.Currency{traded, cmp.Or(req.QuoteCurrency, traded)} {
		if quote != account {
			return fmt.Errorf("%w: order %s for %s in %s, account in %s", ErrForeignCurrency, req.ClientOrderID, req.Symbol, quote, account)
		}
	}
	return nil
}

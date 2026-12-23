package main

import (
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
)

var ErrMarketTickGridMismatch = errors.New("reconcile: traded prices are off the tick grid of the declared market but on the grid of the other KRX market")

func otherKRXStockMarket(market instrument.Market) (instrument.Market, bool) {
	switch market {
	case instrument.MarketKRXKOSPI:
		return instrument.MarketKRXKOSDAQ, true
	case instrument.MarketKRXKOSDAQ:
		return instrument.MarketKRXKOSPI, true
	default:
		return 0, false
	}
}

func rejectWrongMarketTickGrid(req reconcileRequest, bars []pit.MarketBar) error {
	other, ok := otherKRXStockMarket(req.market)
	if !ok {
		return nil
	}
	for _, b := range bars {
		if b.IsHalted || isBarOnKRXTickGrid(barToOHLC(b), req.market, b.Date) || !isBarOnKRXTickGrid(barToOHLC(b), other, b.Date) {
			continue
		}
		declared, err := FormatMarket(req.market)
		if err != nil {
			return err
		}
		fitting, err := FormatMarket(other)
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: %s %s is declared %s but its prices fit only %s; pass the market explicitly with --symbols or --market-map", ErrMarketTickGridMismatch, req.symbol, b.Date.ISO(), declared, fitting)
	}
	return nil
}

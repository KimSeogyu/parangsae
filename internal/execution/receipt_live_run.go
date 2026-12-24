package execution

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/instrument"
)

const LiveIdleCashRateBps int64 = 300

type LiveRun struct {
	StrategyParams   string
	BarSymbols       string
	SelectsByFilings bool
}

func (r VerifiedReceipt) VerifyLiveRun(run LiveRun) error {
	if !r.verified {
		return fmt.Errorf("%w: receipt has not been verified", ErrInvalidReceipt)
	}
	c := r.config
	if c.BarSymbols == nil {
		return fmt.Errorf("%w: provenance.config.bar_symbols is missing, so the judged universe is unknown", ErrInvalidReceipt)
	}
	if c.StrategyParams != run.StrategyParams {
		return liveRunMismatch("strategy_params", c.StrategyParams, run.StrategyParams)
	}
	if c.IdleCashRateBps != LiveIdleCashRateBps {
		return liveRunMismatch("idle_cash_rate_bps", c.IdleCashRateBps, LiveIdleCashRateBps)
	}
	if err := c.verifyLiveCosts(); err != nil {
		return err
	}
	if run.SelectsByFilings {
		return verifyJudgedOnStocks(*c.BarSymbols)
	}
	if *c.BarSymbols != run.BarSymbols {
		return liveRunMismatch("bar_symbols", *c.BarSymbols, run.BarSymbols)
	}
	return nil
}

func verifyJudgedOnStocks(barSymbols string) error {
	stock := instrument.SymbolOfKind("", instrument.MarketKRXKOSPI)
	for judged := range strings.SplitSeq(barSymbols, ",") {
		if !strings.HasSuffix(judged, stock) {
			return liveRunMismatch("bar_symbols", strconv.Quote(judged), "SYMBOL"+stock+" for every symbol of a filing strategy")
		}
	}
	return nil
}

func liveRunMismatch(field string, judged, live any) error {
	return fmt.Errorf("%w: provenance.config.%s was judged as %v, live needs %v", ErrInvalidReceipt, field, judged, live)
}

func (c strictReceiptConfig) verifyLiveCosts() error {
	market, err := instrument.ParseMarket(c.CostMarket)
	if err != nil || !instrument.IsKRXExchangeMarket(market) {
		return liveRunMismatch("cost_market", c.CostMarket, "KRX_KOSPI, KRX_KOSDAQ or KRX_ETF")
	}
	if c.HasSellTaxOverride {
		return liveRunMismatch("has_sell_tax_override", true, false)
	}
	floor := instrument.DefaultKRXSchedule(market)
	for _, cost := range [...]struct {
		field         string
		judged, least int64
	}{
		{"buy_fee_bps", c.BuyFeeBps, floor.BuyFeeBps.Int64()},
		{"sell_fee_bps", c.SellFeeBps, floor.SellFeeBps.Int64()},
		{"slippage_bps", c.SlippageBps, floor.SlippageBps.Int64()},
		{"nxt_slippage_extra_bps", c.NXTSlippageExtraBps, floor.NXTSlippageExtraBps.Int64()},
	} {
		if cost.judged < cost.least {
			return liveRunMismatch(cost.field, cost.judged, fmt.Sprintf("at least %d", cost.least))
		}
	}
	return nil
}

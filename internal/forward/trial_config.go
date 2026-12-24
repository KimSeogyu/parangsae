package forward

import (
	"slices"
	"sort"
	"strings"
)

type TrialConfig struct {
	StrategyParams      string `json:"strategy_params"`
	BarSymbols          string `json:"bar_symbols"`
	CostMarket          string `json:"cost_market"`
	BuyFeeBps           int64  `json:"buy_fee_bps"`
	SellFeeBps          int64  `json:"sell_fee_bps"`
	SlippageBps         int64  `json:"slippage_bps"`
	NXTSlippageExtraBps int64  `json:"nxt_slippage_extra_bps"`
	HasSellTaxOverride  bool   `json:"has_sell_tax_override"`
	SellTaxOverrideBps  int64  `json:"sell_tax_override_bps"`
	InitialCashTicks    int64  `json:"initial_cash_ticks"`
	IdleCashRateBps     int64  `json:"idle_cash_rate_bps"`
	LiquidityPolicy     string `json:"liquidity_policy,omitempty"`
	MaxParticipationBps int64  `json:"max_participation_bps"`
	FillDelayBars       int    `json:"fill_delay_bars"`
	AllowShort          bool   `json:"allow_short"`
	ShortCollateralBps  int64  `json:"short_collateral_bps"`
	DefaultBorrowFeeBps int64  `json:"default_borrow_fee_bps"`
	ShortMaturityDays   int    `json:"short_maturity_days"`
	LotAccounting       int    `json:"lot_accounting"`
	HoldoutStart        string `json:"holdout_start"`
}

func CanonicalSymbols(symbols []string) string {
	sorted := slices.Clone(symbols)
	sort.Strings(sorted)
	return strings.Join(slices.Compact(sorted), ",")
}

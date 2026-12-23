// Package instrument defines market identifiers, sessions, cost schedules, and liquidity policies.
package instrument

import (
	"github.com/KimSeogyu/parangsae/fixed"
	intinst "github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/timeline"
)

const (
	// MarketKRXKOSPI identifies the Korea Exchange KOSPI equity market.
	MarketKRXKOSPI Market = intinst.MarketKRXKOSPI

	// MarketKRXKOSDAQ identifies the Korea Exchange KOSDAQ equity market.
	MarketKRXKOSDAQ Market = intinst.MarketKRXKOSDAQ

	// MarketUS identifies US equity exchanges.
	MarketUS Market = intinst.MarketUS

	// MarketKRXETF identifies the Korea Exchange ETF market.
	MarketKRXETF Market = intinst.MarketKRXETF

	// MarketCryptoSpot identifies cryptocurrency spot exchanges.
	MarketCryptoSpot Market = intinst.MarketCryptoSpot

	// MarketCryptoPerp identifies cryptocurrency perpetual futures venues.
	MarketCryptoPerp Market = intinst.MarketCryptoPerp

	// Interval1D identifies daily bars.
	Interval1D BarInterval = intinst.Interval1D

	// Interval1M identifies 1-minute bars.
	Interval1M BarInterval = intinst.Interval1M

	// Interval5M identifies 5-minute bars.
	Interval5M BarInterval = intinst.Interval5M

	// Interval15M identifies 15-minute bars.
	Interval15M BarInterval = intinst.Interval15M

	// Interval60M identifies 60-minute bars.
	Interval60M BarInterval = intinst.Interval60M

	// SessionRegular identifies regular exchange trading hours.
	SessionRegular Session = intinst.SessionRegular

	// SessionNXTPre identifies KRX Nextrade pre-market hours.
	SessionNXTPre Session = intinst.SessionNXTPre

	// SessionNXTAfter identifies KRX Nextrade after-market hours.
	SessionNXTAfter Session = intinst.SessionNXTAfter

	// LiquidityVolumeCap caps fills at a participation fraction of printed bar volume.
	LiquidityVolumeCap LiquidityPolicy = intinst.LiquidityVolumeCap

	// LiquidityETFLP models continuous KRX ETF liquidity-provider quotes without volume-cap truncation.
	LiquidityETFLP LiquidityPolicy = intinst.LiquidityETFLP
)

var (
	// ErrMissingCosts indicates CostSchedule.Explicit was not set.
	ErrMissingCosts = intinst.ErrMissingCosts

	// ErrInvalidCost indicates a negative or out-of-range fee, slippage, or tax parameter.
	ErrInvalidCost = intinst.ErrInvalidCost

	// ErrZeroFriction indicates all fee and slippage parameters were zero.
	ErrZeroFriction = intinst.ErrZeroFriction

	// ErrInvalidMarket indicates an unrecognized Market value.
	ErrInvalidMarket = intinst.ErrInvalidMarket

	// ErrInvalidLiquidityPolicy indicates an unrecognized LiquidityPolicy value.
	ErrInvalidLiquidityPolicy = intinst.ErrInvalidLiquidityPolicy
)

// Market identifies an execution venue and regulatory schedule.
type Market = intinst.Market

// BarInterval identifies the bar aggregation interval.
type BarInterval = intinst.BarInterval

// Session identifies an intraday or regular trading session.
type Session = intinst.Session

// CostSchedule configures explicit commissions, slippage, and sell tax overrides.
type CostSchedule = intinst.CostSchedule

// LiquidityPolicy configures how per-bar fill capacity is constrained.
type LiquidityPolicy = intinst.LiquidityPolicy

// DefaultLiquidityPolicy returns the default LiquidityPolicy for a market.
func DefaultLiquidityPolicy(m Market) LiquidityPolicy {
	return intinst.DefaultLiquidityPolicy(m)
}

// FormatLiquidityPolicy formats a LiquidityPolicy into its canonical provenance string.
func FormatLiquidityPolicy(p LiquidityPolicy) string {
	return intinst.FormatLiquidityPolicy(p)
}

// ParseLiquidityPolicy parses a canonical liquidity policy name.
func ParseLiquidityPolicy(raw string) (LiquidityPolicy, error) {
	return intinst.ParseLiquidityPolicy(raw)
}

// DefaultKRXSchedule returns the default explicit KRX fee and slippage schedule.
func DefaultKRXSchedule(market Market) CostSchedule {
	return intinst.DefaultKRXSchedule(market)
}

// DefaultUSSchedule returns the default explicit US equities fee and slippage schedule.
func DefaultUSSchedule() CostSchedule {
	return CostSchedule{
		Explicit:    true,
		Market:      MarketUS,
		BuyFeeBps:   fixed.NewBps(1),
		SellFeeBps:  fixed.NewBps(1),
		SlippageBps: fixed.NewBps(5),
	}
}

// DefaultCryptoSpotSchedule returns the default explicit crypto spot fee and slippage schedule.
func DefaultCryptoSpotSchedule() CostSchedule {
	return intinst.DefaultCryptoSpotSchedule()
}

// DefaultCryptoPerpSchedule returns the default explicit crypto perpetual futures fee and slippage schedule.
func DefaultCryptoPerpSchedule() CostSchedule {
	return intinst.DefaultCryptoPerpSchedule()
}

// DailyBarCloseMicros returns the instant a daily bar of market m dated date is complete.
// Crypto markets trade around the clock, so their bar closes in the last microsecond of the UTC day.
func DailyBarCloseMicros(date timeline.Date, m Market) timeline.UtcMicros {
	switch m {
	case MarketUS:
		return date.USMarketCloseMicros()
	case MarketCryptoSpot, MarketCryptoPerp:
		return timeline.UtcMicros(date.AddDays(1).TimeUTC().UnixMicro() - 1)
	default:
		return date.KSTMarketCloseMicros()
	}
}

// FormatMarket formats a Market into its canonical string identifier.
func FormatMarket(m Market) (string, error) {
	return intinst.FormatMarket(m)
}

// ParseMarket parses a canonical market string identifier into a Market.
func ParseMarket(raw string) (Market, error) {
	return intinst.ParseMarket(raw)
}

// IsKRXExchangeMarket reports whether m is a KRX exchange market (KOSPI, KOSDAQ, or ETF).
func IsKRXExchangeMarket(m Market) bool {
	return intinst.IsKRXExchangeMarket(m)
}

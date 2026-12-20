package instrument

import (
	"errors"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

type Market uint8

const (
	MarketKRXKOSPI Market = iota + 1
	MarketKRXKOSDAQ
	MarketUS
)

var (
	ErrMissingCosts  = errors.New("instrument: explicit cost schedule required")
	ErrInvalidCost   = errors.New("instrument: negative cost parameter")
	ErrInvalidSymbol = errors.New("instrument: empty symbol")
)

func KRXTickSizeWon(priceWon int64, market Market, date timeline.Date) int64 {
	if priceWon <= 0 {
		return 1
	}
	unifiedCutover := timeline.MakeDate(2023, time.January, 25)
	if !date.Before(unifiedCutover) {
		switch {
		case priceWon < 2_000:
			return 1
		case priceWon < 5_000:
			return 5
		case priceWon < 20_000:
			return 10
		case priceWon < 50_000:
			return 50
		case priceWon < 200_000:
			return 100
		case priceWon < 500_000:
			return 500
		default:
			return 1_000
		}
	}
	if market == MarketKRXKOSDAQ {
		switch {
		case priceWon < 1_000:
			return 1
		case priceWon < 5_000:
			return 5
		case priceWon < 10_000:
			return 10
		case priceWon < 50_000:
			return 50
		default:
			return 100
		}
	}
	switch {
	case priceWon < 1_000:
		return 1
	case priceWon < 5_000:
		return 5
	case priceWon < 10_000:
		return 10
	case priceWon < 50_000:
		return 50
	case priceWon < 100_000:
		return 100
	case priceWon < 500_000:
		return 500
	default:
		return 1_000
	}
}

func IsOnKRXTickGrid(price fixed.Price, market Market, date timeline.Date) bool {
	if price.Ticks() <= 0 {
		return false
	}
	if price.Ticks()%fixed.Scale != 0 {
		return false
	}
	won := price.Ticks() / fixed.Scale
	step := KRXTickSizeWon(won, market, date)
	return won%step == 0
}

func KRXPriceLimitBps(date timeline.Date) fixed.Bps {
	expansionDate := timeline.MakeDate(2015, time.June, 15)
	if date.Before(expansionDate) {
		return fixed.NewBps(1500)
	}
	return fixed.NewBps(3000)
}

func KRXSellTaxBps(market Market, date timeline.Date) fixed.Bps {
	y := date.Year()
	switch {
	case y <= 2018:
		return fixed.NewBps(30)
	case y == 2019:
		if date.Before(timeline.MakeDate(2019, time.June, 3)) {
			return fixed.NewBps(30)
		}
		return fixed.NewBps(25)
	case y == 2020:
		return fixed.NewBps(25)
	case y == 2021 || y == 2022:
		return fixed.NewBps(23)
	case y == 2023:
		return fixed.NewBps(20)
	case y == 2024:
		return fixed.NewBps(18)
	default:
		return fixed.NewBps(15)
	}
}

type CostSchedule struct {
	Explicit        bool
	Market          Market
	BuyFeeBps       fixed.Bps
	SellFeeBps      fixed.Bps
	SlippageBps     fixed.Bps
	SellTaxOverride *fixed.Bps
}

func (c CostSchedule) Validate() error {
	if !c.Explicit {
		return ErrMissingCosts
	}
	if c.BuyFeeBps.Int64() < 0 || c.SellFeeBps.Int64() < 0 || c.SlippageBps.Int64() < 0 {
		return ErrInvalidCost
	}
	if c.SellTaxOverride != nil && c.SellTaxOverride.Int64() < 0 {
		return ErrInvalidCost
	}
	return nil
}

func (c CostSchedule) SellTaxBpsOn(date timeline.Date) fixed.Bps {
	if c.SellTaxOverride != nil {
		return *c.SellTaxOverride
	}
	if c.Market == MarketUS {
		return fixed.NewBps(0)
	}
	return KRXSellTaxBps(c.Market, date)
}

func (c CostSchedule) Scaled(multiplier int64) CostSchedule {
	out := c
	out.BuyFeeBps = fixed.NewBps(c.BuyFeeBps.Int64() * multiplier)
	out.SellFeeBps = fixed.NewBps(c.SellFeeBps.Int64() * multiplier)
	out.SlippageBps = fixed.NewBps(c.SlippageBps.Int64() * multiplier)
	return out
}

func DefaultKRXSchedule(market Market) CostSchedule {
	return CostSchedule{
		Explicit:    true,
		Market:      market,
		BuyFeeBps:   fixed.NewBps(2),
		SellFeeBps:  fixed.NewBps(2),
		SlippageBps: fixed.NewBps(10),
	}
}

func IsKRXTradingDay(d timeline.Date) bool {
	wd := d.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	m := d.Month()
	day := d.Day()
	if (m == time.January && day == 1) ||
		(m == time.March && day == 1) ||
		(m == time.May && day == 1) ||
		(m == time.May && day == 5) ||
		(m == time.June && day == 6) ||
		(m == time.August && day == 15) ||
		(m == time.October && day == 3) ||
		(m == time.October && day == 9) ||
		(m == time.December && day == 25) ||
		(m == time.December && day == 31) {
		return false
	}
	return true
}

func AddKRXTradingDays(d timeline.Date, n int) timeline.Date {
	cur := d
	step := 1
	rem := n
	if n < 0 {
		step = -1
		rem = -n
	}
	for rem > 0 {
		cur = cur.AddDays(step)
		if IsKRXTradingDay(cur) {
			rem--
		}
	}
	return cur
}

func IsNYSETradingDay(d timeline.Date) bool {
	wd := d.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	m := d.Month()
	day := d.Day()
	if (m == time.January && day == 1) ||
		(m == time.July && day == 4) ||
		(m == time.December && day == 25) {
		return false
	}
	return true
}

func AddNYSETradingDays(d timeline.Date, n int) timeline.Date {
	cur := d
	step := 1
	rem := n
	if n < 0 {
		step = -1
		rem = -n
	}
	for rem > 0 {
		cur = cur.AddDays(step)
		if IsNYSETradingDay(cur) {
			rem--
		}
	}
	return cur
}

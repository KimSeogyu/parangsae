package instrument

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type CostSchedule struct {
	Explicit            bool
	Market              Market
	BuyFeeBps           fixed.Bps
	SellFeeBps          fixed.Bps
	SlippageBps         fixed.Bps
	NXTSlippageExtraBps fixed.Bps
	SellTaxOverride     *fixed.Bps
}

func isValidBpsBound(b fixed.Bps) bool {
	v := b.Int64()
	return v >= 0 && v < fixed.BpsDenom
}

func (c CostSchedule) validateFeeBounds() error {
	fees := [4]fixed.Bps{c.BuyFeeBps, c.SellFeeBps, c.SlippageBps, c.NXTSlippageExtraBps}
	for _, f := range fees {
		if !isValidBpsBound(f) {
			return ErrInvalidCost
		}
	}
	totSlip, err := fixed.CheckedAdd(c.SlippageBps.Int64(), c.NXTSlippageExtraBps.Int64())
	if err != nil || totSlip >= fixed.BpsDenom {
		return ErrInvalidCost
	}
	return nil
}

func (c CostSchedule) maxSellTaxBps() (int64, error) {
	if c.SellTaxOverride == nil {
		if isKRXMarket(c.Market) {
			return 30, nil
		}
		return 0, nil
	}
	if !isValidBpsBound(*c.SellTaxOverride) {
		return 0, ErrInvalidCost
	}
	if isKRXMarket(c.Market) && c.SellTaxOverride.Int64() <= 0 {
		return 0, ErrInvalidCost
	}
	return c.SellTaxOverride.Int64(), nil
}

func (c CostSchedule) Validate() error {
	if !c.Explicit {
		return ErrMissingCosts
	}
	switch c.Market {
	case MarketKRXKOSPI, MarketKRXKOSDAQ, MarketUS, MarketKRXETF, MarketCryptoSpot, MarketCryptoPerp:
	default:
		return ErrInvalidMarket
	}
	if err := c.validateFeeBounds(); err != nil {
		return err
	}
	maxSellTax, err := c.maxSellTaxBps()
	if err != nil {
		return err
	}
	totSellCost, err := fixed.CheckedAdd(c.SellFeeBps.Int64(), maxSellTax)
	if err != nil || totSellCost >= fixed.BpsDenom {
		return ErrInvalidCost
	}
	if c.BuyFeeBps.Int64() == 0 && c.SellFeeBps.Int64() == 0 && c.SlippageBps.Int64() == 0 {
		return ErrZeroFriction
	}
	return nil
}

func (c CostSchedule) SellTaxBpsForMarket(market Market, date timeline.Date) fixed.Bps {
	eff := market
	if eff == 0 {
		eff = c.Market
	}
	if isKRXMarket(eff) {
		if c.SellTaxOverride != nil && c.SellTaxOverride.Int64() > 0 {
			return *c.SellTaxOverride
		}
		return KRXSellTaxBps(eff, date)
	}
	if c.SellTaxOverride != nil {
		return *c.SellTaxOverride
	}
	if eff == MarketUS || eff == MarketKRXETF || eff == MarketCryptoSpot || eff == MarketCryptoPerp {
		return fixed.NewBps(0)
	}
	return KRXSellTaxBps(eff, date)
}

func (c CostSchedule) Scaled(multiplier int64) (CostSchedule, error) {
	if multiplier <= 0 {
		return CostSchedule{}, ErrInvalidCost
	}
	buy, err := fixed.CheckedMul(c.BuyFeeBps.Int64(), multiplier)
	if err != nil {
		return CostSchedule{}, err
	}
	sell, err := fixed.CheckedMul(c.SellFeeBps.Int64(), multiplier)
	if err != nil {
		return CostSchedule{}, err
	}
	slip, err := fixed.CheckedMul(c.SlippageBps.Int64(), multiplier)
	if err != nil {
		return CostSchedule{}, err
	}
	nxtSlip, err := fixed.CheckedMul(c.NXTSlippageExtraBps.Int64(), multiplier)
	if err != nil {
		return CostSchedule{}, err
	}
	out := c
	out.BuyFeeBps = fixed.NewBps(buy)
	out.SellFeeBps = fixed.NewBps(sell)
	out.SlippageBps = fixed.NewBps(slip)
	out.NXTSlippageExtraBps = fixed.NewBps(nxtSlip)
	if c.SellTaxOverride != nil {
		tax, err := fixed.CheckedMul(c.SellTaxOverride.Int64(), multiplier)
		if err != nil {
			return CostSchedule{}, err
		}
		scaledTax := fixed.NewBps(tax)
		out.SellTaxOverride = &scaledTax
	}
	return out, nil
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

func DefaultCryptoSpotSchedule() CostSchedule {
	return CostSchedule{
		Explicit:    true,
		Market:      MarketCryptoSpot,
		BuyFeeBps:   fixed.NewBps(10),
		SellFeeBps:  fixed.NewBps(10),
		SlippageBps: fixed.NewBps(5),
	}
}

func DefaultCryptoPerpSchedule() CostSchedule {
	return CostSchedule{
		Explicit:    true,
		Market:      MarketCryptoPerp,
		BuyFeeBps:   fixed.NewBps(5),
		SellFeeBps:  fixed.NewBps(5),
		SlippageBps: fixed.NewBps(5),
	}
}

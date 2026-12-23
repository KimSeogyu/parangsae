package pit

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func CheckKRXClosingAuctionLock(bar MarketBar, isBuy bool) BarHygiene {
	if !instrument.IsKRXExchangeMarket(bar.Market) {
		return HygieneOK
	}
	if bar.PrevClose.IsZero() {
		if (isBuy && bar.RawClose == bar.RawHigh) || (!isBuy && bar.RawClose == bar.RawLow) {
			return HygieneMissingPrevClose
		}
		return HygieneOK
	}
	if isBuy {
		upper, err := krxUpperPriceLimit(bar.PrevClose, bar.Market, bar.Date)
		if err != nil || bar.RawClose.Ticks() >= upper.Ticks() {
			return HygieneLimitUpLock
		}
		return HygieneOK
	}
	lower, err := krxLowerPriceLimit(bar.PrevClose, bar.Market, bar.Date)
	if err != nil || bar.RawClose.Ticks() <= lower.Ticks() {
		return HygieneLimitDownLock
	}
	return HygieneOK
}

func krxUpperPriceLimit(prevClose fixed.Price, market instrument.Market, date timeline.Date) (fixed.Price, error) {
	limitBps := instrument.KRXPriceLimitBps(date).Int64()
	rawWon, err := fixed.MulDivFloor(prevClose.Ticks(), fixed.BpsDenom+limitBps, fixed.BpsDenom*fixed.Scale)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.PriceFromInt(rawWon - rawWon%instrument.KRXTickSizeWon(rawWon, market, date))
}

func krxLowerPriceLimit(prevClose fixed.Price, market instrument.Market, date timeline.Date) (fixed.Price, error) {
	limitBps := instrument.KRXPriceLimitBps(date).Int64()
	widthWon, err := fixed.MulDivFloor(prevClose.Ticks(), limitBps, fixed.BpsDenom*fixed.Scale)
	if err != nil {
		return fixed.Price{}, err
	}
	widthWon -= widthWon % instrument.KRXTickSizeWon(prevClose.Ticks()/fixed.Scale, market, date)
	widthTicks, err := fixed.CheckedMul(widthWon, fixed.Scale)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.NewPrice(prevClose.Ticks() - widthTicks)
}

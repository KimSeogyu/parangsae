package instrument

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type Market uint8

const (
	MarketKRXKOSPI Market = iota + 1
	MarketKRXKOSDAQ
	MarketUS
	MarketKRXETF
	MarketCryptoSpot
	MarketCryptoPerp
)

type BarInterval uint8

const (
	Interval1D BarInterval = iota
	Interval1M
	Interval5M
	Interval15M
	Interval60M
)

type Session uint8

const (
	SessionRegular Session = iota
	SessionNXTPre
	SessionNXTAfter
)

func NXTPreOpenMicros(d timeline.Date) timeline.UtcMicros {
	return d.KSTDayStartMicros() + 8*3600*1_000_000
}

func NXTPreCloseMicros(d timeline.Date) timeline.UtcMicros {
	return d.KSTDayStartMicros() + (8*3600+50*60)*1_000_000
}

func NXTAfterOpenMicros(d timeline.Date) timeline.UtcMicros {
	return d.KSTDayStartMicros() + (15*3600+30*60)*1_000_000
}

func NXTAfterCloseMicros(d timeline.Date) timeline.UtcMicros {
	return d.KSTDayStartMicros() + 20*3600*1_000_000
}

func CheckKRXVITrigger(refPrice, curPrice fixed.Price, thresholdBps fixed.Bps) bool {
	if refPrice.Ticks() <= 0 || curPrice.Ticks() <= 0 || thresholdBps.Int64() <= 0 {
		return false
	}
	diff := curPrice.Ticks() - refPrice.Ticks()
	if diff < 0 {
		diff = -diff
	}
	moveBps, err := fixed.MulDivFloor(diff, fixed.BpsDenom, refPrice.Ticks())
	if err != nil {
		return true
	}
	return moveBps >= thresholdBps.Int64()
}

var (
	ErrMissingCosts  = errors.New("instrument: explicit cost schedule required")
	ErrInvalidCost   = errors.New("instrument: invalid or negative cost parameter")
	ErrZeroFriction  = errors.New("instrument: cost schedule must have positive fee or slippage bps")
	ErrInvalidMarket = errors.New("instrument: invalid market")
	ErrInvalidSymbol = errors.New("instrument: empty symbol")
)

type tickBand struct {
	upperWon int64
	step     int64
}

var krxUnifiedTickBands = []tickBand{
	{2_000, 1},
	{5_000, 5},
	{20_000, 10},
	{50_000, 50},
	{200_000, 100},
	{500_000, 500},
}

var krxLegacyKOSDAQTickBands = []tickBand{
	{1_000, 1},
	{5_000, 5},
	{10_000, 10},
	{50_000, 50},
}

var krxLegacyKOSPITickBands = []tickBand{
	{1_000, 1},
	{5_000, 5},
	{10_000, 10},
	{50_000, 50},
	{100_000, 100},
	{500_000, 500},
}

func lookupTickBand(priceWon int64, bands []tickBand, defaultStep int64) int64 {
	for _, b := range bands {
		if priceWon < b.upperWon {
			return b.step
		}
	}
	return defaultStep
}

var (
	krxETFTickCutover     = timeline.MakeDate(2023, time.December, 11)
	krxUnifiedTickCutover = timeline.MakeDate(2023, time.January, 25)
	krxPriceLimitWidening = timeline.MakeDate(2015, time.June, 15)
)

func KRXTickSizeWon(priceWon int64, market Market, date timeline.Date) int64 {
	if priceWon <= 0 {
		return 1
	}
	if market == MarketKRXETF {
		if !date.Before(krxETFTickCutover) && priceWon < 2_000 {
			return 1
		}
		return 5
	}
	if !date.Before(krxUnifiedTickCutover) {
		return lookupTickBand(priceWon, krxUnifiedTickBands, 1_000)
	}
	if market == MarketKRXKOSDAQ {
		return lookupTickBand(priceWon, krxLegacyKOSDAQTickBands, 100)
	}
	return lookupTickBand(priceWon, krxLegacyKOSPITickBands, 1_000)
}

func IsOnKRXTickGrid(price fixed.Price, market Market, date timeline.Date) bool {
	if price.Ticks() <= 0 || price.Ticks()%fixed.Scale != 0 {
		return false
	}
	won := price.Ticks() / fixed.Scale
	step := KRXTickSizeWon(won, market, date)
	return won%step == 0
}

func KRXPriceLimitBps(date timeline.Date) fixed.Bps {
	if date.Before(krxPriceLimitWidening) {
		return fixed.NewBps(1500)
	}
	return fixed.NewBps(3000)
}

func KRXSellTaxBps(market Market, date timeline.Date) fixed.Bps {
	if market == MarketUS || market == MarketKRXETF || market == MarketCryptoSpot || market == MarketCryptoPerp {
		return fixed.NewBps(0)
	}
	if date.Before(timeline.MakeDate(2019, time.June, 3)) {
		return fixed.NewBps(30)
	}
	switch y := date.Year(); {
	case y <= 2020:
		return fixed.NewBps(25)
	case y == 2021 || y == 2022:
		return fixed.NewBps(23)
	case y == 2023:
		return fixed.NewBps(20)
	case y == 2024:
		return fixed.NewBps(18)
	case y == 2025:
		return fixed.NewBps(15)
	default:
		return fixed.NewBps(20)
	}
}

func KRXTradeSellTaxBps(market Market, tradeDate timeline.Date) fixed.Bps {
	return KRXSellTaxBps(market, AddKRXTradingDays(tradeDate, 2))
}

func roundKRXTickHalfUp(numTicks, denomTicks *big.Int, step int64) (*big.Int, bool) {
	if step <= 0 {
		return nil, false
	}
	bigStep := big.NewInt(step)
	bStep := new(big.Int).Mul(denomTicks, bigStep)
	twoBStep := new(big.Int).Lsh(bStep, 1)
	twoA := new(big.Int).Lsh(numTicks, 1)
	twoA.Add(twoA, bStep)
	q := new(big.Int).Quo(twoA, twoBStep)
	q.Mul(q, bigStep)
	if !q.IsInt64() {
		return nil, false
	}
	return q, true
}

type ExRightsRequest struct {
	PrevClose  fixed.Price
	IssuePrice fixed.Price
	Num        int64
	Den        int64
	Market     Market
	ExDate     timeline.Date
}

func KRXExRightsBasePrice(req ExRightsRequest) (fixed.Price, bool) {
	if req.PrevClose.Ticks() <= 0 || req.IssuePrice.Ticks() < 0 || req.Num <= 0 || req.Den <= 0 {
		return fixed.Price{}, false
	}
	bigDen := big.NewInt(req.Den)
	bigNum := big.NewInt(req.Num)
	totalShares := new(big.Int).Add(bigDen, bigNum)
	denomTicks := new(big.Int).Mul(totalShares, big.NewInt(fixed.Scale))

	termPrev := new(big.Int).Mul(big.NewInt(req.PrevClose.Ticks()), bigDen)
	termIssue := new(big.Int).Mul(big.NewInt(req.IssuePrice.Ticks()), bigNum)
	numTicks := new(big.Int).Add(termPrev, termIssue)

	floorWonBig := new(big.Int).Quo(numTicks, denomTicks)
	if !floorWonBig.IsInt64() {
		return fixed.Price{}, false
	}
	step := KRXTickSizeWon(floorWonBig.Int64(), req.Market, req.ExDate)
	roundedBig, ok := roundKRXTickHalfUp(numTicks, denomTicks, step)
	if !ok {
		return fixed.Price{}, false
	}
	roundedWon := max(roundedBig.Int64(), 1)
	step2 := KRXTickSizeWon(roundedWon, req.Market, req.ExDate)
	if step2 != step && roundedWon%step2 != 0 {
		roundedBig, ok = roundKRXTickHalfUp(numTicks, denomTicks, step2)
		if !ok {
			return fixed.Price{}, false
		}
		roundedWon = max(roundedBig.Int64(), 1)
	}
	basePrice, err := fixed.PriceFromInt(roundedWon)
	if err != nil {
		return fixed.Price{}, false
	}
	return basePrice, true
}

func isKRXMarket(m Market) bool {
	return m == MarketKRXKOSPI || m == MarketKRXKOSDAQ
}

func IsKRXExchangeMarket(m Market) bool {
	return m == MarketKRXKOSPI || m == MarketKRXKOSDAQ || m == MarketKRXETF
}

func FormatMarket(m Market) (string, error) {
	switch m {
	case MarketKRXKOSPI:
		return "KRX_KOSPI", nil
	case MarketKRXKOSDAQ:
		return "KRX_KOSDAQ", nil
	case MarketKRXETF:
		return "KRX_ETF", nil
	case MarketUS:
		return "US", nil
	case MarketCryptoSpot:
		return "CRYPTO_SPOT", nil
	case MarketCryptoPerp:
		return "CRYPTO_PERP", nil
	default:
		return "", fmt.Errorf("%w: %d", ErrInvalidMarket, m)
	}
}

func ParseMarket(raw string) (Market, error) {
	switch strings.TrimSpace(raw) {
	case "KRX_KOSPI":
		return MarketKRXKOSPI, nil
	case "KRX_KOSDAQ":
		return MarketKRXKOSDAQ, nil
	case "KRX_ETF":
		return MarketKRXETF, nil
	case "US":
		return MarketUS, nil
	case "CRYPTO_SPOT":
		return MarketCryptoSpot, nil
	case "CRYPTO_PERP":
		return MarketCryptoPerp, nil
	default:
		return 0, fmt.Errorf("%w: %q", ErrInvalidMarket, raw)
	}
}

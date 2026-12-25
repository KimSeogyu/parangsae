package spec

import (
	"math/big"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type tickBand struct {
	upperWon int64
	step     int64
}

func lookupKRXTickBand(priceWon int64, bands []tickBand, defaultStep int64) int64 {
	for _, b := range bands {
		if priceWon < b.upperWon {
			return b.step
		}
	}
	return defaultStep
}

func krxTickSizeWon(priceWon int64, board Board, dt timeline.Date) int64 {
	if priceWon <= 0 {
		return 1
	}
	if board == BoardETF {
		if !dt.Before(timeline.MakeDate(2023, time.December, 11)) && priceWon < 2_000 {
			return 1
		}
		return 5
	}
	if !dt.Before(timeline.MakeDate(2023, time.January, 25)) {
		return lookupKRXTickBand(priceWon, []tickBand{{2_000, 1}, {5_000, 5}, {20_000, 10}, {50_000, 50}, {200_000, 100}, {500_000, 500}}, 1_000)
	}
	if board == BoardKOSDAQ {
		return lookupKRXTickBand(priceWon, []tickBand{{1_000, 1}, {5_000, 5}, {10_000, 10}, {50_000, 50}}, 100)
	}
	return lookupKRXTickBand(priceWon, []tickBand{{1_000, 1}, {5_000, 5}, {10_000, 10}, {50_000, 50}, {100_000, 100}, {500_000, 500}}, 1_000)
}

func krxMaxTickSizeWon(board Board, dt timeline.Date) int64 {
	if board == BoardETF {
		return 5
	}
	if !dt.Before(timeline.MakeDate(2023, time.January, 25)) {
		return 1_000
	}
	if board == BoardKOSDAQ {
		return 100
	}
	return 1_000
}

func KRXTickSize(px fixed.Int128, board Board, dt timeline.Date) fixed.Int128 {
	if px.Sign() <= 0 {
		return fixed.ScaleInt128
	}
	won, err := px.WholeInt64()
	if err != nil {
		step, _ := fixed.Int128FromInt(krxMaxTickSizeWon(board, dt))
		return step
	}
	step, _ := fixed.Int128FromInt(krxTickSizeWon(won, board, dt))
	return step
}

func IsOnKRXTickGrid(px fixed.Int128, board Board, dt timeline.Date) bool {
	if px.Sign() <= 0 {
		return false
	}
	step := KRXTickSize(px, board, dt)
	rem := new(big.Int).Rem(px.BigInt(), step.BigInt())
	return rem.Sign() == 0
}

func KRXPriceLimitBps(dt timeline.Date) fixed.Bps {
	if dt.Before(timeline.MakeDate(2015, time.June, 15)) {
		return fixed.MustBps(1500)
	}
	return fixed.MustBps(3000)
}

func KRXSellTaxBps(board Board, dt timeline.Date) fixed.Bps {
	if board != BoardKOSPI && board != BoardKOSDAQ {
		return fixed.BpsZero
	}
	if dt.Before(timeline.MakeDate(2019, time.June, 3)) {
		return fixed.MustBps(30)
	}
	switch y := dt.Year(); {
	case y <= 2020:
		return fixed.MustBps(25)
	case y == 2021 || y == 2022:
		return fixed.MustBps(23)
	case y == 2023:
		return fixed.MustBps(20)
	case y == 2024:
		return fixed.MustBps(18)
	case y == 2025:
		return fixed.MustBps(15)
	default:
		return fixed.MustBps(20)
	}
}

type ExRightsRequest struct {
	PrevClose  fixed.Int128
	IssuePrice fixed.Int128
	Num        int64
	Den        int64
	Board      Board
	ExDate     timeline.Date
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

func KRXExRightsBasePrice(req ExRightsRequest) (fixed.Int128, bool) {
	if req.PrevClose.Sign() <= 0 || req.IssuePrice.Sign() < 0 || req.Num <= 0 || req.Den <= 0 {
		return fixed.Int128{}, false
	}
	bigDen := big.NewInt(req.Den)
	bigNum := big.NewInt(req.Num)
	totalShares := new(big.Int).Add(bigDen, bigNum)
	denomTicks := new(big.Int).Mul(totalShares, fixed.ScaleInt128.BigInt())

	termPrev := new(big.Int).Mul(req.PrevClose.BigInt(), bigDen)
	termIssue := new(big.Int).Mul(req.IssuePrice.BigInt(), bigNum)
	numTicks := new(big.Int).Add(termPrev, termIssue)

	floorWonBig := new(big.Int).Quo(numTicks, denomTicks)
	if !floorWonBig.IsInt64() {
		return fixed.Int128{}, false
	}
	step := krxTickSizeWon(floorWonBig.Int64(), req.Board, req.ExDate)
	roundedBig, ok := roundKRXTickHalfUp(numTicks, denomTicks, step)
	if !ok {
		return fixed.Int128{}, false
	}
	roundedWon := max(roundedBig.Int64(), 1)
	step2 := krxTickSizeWon(roundedWon, req.Board, req.ExDate)
	if step2 != step && roundedWon%step2 != 0 {
		roundedBig, ok = roundKRXTickHalfUp(numTicks, denomTicks, step2)
		if !ok {
			return fixed.Int128{}, false
		}
		roundedWon = max(roundedBig.Int64(), 1)
	}
	basePrice, err := fixed.Int128FromInt(roundedWon)
	if err != nil {
		return fixed.Int128{}, false
	}
	return basePrice, true
}

type BarHygiene uint8

const (
	HygieneOK BarHygiene = iota
	HygieneZeroPrice
	HygieneOHLCOrder
	HygieneOffTickGrid
	HygieneNegativeVolume
	HygieneZeroVolume
	HygieneHalted
	HygieneDelisted
	HygieneVITriggered
	HygieneUnverifiedRaw
	HygieneLimitLock
)

func (h BarHygiene) String() string {
	names := [11]string{
		"ok", "zero_price", "ohlc_order", "off_tick_grid", "negative_volume",
		"zero_volume", "halted", "delisted", "vi_triggered", "unverified_raw", "limit_lock",
	}
	if int(h) < len(names) {
		return names[h]
	}
	return "unknown"
}

func isKRXBoard(board Board) bool {
	return board == BoardKOSPI || board == BoardKOSDAQ || board == BoardETF
}

func checkBarBasic(bar timeline.BarPayload) BarHygiene {
	if bar.Flags&timeline.FactFlagBarDelisted != 0 {
		return HygieneDelisted
	}
	if bar.Open.Sign() <= 0 || bar.High.Sign() <= 0 || bar.Low.Sign() <= 0 || bar.Close.Sign() <= 0 {
		return HygieneZeroPrice
	}
	if bar.Low.Cmp(bar.Open) > 0 || bar.Low.Cmp(bar.Close) > 0 || bar.Open.Cmp(bar.High) > 0 || bar.Close.Cmp(bar.High) > 0 {
		return HygieneOHLCOrder
	}
	if bar.Volume.Sign() < 0 {
		return HygieneNegativeVolume
	}
	if bar.Flags&timeline.FactFlagBarHalted != 0 {
		return HygieneHalted
	}
	if bar.Volume.IsZero() {
		return HygieneZeroVolume
	}
	if bar.Flags&timeline.FactFlagBarVITriggered != 0 {
		return HygieneVITriggered
	}
	if bar.Flags&timeline.FactFlagBarVerifiedRaw == 0 {
		return HygieneUnverifiedRaw
	}
	return HygieneOK
}

func isAllPricesOnKRXTickGrid(bar timeline.BarPayload, board Board) bool {
	return IsOnKRXTickGrid(bar.Open, board, bar.Date) &&
		IsOnKRXTickGrid(bar.High, board, bar.Date) &&
		IsOnKRXTickGrid(bar.Low, board, bar.Date) &&
		IsOnKRXTickGrid(bar.Close, board, bar.Date)
}

func isKRXLimitLockedDiff(diff, prevClose fixed.Int128, limitBps int64) bool {
	if diff.Sign() <= 0 {
		return false
	}
	moveBps, err := diff.MulDivFloor(fixed.Int128FromRaw(fixed.BpsDenom), prevClose)
	if err != nil {
		return true
	}
	return moveBps.Cmp(fixed.Int128FromRaw(limitBps-100)) >= 0
}

func CheckKRXBarHygiene(bar timeline.BarPayload, board Board, isBuy bool) BarHygiene {
	if h := checkBarBasic(bar); h != HygieneOK {
		return h
	}
	if !isKRXBoard(board) {
		return HygieneOK
	}
	if !isAllPricesOnKRXTickGrid(bar, board) {
		return HygieneOffTickGrid
	}
	if bar.Open != bar.High || bar.High != bar.Low || bar.Low != bar.Close {
		return HygieneOK
	}
	if bar.PrevClose.Sign() <= 0 {
		return HygieneLimitLock
	}
	limitBps := KRXPriceLimitBps(bar.Date).Int64()
	diff, err := bar.PrevClose.Sub(bar.Close)
	if isBuy {
		diff, err = bar.Close.Sub(bar.PrevClose)
	}
	if err != nil || isKRXLimitLockedDiff(diff, bar.PrevClose, limitBps) {
		return HygieneLimitLock
	}
	return HygieneOK
}

func CheckKRXClosingAuctionLock(bar timeline.BarPayload, board Board, isBuy bool) bool {
	if !isKRXBoard(board) {
		return false
	}
	if bar.PrevClose.Sign() <= 0 {
		if isBuy {
			return bar.Close.Cmp(bar.High) == 0
		}
		return bar.Close.Cmp(bar.Low) == 0
	}
	if isBuy {
		upper, ok := krxUpperPriceLimit(bar.PrevClose, board, bar.Date)
		return !ok || bar.Close.Cmp(upper) >= 0
	}
	lower, ok := krxLowerPriceLimit(bar.PrevClose, board, bar.Date)
	return !ok || bar.Close.Cmp(lower) <= 0
}

func scaleBpsWholeWon(v fixed.Int128, bps int64) (int64, bool) {
	scaled, err := v.MulDivFloor(fixed.Int128FromRaw(bps), fixed.Int128FromRaw(fixed.BpsDenom))
	if err != nil {
		return 0, false
	}
	won, err := scaled.WholeInt64()
	return won, err == nil
}

func krxUpperPriceLimit(prevClose fixed.Int128, board Board, dt timeline.Date) (fixed.Int128, bool) {
	rawWon, ok := scaleBpsWholeWon(prevClose, fixed.BpsDenom+KRXPriceLimitBps(dt).Int64())
	if !ok {
		return fixed.Int128{}, false
	}
	step := krxTickSizeWon(rawWon, board, dt)
	upper, err := fixed.Int128FromInt(rawWon - rawWon%step)
	return upper, err == nil
}

func krxLowerPriceLimit(prevClose fixed.Int128, board Board, dt timeline.Date) (fixed.Int128, bool) {
	widthWon, ok := scaleBpsWholeWon(prevClose, KRXPriceLimitBps(dt).Int64())
	prevWon, err := prevClose.WholeInt64()
	if !ok || err != nil {
		return fixed.Int128{}, false
	}
	widthWon -= widthWon % krxTickSizeWon(prevWon, board, dt)
	width, err := fixed.Int128FromInt(widthWon)
	if err != nil {
		return fixed.Int128{}, false
	}
	lower, err := prevClose.Sub(width)
	return lower, err == nil
}

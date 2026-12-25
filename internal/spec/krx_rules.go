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

func krxUnifiedTickBands() []tickBand {
	return []tickBand{
		{2_000, 1},
		{5_000, 5},
		{20_000, 10},
		{50_000, 50},
		{200_000, 100},
		{500_000, 500},
	}
}

func krxLegacyKOSDAQTickBands() []tickBand {
	return []tickBand{
		{1_000, 1},
		{5_000, 5},
		{10_000, 10},
		{50_000, 50},
	}
}

func krxLegacyKOSPITickBands() []tickBand {
	return []tickBand{
		{1_000, 1},
		{5_000, 5},
		{10_000, 10},
		{50_000, 50},
		{100_000, 100},
		{500_000, 500},
	}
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
		return lookupKRXTickBand(priceWon, krxUnifiedTickBands(), 1_000)
	}
	if board == BoardKOSDAQ {
		return lookupKRXTickBand(priceWon, krxLegacyKOSDAQTickBands(), 100)
	}
	return lookupKRXTickBand(priceWon, krxLegacyKOSPITickBands(), 1_000)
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

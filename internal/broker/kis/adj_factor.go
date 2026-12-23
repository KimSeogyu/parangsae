package kis

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type AdjFactorStep int

const (
	AdjFactorFlat AdjFactorStep = iota + 1
	AdjFactorUp
	AdjFactorDown
)

func (db DualDailyBar) HasAdjFactor() bool {
	return db.Bar.RawClose.Ticks() > 0 && db.AdjClose.Ticks() > 0
}

func AdjFactorCross(prev, cur DualDailyBar) *big.Int {
	return new(big.Int).Sub(
		new(big.Int).Mul(big.NewInt(cur.AdjClose.Ticks()), big.NewInt(prev.Bar.RawClose.Ticks())),
		new(big.Int).Mul(big.NewInt(prev.AdjClose.Ticks()), big.NewInt(cur.Bar.RawClose.Ticks())),
	)
}

func ClassifyAdjFactorStep(prev, cur DualDailyBar) AdjFactorStep {
	cross := AdjFactorCross(prev, cur)
	wonRoundingBound := new(big.Int).Mul(
		new(big.Int).Add(big.NewInt(prev.Bar.RawClose.Ticks()), big.NewInt(cur.Bar.RawClose.Ticks())),
		big.NewInt(fixed.Scale),
	)
	if new(big.Int).Abs(cross).Cmp(wonRoundingBound) <= 0 {
		return AdjFactorFlat
	}
	if cross.Sign() > 0 {
		return AdjFactorUp
	}
	return AdjFactorDown
}

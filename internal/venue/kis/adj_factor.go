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
	return db.Bar.Close.Sign() > 0 && db.AdjClose.Sign() > 0
}

func AdjFactorCross(prev, cur DualDailyBar) *big.Int {
	return new(big.Int).Sub(
		new(big.Int).Mul(cur.AdjClose.BigInt(), prev.Bar.Close.BigInt()),
		new(big.Int).Mul(prev.AdjClose.BigInt(), cur.Bar.Close.BigInt()),
	)
}

func ClassifyAdjFactorStep(prev, cur DualDailyBar) AdjFactorStep {
	cross := AdjFactorCross(prev, cur)
	wonRoundingBound := new(big.Int).Mul(
		new(big.Int).Add(prev.Bar.Close.BigInt(), cur.Bar.Close.BigInt()),
		fixed.ScaleInt128.BigInt(),
	)
	if new(big.Int).Abs(cross).Cmp(wonRoundingBound) <= 0 {
		return AdjFactorFlat
	}
	if cross.Sign() > 0 {
		return AdjFactorUp
	}
	return AdjFactorDown
}

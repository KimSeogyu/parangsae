package main

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

const maxDerivedDistributionBps int64 = 1_000

var ErrUnmappedKISAdjFactorJump = errors.New("reconcile: KIS adjustment factor jump without a matching corporate action")

type etfFactorTrail struct {
	base    kis.DualDailyBar
	hasBase bool
	undated bool
}

func (tr *etfFactorTrail) distributionOn(step kisBarStep) (fixed.Int128, bool, error) {
	if step.isHalted {
		cps, isDistribution := tr.crossIdleSession(step.cur)
		return cps, isDistribution, nil
	}
	return derivedETFDistribution(tr.base, step.cur, tr.undated)
}

func (tr *etfFactorTrail) crossIdleSession(cur kis.DualDailyBar) (fixed.Int128, bool) {
	if tr.hasBase && cur.HasAdjFactor() {
		if cps, isDistribution, err := derivedETFDistribution(tr.base, cur, tr.undated); err == nil {
			tr.base, tr.undated = cur, false
			return cps, isDistribution
		}
	}
	tr.undated = true
	return fixed.Int128{}, false
}

func exceedsDerivedDistributionCap(cps, prevClose fixed.Int128) bool {
	lhs := new(big.Int).Mul(cps.BigInt(), big.NewInt(fixed.BpsDenom))
	rhs := new(big.Int).Mul(prevClose.BigInt(), big.NewInt(maxDerivedDistributionBps))
	return lhs.Cmp(rhs) > 0
}

func derivedETFDistribution(prev, cur kis.DualDailyBar, undated bool) (fixed.Int128, bool, error) {
	switch kis.ClassifyAdjFactorStep(prev, cur) {
	case kis.AdjFactorFlat:
		return fixed.Int128{}, false, nil
	case kis.AdjFactorDown:
		return fixed.Int128{}, false, fmt.Errorf("%w: %s %s adjustment factor fell since %s without a filed or detected SPLIT", ErrUnmappedKISAdjFactorJump, cur.Bar.Symbol, cur.Bar.Date.ISO(), prev.Bar.Date.ISO())
	}
	if undated {
		return fixed.Int128{}, false, fmt.Errorf("%w: %s %s adjustment factor rose since %s across halted sessions whose rows do not show the step, so neither a distribution date nor a split can be established", ErrUnmappedKISAdjFactorJump, cur.Bar.Symbol, cur.Bar.Date.ISO(), prev.Bar.Date.ISO())
	}
	cps, err := derivedKISCashDistribution(prev, cur)
	if err != nil {
		return fixed.Int128{}, false, err
	}
	if exceedsDerivedDistributionCap(cps, prev.Bar.Close) {
		cpsWon, _ := cps.WholeInt64()
		prevWon, _ := prev.Bar.Close.WholeInt64()
		return fixed.Int128{}, false, fmt.Errorf("%w: %s %s derived distribution of %d KRW exceeds %d bps of the prior close %d KRW on %s", ErrUnmappedKISAdjFactorJump, cur.Bar.Symbol, cur.Bar.Date.ISO(), cpsWon, maxDerivedDistributionBps, prevWon, prev.Bar.Date.ISO())
	}
	return cps, true, nil
}

func derivedKISCashDistribution(prev, cur kis.DualDailyBar) (fixed.Int128, error) {
	cross := kis.AdjFactorCross(prev, cur)
	if cross.Sign() <= 0 {
		return fixed.Int128{}, fmt.Errorf("%w: no positive adjustment factor step on %s", ErrUnmappedKISAdjFactorJump, cur.Bar.Date.ISO())
	}
	den := new(big.Int).Mul(cur.AdjClose.BigInt(), fixed.ScaleInt128.BigInt())
	won := new(big.Int).Quo(new(big.Int).Add(new(big.Int).Lsh(cross, 1), den), new(big.Int).Lsh(den, 1))
	if !won.IsInt64() || won.Sign() <= 0 {
		return fixed.Int128{}, fmt.Errorf("%w: distribution rounds to %s KRW on %s", ErrUnmappedKISAdjFactorJump, won.String(), cur.Bar.Date.ISO())
	}
	return fixed.Int128FromInt(won.Int64())
}

func kisFactorBasePrice(prev, cur kis.DualDailyBar, board spec.Board) (fixed.Int128, error) {
	numWon, err1 := cur.AdjClose.WholeInt64()
	denWon, err2 := cur.Bar.Close.WholeInt64()
	if err1 != nil || err2 != nil || numWon <= 0 || denWon <= 0 {
		return fixed.Int128{}, fmt.Errorf("%w: cannot rebase %s PrevClose from KIS factor on %s", ErrUnmappedKISAdjFactorJump, cur.Bar.Symbol, cur.Bar.Date.ISO())
	}
	base, ok := roundKRXSplitBasePrice(prev.AdjClose, splitRatio{num: numWon, den: denWon}, board, cur.Bar.Date)
	if !ok {
		return fixed.Int128{}, fmt.Errorf("%w: cannot rebase %s PrevClose from KIS factor on %s", ErrUnmappedKISAdjFactorJump, cur.Bar.Symbol, cur.Bar.Date.ISO())
	}
	return base, nil
}

func splitCanLeaveFraction(num, den int64) bool {
	return den/gcdInt64(num, den) > 1
}

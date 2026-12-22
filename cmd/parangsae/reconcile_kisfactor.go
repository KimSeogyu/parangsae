package main

import (
	"errors"
	"fmt"
	"math/big"

	"parangsae/internal/broker/kis"
	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

const (
	derivedCorpActionProvenance       = "derived"
	maxDerivedDistributionBps   int64 = 1_000
)

var ErrUnmappedKISAdjFactorJump = errors.New("reconcile: KIS adjustment factor jump without a matching corporate action")

type kisAdjFactorStep int

const (
	kisAdjFactorFlat kisAdjFactorStep = iota + 1
	kisAdjFactorUp
	kisAdjFactorDown
)

type etfFactorTrail struct {
	base    kis.DualDailyBar
	hasBase bool
	undated bool
}

func (tr *etfFactorTrail) distributionOn(step kisBarStep) (fixed.Price, bool, error) {
	if step.isHalted {
		cps, isDistribution := tr.crossIdleSession(step.cur)
		return cps, isDistribution, nil
	}
	return derivedETFDistribution(tr.base, step.cur, tr.undated)
}

func (tr *etfFactorTrail) crossIdleSession(cur kis.DualDailyBar) (fixed.Price, bool) {
	if tr.hasBase && hasKISAdjFactor(cur) {
		if cps, isDistribution, err := derivedETFDistribution(tr.base, cur, tr.undated); err == nil {
			tr.base, tr.undated = cur, false
			return cps, isDistribution
		}
	}
	tr.undated = true
	return fixed.Price{}, false
}

func hasKISAdjFactor(db kis.DualDailyBar) bool {
	return db.Bar.RawClose.Ticks() > 0 && db.AdjClose.Ticks() > 0
}

func kisAdjFactorCross(prev, cur kis.DualDailyBar) *big.Int {
	return new(big.Int).Sub(
		new(big.Int).Mul(big.NewInt(cur.AdjClose.Ticks()), big.NewInt(prev.Bar.RawClose.Ticks())),
		new(big.Int).Mul(big.NewInt(prev.AdjClose.Ticks()), big.NewInt(cur.Bar.RawClose.Ticks())),
	)
}

func classifyKISAdjFactorStep(prev, cur kis.DualDailyBar) kisAdjFactorStep {
	cross := kisAdjFactorCross(prev, cur)
	wonRoundingBound := new(big.Int).Mul(
		new(big.Int).Add(big.NewInt(prev.Bar.RawClose.Ticks()), big.NewInt(cur.Bar.RawClose.Ticks())),
		big.NewInt(fixed.Scale),
	)
	if new(big.Int).Abs(cross).Cmp(wonRoundingBound) <= 0 {
		return kisAdjFactorFlat
	}
	if cross.Sign() > 0 {
		return kisAdjFactorUp
	}
	return kisAdjFactorDown
}

func exceedsDerivedDistributionCap(cps, prevClose fixed.Price) bool {
	lhs := new(big.Int).Mul(big.NewInt(cps.Ticks()), big.NewInt(fixed.BpsDenom))
	rhs := new(big.Int).Mul(big.NewInt(prevClose.Ticks()), big.NewInt(maxDerivedDistributionBps))
	return lhs.Cmp(rhs) > 0
}

func derivedETFDistribution(prev, cur kis.DualDailyBar, undated bool) (fixed.Price, bool, error) {
	switch classifyKISAdjFactorStep(prev, cur) {
	case kisAdjFactorFlat:
		return fixed.Price{}, false, nil
	case kisAdjFactorDown:
		return fixed.Price{}, false, fmt.Errorf("%w: %s %s adjustment factor fell since %s without a filed or detected SPLIT", ErrUnmappedKISAdjFactorJump, cur.Bar.Symbol, cur.Bar.Date.ISO(), prev.Bar.Date.ISO())
	}
	if undated {
		return fixed.Price{}, false, fmt.Errorf("%w: %s %s adjustment factor rose since %s across halted sessions whose rows do not show the step, so neither a distribution date nor a split can be established", ErrUnmappedKISAdjFactorJump, cur.Bar.Symbol, cur.Bar.Date.ISO(), prev.Bar.Date.ISO())
	}
	cps, err := derivedKISCashDistribution(prev, cur)
	if err != nil {
		return fixed.Price{}, false, err
	}
	if exceedsDerivedDistributionCap(cps, prev.Bar.RawClose) {
		return fixed.Price{}, false, fmt.Errorf("%w: %s %s derived distribution of %d KRW exceeds %d bps of the prior close %d KRW on %s", ErrUnmappedKISAdjFactorJump, cur.Bar.Symbol, cur.Bar.Date.ISO(), cps.Ticks()/fixed.Scale, maxDerivedDistributionBps, prev.Bar.RawClose.Ticks()/fixed.Scale, prev.Bar.Date.ISO())
	}
	return cps, true, nil
}

func hasFiledPriceActionIn(actions []opendart.CorpActionEvent, after, through timeline.Date) bool {
	for _, ev := range actions {
		if (ev.Kind == opendart.ActionSplit || ev.Kind == opendart.ActionRightsIssue) && ev.EffectiveDate.After(after) && !ev.EffectiveDate.After(through) {
			return true
		}
	}
	return false
}

func derivedKISCashDistribution(prev, cur kis.DualDailyBar) (fixed.Price, error) {
	cross := kisAdjFactorCross(prev, cur)
	if cross.Sign() <= 0 {
		return fixed.Price{}, fmt.Errorf("%w: no positive adjustment factor step on %s", ErrUnmappedKISAdjFactorJump, cur.Bar.Date.ISO())
	}
	den := new(big.Int).Mul(big.NewInt(cur.AdjClose.Ticks()), big.NewInt(fixed.Scale))
	won := new(big.Int).Quo(new(big.Int).Add(new(big.Int).Lsh(cross, 1), den), new(big.Int).Lsh(den, 1))
	if !won.IsInt64() || won.Sign() <= 0 {
		return fixed.Price{}, fmt.Errorf("%w: distribution rounds to %s KRW on %s", ErrUnmappedKISAdjFactorJump, won.String(), cur.Bar.Date.ISO())
	}
	return fixed.PriceFromInt(won.Int64())
}

func kisFactorBasePrice(prev, cur kis.DualDailyBar, market instrument.Market) (fixed.Price, error) {
	ratio := splitRatio{num: cur.AdjClose.Ticks(), den: cur.Bar.RawClose.Ticks()}
	base, ok := roundKRXSplitBasePrice(prev.AdjClose, ratio, market, cur.Bar.Date)
	if !ok {
		return fixed.Price{}, fmt.Errorf("%w: cannot rebase %s PrevClose from KIS factor on %s", ErrUnmappedKISAdjFactorJump, cur.Bar.Symbol, cur.Bar.Date.ISO())
	}
	return base, nil
}

func splitCanLeaveFraction(num, den int64) bool {
	return den/gcdInt64(num, den) > 1
}

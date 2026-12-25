package main

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

func isBarOnKRXTickGrid(b timeline.BarPayload, board spec.Board, dt timeline.Date) bool {
	return spec.IsOnKRXTickGrid(b.Open, board, dt) &&
		spec.IsOnKRXTickGrid(b.High, board, dt) &&
		spec.IsOnKRXTickGrid(b.Low, board, dt) &&
		spec.IsOnKRXTickGrid(b.Close, board, dt)
}

type splitRatio struct {
	num int64
	den int64
}

type dayCorpActions struct {
	splits []*opendart.CorpActionEvent
	rights *opendart.CorpActionEvent
}

type parSplitDetection struct {
	num      int64
	den      int64
	basePrev fixed.Int128
}

func gcdInt64(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a < 0 {
		return -a
	}
	return a
}

func combineSplitChains(chain []splitRatio, num, den int64) []splitRatio {
	g := gcdInt64(num, den)
	if g > 1 {
		num /= g
		den /= g
	}
	if len(chain) == 0 {
		return []splitRatio{{num: num, den: den}}
	}
	last := chain[len(chain)-1]
	g1 := gcdInt64(last.num, den)
	g2 := gcdInt64(num, last.den)
	prodNum, err1 := fixed.CheckedMulInt64(last.num/g1, num/g2)
	prodDen, err2 := fixed.CheckedMulInt64(last.den/g2, den/g1)
	if err1 == nil && err2 == nil && prodNum > 0 && prodDen > 0 {
		chain[len(chain)-1] = splitRatio{num: prodNum, den: prodDen}
		return chain
	}
	return append(chain, splitRatio{num: num, den: den})
}

func applySplitChainToPrice(px fixed.Int128, chain []splitRatio) (fixed.Int128, error) {
	cur := px
	for _, r := range chain {
		next, err := cur.MulDivTrunc(fixed.Int128FromRaw(r.num), fixed.Int128FromRaw(r.den))
		if err != nil {
			return fixed.Int128{}, err
		}
		cur = next
	}
	return cur, nil
}

func adjustPrevCloseForSplit(prevClose fixed.Int128, split *opendart.CorpActionEvent) fixed.Int128 {
	if prevClose.IsZero() || split == nil || split.Num <= 0 || split.Den <= 0 {
		return prevClose
	}
	adjPx, err := prevClose.MulDivTrunc(fixed.Int128FromRaw(split.Den), fixed.Int128FromRaw(split.Num))
	if err != nil || adjPx.Sign() <= 0 {
		return prevClose
	}
	return adjPx
}

func roundHalfUpToStep(numTicks, denomTicks *big.Int, step int64) (int64, bool) {
	if step <= 0 {
		return 0, false
	}
	bigStep := big.NewInt(step)
	bStep := new(big.Int).Mul(denomTicks, bigStep)
	twoBStep := new(big.Int).Lsh(bStep, 1)
	twoA := new(big.Int).Lsh(numTicks, 1)
	twoA.Add(twoA, bStep)
	q := new(big.Int).Quo(twoA, twoBStep)
	q.Mul(q, bigStep)
	if !q.IsInt64() {
		return 0, false
	}
	v := q.Int64()
	if v < 1 {
		return 1, true
	}
	return v, true
}

func krxTickSizeWonAt(won int64, board spec.Board, dt timeline.Date) int64 {
	px, err := fixed.Int128FromInt(won)
	if err != nil {
		return 1
	}
	step, err := spec.KRXTickSize(px, board, dt).WholeInt64()
	if err != nil || step <= 0 {
		return 1
	}
	return step
}

func roundKRXSplitBasePrice(prevClose fixed.Int128, ratio splitRatio, board spec.Board, dt timeline.Date) (fixed.Int128, bool) {
	if prevClose.Sign() <= 0 || ratio.num <= 0 || ratio.den <= 0 {
		return fixed.Int128{}, false
	}
	numTicks := new(big.Int).Mul(prevClose.BigInt(), big.NewInt(ratio.den))
	denomTicks := new(big.Int).Mul(big.NewInt(ratio.num), fixed.ScaleInt128.BigInt())
	floorWonBig := new(big.Int).Quo(numTicks, denomTicks)
	if !floorWonBig.IsInt64() {
		return fixed.Int128{}, false
	}
	step1 := krxTickSizeWonAt(floorWonBig.Int64(), board, dt)
	roundedWon, ok := roundHalfUpToStep(numTicks, denomTicks, step1)
	if !ok {
		return fixed.Int128{}, false
	}
	step2 := krxTickSizeWonAt(roundedWon, board, dt)
	if step2 != step1 && roundedWon%step2 != 0 {
		roundedWon, ok = roundHalfUpToStep(numTicks, denomTicks, step2)
		if !ok {
			return fixed.Int128{}, false
		}
	}
	px, err := fixed.Int128FromInt(roundedWon)
	if err != nil {
		return fixed.Int128{}, false
	}
	return px, true
}

func adjustPrevCloseForCorpActions(prevClose fixed.Int128, day dayCorpActions, board spec.Board, dt timeline.Date) fixed.Int128 {
	if prevClose.IsZero() {
		return prevClose
	}
	for _, split := range day.splits {
		if split == nil || split.Num <= 0 || split.Den <= 0 {
			continue
		}
		if basePx, ok := roundKRXSplitBasePrice(prevClose, splitRatio{num: split.Num, den: split.Den}, board, dt); ok {
			prevClose = basePx
		} else {
			prevClose = adjustPrevCloseForSplit(prevClose, split)
		}
	}
	rights := day.rights
	if rights == nil || rights.CashPerShare.Sign() <= 0 || rights.Num <= 0 || rights.Den <= 0 {
		return prevClose
	}
	if terpBase, ok := spec.KRXExRightsBasePrice(spec.ExRightsRequest{
		PrevClose:  prevClose,
		IssuePrice: rights.CashPerShare,
		Num:        rights.Num,
		Den:        rights.Den,
		Board:      board,
		ExDate:     dt,
	}); ok {
		prevClose = terpBase
	}
	return prevClose
}

func isDualBarHalted(db kis.DualDailyBar) bool {
	return isBarHalted(db.Bar)
}

func roundedQuotientInRange(num, den *big.Int) (int64, bool) {
	twoNum := new(big.Int).Lsh(num, 1)
	twoNum.Add(twoNum, den)
	twoDen := new(big.Int).Lsh(den, 1)
	q := new(big.Int).Quo(twoNum, twoDen)
	if !q.IsInt64() {
		return 0, false
	}
	v := q.Int64()
	if v < 2 || v > 1000 {
		return 0, false
	}
	return v, true
}

func estimateParSplitRatio(bigPrevRaw, bigCurRaw, bigPrevAdj, bigCurAdj *big.Int) (splitRatio, bool) {
	lhs := new(big.Int).Mul(bigPrevRaw, bigCurAdj)
	rhs := new(big.Int).Mul(bigCurRaw, bigPrevAdj)
	switch lhs.Cmp(rhs) {
	case 1:
		n, ok := roundedQuotientInRange(lhs, rhs)
		return splitRatio{num: n, den: 1}, ok
	case -1:
		d, ok := roundedQuotientInRange(rhs, lhs)
		return splitRatio{num: 1, den: d}, ok
	default:
		return splitRatio{}, false
	}
}

func isParSplitWithinJumpBounds(prevRaw, curRaw, prevAdj, curAdj *big.Int) bool {
	adjDiff := new(big.Int).Abs(new(big.Int).Sub(curAdj, prevAdj))
	if new(big.Int).Mul(adjDiff, big.NewInt(100)).Cmp(new(big.Int).Mul(prevAdj, big.NewInt(35))) > 0 {
		return false
	}
	minRaw := prevRaw
	if curRaw.Cmp(minRaw) < 0 {
		minRaw = curRaw
	}
	rawDiff := new(big.Int).Abs(new(big.Int).Sub(curRaw, prevRaw))
	return new(big.Int).Mul(rawDiff, big.NewInt(100)).Cmp(new(big.Int).Mul(minRaw, big.NewInt(40))) >= 0
}

func isSplitPredictionClose(basePrev fixed.Int128, cur kis.DualDailyBar, prevAdj *big.Int, board spec.Board) bool {
	bigCurRaw := cur.Bar.Close.BigInt()
	bigCurAdj := cur.AdjClose.BigInt()
	bigBase := basePrev.BigInt()
	twoExp := new(big.Int).Lsh(new(big.Int).Mul(bigBase, bigCurAdj), 1)
	twoExp.Add(twoExp, prevAdj)
	expectedCur := new(big.Int).Quo(twoExp, new(big.Int).Lsh(prevAdj, 1))
	diffTicks := new(big.Int).Abs(new(big.Int).Sub(bigCurRaw, expectedCur))
	twoTickStep := new(big.Int).Mul(big.NewInt(2), spec.KRXTickSize(cur.Bar.Close, board, cur.Bar.Date).BigInt())
	if diffTicks.Cmp(twoTickStep) <= 0 {
		return true
	}
	relDen := new(big.Int).Mul(bigBase, bigCurAdj)
	relNum := new(big.Int).Abs(new(big.Int).Sub(new(big.Int).Mul(bigCurRaw, prevAdj), relDen))
	relNum.Mul(relNum, big.NewInt(100))
	return relNum.Cmp(relDen) <= 0
}

func detectUnfiledKISParSplit(prev, cur kis.DualDailyBar, board spec.Board) (parSplitDetection, bool) {
	if isDualBarHalted(prev) || isDualBarHalted(cur) || !prev.HasAdjFactor() || !cur.HasAdjFactor() {
		return parSplitDetection{}, false
	}
	prevRaw, curRaw := prev.Bar.Close.BigInt(), cur.Bar.Close.BigInt()
	prevAdj, curAdj := prev.AdjClose.BigInt(), cur.AdjClose.BigInt()
	if !isParSplitWithinJumpBounds(prevRaw, curRaw, prevAdj, curAdj) {
		return parSplitDetection{}, false
	}
	ratio, ok := estimateParSplitRatio(prevRaw, curRaw, prevAdj, curAdj)
	if !ok {
		return parSplitDetection{}, false
	}
	basePrev, ok := roundKRXSplitBasePrice(prev.Bar.Close, ratio, board, cur.Bar.Date)
	if !ok || !isSplitPredictionClose(basePrev, cur, prevAdj, board) {
		return parSplitDetection{}, false
	}
	return parSplitDetection{num: ratio.num, den: ratio.den, basePrev: basePrev}, true
}

package main

import (
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type barOHLC struct {
	open  fixed.Price
	high  fixed.Price
	low   fixed.Price
	close fixed.Price
}

func isBarOHLCValid(b barOHLC) bool {
	return !b.open.IsZero() &&
		!b.high.IsZero() &&
		!b.low.IsZero() &&
		!b.close.IsZero() &&
		b.low.Ticks() <= b.open.Ticks() &&
		b.open.Ticks() <= b.high.Ticks() &&
		b.low.Ticks() <= b.close.Ticks() &&
		b.close.Ticks() <= b.high.Ticks()
}

func isBarOnKRXTickGrid(b barOHLC, market instrument.Market, dt timeline.Date) bool {
	return instrument.IsOnKRXTickGrid(b.open, market, dt) &&
		instrument.IsOnKRXTickGrid(b.high, market, dt) &&
		instrument.IsOnKRXTickGrid(b.low, market, dt) &&
		instrument.IsOnKRXTickGrid(b.close, market, dt)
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
	basePrev fixed.Price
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
	prodNum, err1 := fixed.CheckedMul(last.num/g1, num/g2)
	prodDen, err2 := fixed.CheckedMul(last.den/g2, den/g1)
	if err1 == nil && err2 == nil && prodNum > 0 && prodDen > 0 {
		chain[len(chain)-1] = splitRatio{num: prodNum, den: prodDen}
		return chain
	}
	return append(chain, splitRatio{num: num, den: den})
}

func applySplitChainToPrice(px fixed.Price, chain []splitRatio) (fixed.Price, error) {
	cur := px.Ticks()
	for _, r := range chain {
		next, err := fixed.MulDivTrunc(cur, r.num, r.den)
		if err != nil {
			return fixed.Price{}, err
		}
		cur = next
	}
	return fixed.NewPrice(cur)
}

func adjustPrevCloseForSplit(prevClose fixed.Price, split *opendart.CorpActionEvent) fixed.Price {
	if prevClose.IsZero() || split == nil || split.Num <= 0 || split.Den <= 0 {
		return prevClose
	}
	adjTicks, err := fixed.MulDivTrunc(prevClose.Ticks(), split.Den, split.Num)
	if err != nil || adjTicks <= 0 {
		return prevClose
	}
	adjPx, err := fixed.NewPrice(adjTicks)
	if err != nil {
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

func roundKRXSplitBasePrice(prevClose fixed.Price, ratio splitRatio, market instrument.Market, dt timeline.Date) (fixed.Price, bool) {
	if prevClose.Ticks() <= 0 || ratio.num <= 0 || ratio.den <= 0 {
		return fixed.Price{}, false
	}
	numTicks := new(big.Int).Mul(big.NewInt(prevClose.Ticks()), big.NewInt(ratio.den))
	denomTicks := new(big.Int).Mul(big.NewInt(ratio.num), big.NewInt(fixed.Scale))
	floorWonBig := new(big.Int).Quo(numTicks, denomTicks)
	if !floorWonBig.IsInt64() {
		return fixed.Price{}, false
	}
	step1 := instrument.KRXTickSizeWon(floorWonBig.Int64(), market, dt)
	roundedWon, ok := roundHalfUpToStep(numTicks, denomTicks, step1)
	if !ok {
		return fixed.Price{}, false
	}
	step2 := instrument.KRXTickSizeWon(roundedWon, market, dt)
	if step2 != step1 && roundedWon%step2 != 0 {
		roundedWon, ok = roundHalfUpToStep(numTicks, denomTicks, step2)
		if !ok {
			return fixed.Price{}, false
		}
	}
	px, err := fixed.PriceFromInt(roundedWon)
	if err != nil {
		return fixed.Price{}, false
	}
	return px, true
}

func adjustPrevCloseForCorpActions(prevClose fixed.Price, day dayCorpActions, market instrument.Market, dt timeline.Date) fixed.Price {
	if prevClose.IsZero() {
		return prevClose
	}
	for _, split := range day.splits {
		if split == nil || split.Num <= 0 || split.Den <= 0 {
			continue
		}
		if basePx, ok := roundKRXSplitBasePrice(prevClose, splitRatio{num: split.Num, den: split.Den}, market, dt); ok {
			prevClose = basePx
		} else {
			prevClose = adjustPrevCloseForSplit(prevClose, split)
		}
	}
	rights := day.rights
	if rights == nil || rights.CashPerShare.Ticks() <= 0 || rights.Num <= 0 || rights.Den <= 0 {
		return prevClose
	}
	if terpBase, ok := instrument.KRXExRightsBasePrice(instrument.ExRightsRequest{
		PrevClose:  prevClose,
		IssuePrice: rights.CashPerShare,
		Num:        rights.Num,
		Den:        rights.Den,
		Market:     market,
		ExDate:     dt,
	}); ok {
		prevClose = terpBase
	}
	return prevClose
}

func isDualBarHalted(db kis.DualDailyBar) bool {
	return db.Bar.IsHalted || db.Bar.RawOpen.IsZero() || db.Bar.Volume.IsZero()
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

func isParSplitWithinJumpBounds(prevRaw, curRaw, prevAdj, curAdj int64) bool {
	bigPrevAdj := big.NewInt(prevAdj)
	adjDiff := new(big.Int).Abs(new(big.Int).Sub(big.NewInt(curAdj), bigPrevAdj))
	if new(big.Int).Mul(adjDiff, big.NewInt(100)).Cmp(new(big.Int).Mul(bigPrevAdj, big.NewInt(35))) > 0 {
		return false
	}
	minRaw := min(prevRaw, curRaw)
	rawDiff := new(big.Int).Abs(new(big.Int).Sub(big.NewInt(curRaw), big.NewInt(prevRaw)))
	return new(big.Int).Mul(rawDiff, big.NewInt(100)).Cmp(new(big.Int).Mul(big.NewInt(minRaw), big.NewInt(40))) >= 0
}

func isSplitPredictionClose(basePrev fixed.Price, cur kis.DualDailyBar, prevAdj int64, market instrument.Market) bool {
	bigCurRaw := big.NewInt(cur.Bar.RawClose.Ticks())
	bigPrevAdj := big.NewInt(prevAdj)
	bigCurAdj := big.NewInt(cur.AdjClose.Ticks())
	bigBase := big.NewInt(basePrev.Ticks())
	twoExp := new(big.Int).Lsh(new(big.Int).Mul(bigBase, bigCurAdj), 1)
	twoExp.Add(twoExp, bigPrevAdj)
	expectedCur := new(big.Int).Quo(twoExp, new(big.Int).Lsh(bigPrevAdj, 1))
	diffTicks := new(big.Int).Abs(new(big.Int).Sub(bigCurRaw, expectedCur))
	twoTickStep := 2 * instrument.KRXTickSizeWon(cur.Bar.RawClose.Ticks()/fixed.Scale, market, cur.Bar.Date) * fixed.Scale
	if diffTicks.Cmp(big.NewInt(twoTickStep)) <= 0 {
		return true
	}
	relDen := new(big.Int).Mul(bigBase, bigCurAdj)
	relNum := new(big.Int).Abs(new(big.Int).Sub(new(big.Int).Mul(bigCurRaw, bigPrevAdj), relDen))
	relNum.Mul(relNum, big.NewInt(100))
	return relNum.Cmp(relDen) <= 0
}

func detectUnfiledKISParSplit(prev, cur kis.DualDailyBar, market instrument.Market) (parSplitDetection, bool) {
	if isDualBarHalted(prev) || isDualBarHalted(cur) {
		return parSplitDetection{}, false
	}
	prevRaw, curRaw := prev.Bar.RawClose.Ticks(), cur.Bar.RawClose.Ticks()
	prevAdj, curAdj := prev.AdjClose.Ticks(), cur.AdjClose.Ticks()
	if prevRaw <= 0 || curRaw <= 0 || prevAdj <= 0 || curAdj <= 0 {
		return parSplitDetection{}, false
	}
	if !isParSplitWithinJumpBounds(prevRaw, curRaw, prevAdj, curAdj) {
		return parSplitDetection{}, false
	}
	ratio, ok := estimateParSplitRatio(big.NewInt(prevRaw), big.NewInt(curRaw), big.NewInt(prevAdj), big.NewInt(curAdj))
	if !ok {
		return parSplitDetection{}, false
	}
	basePrev, ok := roundKRXSplitBasePrice(prev.Bar.RawClose, ratio, market, cur.Bar.Date)
	if !ok || !isSplitPredictionClose(basePrev, cur, prevAdj, market) {
		return parSplitDetection{}, false
	}
	return parSplitDetection{num: ratio.num, den: ratio.den, basePrev: basePrev}, true
}

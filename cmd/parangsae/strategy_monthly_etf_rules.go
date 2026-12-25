package main

import (
	"slices"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type monthlyETFRule interface {
	weightsBps(h totalReturnHistory, u pinnedETFUniverse, month int) (map[string]int64, error)
}

type equalWeightRule struct{}

type inverseVolRule struct {
	volSessions int
}

type movingAverageRule struct {
	months int
}

type momentumRule struct {
	window returnWindow
	slots  int
}

type lowVolRule struct {
	volSessions int
	slots       int
}

type reversalRule struct {
	window returnWindow
	slots  int
}

type scoredETF struct {
	symbol string
	score  int64
}

func scoreETFs(u pinnedETFUniverse, score func(symbol string) (int64, bool, error)) ([]scoredETF, error) {
	var out []scoredETF
	for _, a := range u.assets {
		v, ok, err := score(a.symbol)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, scoredETF{symbol: a.symbol, score: v})
		}
	}
	return out, nil
}

func firstByScore(scored []scoredETF, n int, precedes func(a, b int64) bool) []scoredETF {
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return precedes(scored[i].score, scored[j].score)
		}
		return scored[i].symbol < scored[j].symbol
	})
	return scored[:min(n, len(scored))]
}

func lowestScores(scored []scoredETF, n int) []scoredETF {
	return firstByScore(scored, n, func(a, b int64) bool { return a < b })
}

func highestScores(scored []scoredETF, n int) []scoredETF {
	return firstByScore(scored, n, func(a, b int64) bool { return a > b })
}

func scoresAbove(scored []scoredETF, floor int64) []scoredETF {
	return slices.DeleteFunc(slices.Clone(scored), func(s scoredETF) bool { return s.score <= floor })
}

func slotWeightsBps(cash string, slots int, held []scoredETF) map[string]int64 {
	slotBps := fixed.BpsDenom / int64(slots)
	weights := make(map[string]int64, len(held)+1)
	for _, s := range held {
		weights[s.symbol] = slotBps
	}
	if idle := slots - len(held); idle > 0 {
		weights[cash] = slotBps * int64(idle)
	}
	return weights
}

func (equalWeightRule) weightsBps(h totalReturnHistory, u pinnedETFUniverse, month int) (map[string]int64, error) {
	listed, err := scoreETFs(u, func(symbol string) (int64, bool, error) {
		_, ok := h.monthEndCloses(symbol, month, 1)
		return 0, ok, nil
	})
	if err != nil || len(listed) == 0 {
		return nil, err
	}
	return slotWeightsBps(u.cash, len(listed), listed), nil
}

func (r inverseVolRule) weightsBps(h totalReturnHistory, u pinnedETFUniverse, month int) (map[string]int64, error) {
	vols := make(map[string]int64, len(u.assets))
	var eligible []string
	for _, a := range u.assets {
		vol, ok, err := h.dailyVol(a.symbol, month, r.volSessions)
		if err != nil {
			return nil, err
		}
		if ok && vol > 0 {
			vols[a.symbol] = vol
			eligible = append(eligible, a.symbol)
		}
	}
	return inverseVolWeightsBps(vols, eligible), nil
}

func (r movingAverageRule) weightsBps(h totalReturnHistory, u pinnedETFUniverse, month int) (map[string]int64, error) {
	scored, err := scoreETFs(u, func(symbol string) (int64, bool, error) {
		closes, ok := h.monthEndCloses(symbol, month, r.months)
		if !ok {
			return 0, false, nil
		}
		var gapSum fixed.Int128
		cur := closes[r.months-1]
		for _, px := range closes {
			diff, err := cur.Sub(px)
			if err != nil {
				return 0, false, err
			}
			gapSum, err = gapSum.Add(diff)
			if err != nil {
				return 0, false, err
			}
		}
		gap, err := gapSum.RawToInt64()
		return gap, err == nil, err
	})
	if err != nil || len(scored) == 0 {
		return nil, err
	}
	return slotWeightsBps(u.cash, len(u.assets), scoresAbove(scored, 0)), nil
}

func (r momentumRule) weightsBps(h totalReturnHistory, u pinnedETFUniverse, month int) (map[string]int64, error) {
	cashRet, ok, err := h.windowReturn(u.cash, month, r.window)
	if err != nil || !ok {
		return nil, err
	}
	scored, err := scoreETFs(u, func(symbol string) (int64, bool, error) { return h.windowReturn(symbol, month, r.window) })
	if err != nil || len(scored) == 0 {
		return nil, err
	}
	return slotWeightsBps(u.cash, r.slots, scoresAbove(highestScores(scored, r.slots), cashRet)), nil
}

func (r lowVolRule) weightsBps(h totalReturnHistory, u pinnedETFUniverse, month int) (map[string]int64, error) {
	scored, err := scoreETFs(u, func(symbol string) (int64, bool, error) {
		vol, ok, err := h.dailyVol(symbol, month, r.volSessions)
		return vol, ok && vol > 0, err
	})
	if err != nil || len(scored) == 0 {
		return nil, err
	}
	return slotWeightsBps(u.cash, r.slots, lowestScores(scored, r.slots)), nil
}

func (r reversalRule) weightsBps(h totalReturnHistory, u pinnedETFUniverse, month int) (map[string]int64, error) {
	scored, err := scoreETFs(u, func(symbol string) (int64, bool, error) { return h.windowReturn(symbol, month, r.window) })
	if err != nil || len(scored) == 0 {
		return nil, err
	}
	return slotWeightsBps(u.cash, r.slots, lowestScores(scored, r.slots)), nil
}

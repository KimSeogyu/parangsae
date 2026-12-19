package mft_mech_flow

import (
	"math"
	"sort"
)

func ComputeAllSleeveSignals(md *MarketData) [][][]float64 {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	out := make([][][]float64, len(SleeveNames))
	for k := range out {
		out[k] = make([][]float64, n)
	}

	f1Fn := buildF1PensionSignal(md)
	f2Fn := buildF2TurnOfMonthSignal(md)
	f3Fn := buildF3TreasuryExtSignal(md)
	f4Fn := buildF4WindowDressingTaxSignal(md)
	f5aFn := buildF5AFOMCSignal(md)
	f5bFn := buildF5BOpExSignal(md)

	fns := []func(int) []float64{f1Fn, f2Fn, f3Fn, f4Fn, f5aFn, f5bFn}
	for k, fn := range fns {
		for t := 0; t < n; t++ {
			w := fn(t)
			row := make([]float64, nSym)
			copy(row, w)
			out[k][t] = row
		}
	}
	return out
}

func mustSymIndex(md *MarketData, sym string) int {
	idx, ok := md.SymIndex[sym]
	if !ok {
		panic("missing required symbol " + sym)
	}
	return idx
}

func buildF1PensionSignal(md *MarketData) func(t int) []float64 {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	eqSyms := []int{mustSymIndex(md, "SPY"), mustSymIndex(md, "QQQ"), mustSymIndex(md, "IWM"), mustSymIndex(md, "MDY")}
	bdSyms := []int{mustSymIndex(md, "TLT"), mustSymIndex(md, "IEF")}

	spreadRet := make([]float64, n)
	for t := 1; t < n; t++ {
		eqR := 0.0
		for _, s := range eqSyms {
			eqR += md.AdjClose[s][t]/md.AdjClose[s][t-1] - 1.0
		}
		eqR /= float64(len(eqSyms))

		bdR := 0.0
		for _, s := range bdSyms {
			bdR += md.AdjClose[s][t]/md.AdjClose[s][t-1] - 1.0
		}
		bdR /= float64(len(bdSyms))
		spreadRet[t] = eqR - bdR
	}

	cal := md.Calendar
	return func(t int) []float64 {
		w := make([]float64, nSym)
		nextIdx := t + 1
		if nextIdx >= n {
			return w
		}
		nextToEnd := cal.TDToMonthEnd[nextIdx]
		nextFromStart := cal.TDFromMonthStart[nextIdx]
		if nextToEnd > 4 && nextFromStart > 2 {
			return w
		}

		var baseIdx int
		var endIdx int
		var rebalMonth int
		if nextToEnd <= 4 {
			baseIdx = cal.PrevMonthEndIdx[nextIdx]
			endIdx = t
			rebalMonth = cal.Month[nextIdx]
		} else {
			prevEnd := cal.PrevMonthEndIdx[nextIdx]
			if prevEnd < 0 {
				return w
			}
			baseIdx = cal.PrevMonthEndIdx[prevEnd]
			endIdx = prevEnd
			rebalMonth = cal.Month[prevEnd]
		}

		if baseIdx < 0 || endIdx < 20 {
			return w
		}

		mtdEq := 0.0
		for _, s := range eqSyms {
			mtdEq += md.AdjClose[s][endIdx]/md.AdjClose[s][baseIdx] - 1.0
		}
		mtdEq /= float64(len(eqSyms))

		mtdBd := 0.0
		for _, s := range bdSyms {
			mtdBd += md.AdjClose[s][endIdx]/md.AdjClose[s][baseIdx] - 1.0
		}
		mtdBd /= float64(len(bdSyms))

		mtdSpread := mtdEq - mtdBd
		sigma20d := sampleStd(spreadRet[endIdx-19:endIdx+1]) * math.Sqrt(20.0)
		if sigma20d <= 0.0 || math.Abs(mtdSpread) <= sigma20d {
			return w
		}

		gross := 0.80
		if rebalMonth == 3 || rebalMonth == 6 || rebalMonth == 9 || rebalMonth == 12 {
			gross = 1.0
		}
		side := 0.5 * gross

		if mtdSpread > sigma20d {
			for _, s := range bdSyms {
				w[s] = side / float64(len(bdSyms))
			}
			for _, s := range eqSyms {
				w[s] = -side / float64(len(eqSyms))
			}
		} else {
			for _, s := range eqSyms {
				w[s] = side / float64(len(eqSyms))
			}
			for _, s := range bdSyms {
				w[s] = -side / float64(len(bdSyms))
			}
		}
		return w
	}
}

func buildF2TurnOfMonthSignal(md *MarketData) func(t int) []float64 {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	spyIdx := mustSymIndex(md, "SPY")
	iwmIdx := mustSymIndex(md, "IWM")
	cal := md.Calendar

	return func(t int) []float64 {
		w := make([]float64, nSym)
		nextIdx := t + 1
		if nextIdx >= n {
			return w
		}
		if cal.TDToMonthEnd[nextIdx] <= 1 || cal.TDFromMonthStart[nextIdx] <= 2 {
			scale := 1.0
			if md.VIXClose[t]/md.VIX3MClose[t] >= 1.0 {
				scale = 0.5
			}
			w[spyIdx] = 0.5 * scale
			w[iwmIdx] = 0.5 * scale
		}
		return w
	}
}

func buildF3TreasuryExtSignal(md *MarketData) func(t int) []float64 {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	tltIdx := mustSymIndex(md, "TLT")
	iefIdx := mustSymIndex(md, "IEF")
	shyIdx := mustSymIndex(md, "SHY")
	cal := md.Calendar

	return func(t int) []float64 {
		w := make([]float64, nSym)
		nextIdx := t + 1
		if nextIdx >= n {
			return w
		}
		if cal.TDToMonthEnd[nextIdx] <= 3 {
			w[tltIdx] = 0.30
			w[iefIdx] = 0.20
			w[shyIdx] = -0.50
		}
		return w
	}
}

type sectorRank struct {
	symIdx int
	name   string
	ret60  float64
}

func buildF4WindowDressingTaxSignal(md *MarketData) func(t int) []float64 {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	secIdx := make([]int, len(SectorETFs))
	for i, s := range SectorETFs {
		secIdx[i] = mustSymIndex(md, s)
	}
	iwmIdx := mustSymIndex(md, "IWM")
	xrtIdx := mustSymIndex(md, "XRT")
	xbiIdx := mustSymIndex(md, "XBI")
	spyIdx := mustSymIndex(md, "SPY")
	cal := md.Calendar

	return func(t int) []float64 {
		w := make([]float64, nSym)
		nextIdx := t + 1
		if nextIdx >= n {
			return w
		}
		nm := cal.Month[nextIdx]

		if (nm == 3 || nm == 6 || nm == 9) && cal.TDToMonthEnd[nextIdx] <= 9 {
			offsetIntoWindow := 9 - cal.TDToMonthEnd[nextIdx]
			entrySigIdx := t - offsetIntoWindow
			if entrySigIdx < 60 {
				return w
			}
			ranks := make([]sectorRank, len(secIdx))
			for i, si := range secIdx {
				r60 := md.AdjClose[si][entrySigIdx]/md.AdjClose[si][entrySigIdx-60] - 1.0
				ranks[i] = sectorRank{symIdx: si, name: SectorETFs[i], ret60: r60}
			}
			sort.Slice(ranks, func(a, b int) bool {
				if ranks[a].ret60 != ranks[b].ret60 {
					return ranks[a].ret60 > ranks[b].ret60
				}
				return ranks[a].name < ranks[b].name
			})
			for i := 0; i < 3; i++ {
				w[ranks[i].symIdx] = 0.5 / 3.0
			}
			for i := len(ranks) - 3; i < len(ranks); i++ {
				w[ranks[i].symIdx] = -0.5 / 3.0
			}
			return w
		}

		if (nm == 12 && cal.TDToMonthEnd[nextIdx] <= 5) || (nm == 1 && cal.TDFromMonthStart[nextIdx] <= 5) {
			w[iwmIdx] = 0.5 / 3.0
			w[xrtIdx] = 0.5 / 3.0
			w[xbiIdx] = 0.5 / 3.0
			w[spyIdx] = -0.50
		}
		return w
	}
}

func buildF5AFOMCSignal(md *MarketData) func(t int) []float64 {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	spyIdx := mustSymIndex(md, "SPY")
	cal := md.Calendar

	return func(t int) []float64 {
		w := make([]float64, nSym)
		nextIdx := t + 1
		if nextIdx >= n {
			return w
		}
		isPreDay := (nextIdx+1 < n) && cal.IsFOMC[nextIdx+1]
		isAnnDay := cal.IsFOMC[nextIdx]
		if isPreDay || isAnnDay {
			w[spyIdx] = 1.0
		}
		return w
	}
}

func buildF5BOpExSignal(md *MarketData) func(t int) []float64 {
	n := len(md.Dates)
	nSym := len(md.Symbols)
	spyIdx := mustSymIndex(md, "SPY")
	qqqIdx := mustSymIndex(md, "QQQ")
	cal := md.Calendar

	return func(t int) []float64 {
		w := make([]float64, nSym)
		nextIdx := t + 1
		if nextIdx >= n {
			return w
		}
		if cal.IsOpExActive[nextIdx] {
			scale := 1.0
			if md.VIXClose[t]/md.VIX3MClose[t] >= 1.0 {
				scale = 0.5
			}
			w[spyIdx] = 0.5 * scale
			w[qqqIdx] = 0.5 * scale
		}
		return w
	}
}

func BuildSPYBenchmarkSignal(md *MarketData) func(t int) []float64 {
	nSym := len(md.Symbols)
	spyIdx := mustSymIndex(md, "SPY")
	return func(t int) []float64 {
		if t == 0 {
			w := make([]float64, nSym)
			w[spyIdx] = 1.0
			return w
		}
		return nil
	}
}

func Build6040BenchmarkSignal(md *MarketData) func(t int) []float64 {
	nSym := len(md.Symbols)
	spyIdx := mustSymIndex(md, "SPY")
	iefIdx := mustSymIndex(md, "IEF")
	cal := md.Calendar
	return func(t int) []float64 {
		if t == 0 || cal.TDToMonthEnd[t] == 0 {
			w := make([]float64, nSym)
			w[spyIdx] = 0.60
			w[iefIdx] = 0.40
			return w
		}
		return nil
	}
}

func sampleStd(xs []float64) float64 {
	n := len(xs)
	if n < 2 {
		return 0.0
	}
	mean := 0.0
	for _, v := range xs {
		mean += v
	}
	mean /= float64(n)
	ss := 0.0
	for _, v := range xs {
		d := v - mean
		ss += d * d
	}
	return math.Sqrt(ss / float64(n-1))
}

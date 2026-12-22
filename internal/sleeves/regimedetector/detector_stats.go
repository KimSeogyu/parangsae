package regimedetector

import (
	"math"
	"sort"
	"time"
)

func sortBarsCopy(bars []DailyBar) []DailyBar {
	if len(bars) == 0 {
		return nil
	}
	cp := make([]DailyBar, len(bars))
	copy(cp, bars)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].Date < cp[j].Date
	})
	dedup := cp[:0]
	for _, b := range cp {
		if len(dedup) > 0 && dedup[len(dedup)-1].Date == b.Date {
			dedup[len(dedup)-1] = b
			continue
		}
		dedup = append(dedup, b)
	}
	return dedup
}

func sortFundingCopy(pts []FundingPoint) []FundingPoint {
	if len(pts) == 0 {
		return nil
	}
	cp := make([]FundingPoint, len(pts))
	copy(cp, pts)
	sort.Slice(cp, func(i, j int) bool {
		return cp[i].TimeMS < cp[j].TimeMS
	})
	dedup := cp[:0]
	for _, p := range cp {
		if len(dedup) > 0 && dedup[len(dedup)-1].TimeMS == p.TimeMS {
			dedup[len(dedup)-1] = p
			continue
		}
		dedup = append(dedup, p)
	}
	return dedup
}

func extractTotalReturnPrices(bars []DailyBar) []float64 {
	prices := make([]float64, len(bars))
	for i, b := range bars {
		if b.AdjClose > 0 {
			prices[i] = b.AdjClose
		} else {
			prices[i] = b.Close
		}
	}
	return prices
}

func alignPricesCausal(masterDates []string, bars []DailyBar, useAdjClose bool) []float64 {
	out := make([]float64, len(masterDates))
	if len(bars) == 0 {
		return out
	}
	j := 0
	lastPrice := 0.0
	for i, d := range masterDates {
		for j < len(bars) && bars[j].Date <= d {
			p := bars[j].Close
			if useAdjClose && bars[j].AdjClose > 0 {
				p = bars[j].AdjClose
			}
			if p > 0 {
				lastPrice = p
			}
			j++
		}
		out[i] = lastPrice
	}
	return out
}

func computeSimpleReturns(prices []float64) []float64 {
	ret := make([]float64, len(prices))
	for i := 1; i < len(prices); i++ {
		if prices[i-1] > 0 && prices[i] > 0 {
			ret[i] = prices[i]/prices[i-1] - 1.0
		} else {
			ret[i] = math.NaN()
		}
	}
	if len(ret) > 0 {
		ret[0] = math.NaN()
	}
	return ret
}

func rollingAnnualizedVol(ret []float64, idx, window int) float64 {
	start := idx - window + 1
	if start < 1 {
		start = 1
	}
	var vals []float64
	for k := start; k <= idx; k++ {
		if !math.IsNaN(ret[k]) {
			vals = append(vals, ret[k])
		}
	}
	if len(vals) < 2 {
		return 0
	}
	mean := 0.0
	for _, v := range vals {
		mean += v
	}
	mean /= float64(len(vals))
	sumSq := 0.0
	for _, v := range vals {
		d := v - mean
		sumSq += d * d
	}
	variance := sumSq / float64(len(vals)-1)
	return math.Sqrt(variance) * math.Sqrt(252.0)
}

func kaufmanER(prices []float64, idx, window int) float64 {
	if idx < window || prices[idx] <= 0 || prices[idx-window] <= 0 {
		return 0
	}
	change := math.Abs(prices[idx] - prices[idx-window])
	volatility := 0.0
	for k := idx - window + 1; k <= idx; k++ {
		if prices[k] <= 0 || prices[k-1] <= 0 {
			return 0
		}
		volatility += math.Abs(prices[k] - prices[k-1])
	}
	if volatility <= 1e-12 {
		return 0
	}
	return clamp01(change / volatility)
}

func trailingReturn(prices []float64, idx, window int) float64 {
	if idx < window || prices[idx] <= 0 || prices[idx-window] <= 0 {
		return 0
	}
	return prices[idx]/prices[idx-window] - 1.0
}

func trailingDrawdown(prices []float64, idx, window int) float64 {
	if prices[idx] <= 0 {
		return 0
	}
	start := idx - window + 1
	if start < 0 {
		start = 0
	}
	peak := 0.0
	for k := start; k <= idx; k++ {
		if prices[k] > peak {
			peak = prices[k]
		}
	}
	if peak <= 0 {
		return 0
	}
	return prices[idx]/peak - 1.0
}

func rollingCorrelation(x, y []float64, idx, window int) float64 {
	start := idx - window + 1
	if start < 1 {
		start = 1
	}
	var xs, ys []float64
	for k := start; k <= idx; k++ {
		if !math.IsNaN(x[k]) && !math.IsNaN(y[k]) {
			xs = append(xs, x[k])
			ys = append(ys, y[k])
		}
	}
	n := len(xs)
	if n < 20 {
		return 0
	}
	var mx, my float64
	for i := 0; i < n; i++ {
		mx += xs[i]
		my += ys[i]
	}
	mx /= float64(n)
	my /= float64(n)

	var cov, vx, vy float64
	for i := 0; i < n; i++ {
		dx := xs[i] - mx
		dy := ys[i] - my
		cov += dx * dy
		vx += dx * dx
		vy += dy * dy
	}
	denom := math.Sqrt(vx * vy)
	if denom <= 1e-15 {
		return 0
	}
	c := cov / denom
	if c > 1.0 {
		return 1.0
	}
	if c < -1.0 {
		return -1.0
	}
	return c
}

func endOfDayUTCMS(date string) int64 {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return 0
	}
	return t.UTC().Add(24*time.Hour - time.Millisecond).UnixMilli()
}

type fundingMetrics struct {
	f7APR      float64
	f30APR     float64
	activeSyms int
}

func windowFundingAPR(pts []FundingPoint, cursor int, endMS int64) (float64, float64, bool) {
	const msPerDay int64 = 24 * 60 * 60 * 1000
	const annualizeFactor = 3.0 * 365.0 * 100.0
	start7MS := endMS - 7*msPerDay
	start30MS := endMS - 30*msPerDay

	var s7, s30 float64
	var n7, n30 int
	for k := cursor - 1; k >= 0; k-- {
		ts := pts[k].TimeMS
		if ts <= start30MS {
			break
		}
		s30 += pts[k].Rate
		n30++
		if ts > start7MS {
			s7 += pts[k].Rate
			n7++
		}
	}
	if n7 < 3 || n30 < 3 {
		return 0, 0, false
	}
	return (s7 / float64(n7)) * annualizeFactor, (s30 / float64(n30)) * annualizeFactor, true
}

func causalFundingMetrics(sortedFunding map[string][]FundingPoint, cursors map[string]int, symbols []string, endMS int64) (fundingMetrics, bool) {
	sum7, sum30 := 0.0, 0.0
	active := 0
	for _, sym := range symbols {
		pts := sortedFunding[sym]
		c := cursors[sym]
		for c < len(pts) && pts[c].TimeMS <= endMS {
			c++
		}
		cursors[sym] = c
		f7, f30, ok := windowFundingAPR(pts, c, endMS)
		if !ok {
			continue
		}
		sum7 += f7
		sum30 += f30
		active++
	}
	if active == 0 {
		return fundingMetrics{}, false
	}
	return fundingMetrics{
		f7APR:      sum7 / float64(active),
		f30APR:     sum30 / float64(active),
		activeSyms: active,
	}, true
}

func averageLiveBasisBps(liveBasis map[string]LiveBasisPoint, symbols []string) (float64, bool) {
	sum := 0.0
	cnt := 0
	for _, sym := range symbols {
		if bp, ok := liveBasis[sym]; ok && bp.IndexPrice > 0 {
			sum += bp.BasisBps
			cnt++
		}
	}
	if cnt == 0 {
		return 0, false
	}
	return sum / float64(cnt), true
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v < 0.0 {
		return 0.0
	}
	if v > 1.0 {
		return 1.0
	}
	return v
}

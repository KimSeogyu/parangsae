package main

import (
	"fmt"
	"math/big"
	"math/bits"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const noSquaredReturn int64 = -1

type symbolCloses struct {
	Closes  []fixed.Int128 `json:"closes"`
	SqRets  []int64        `json:"sq_rets"`
	LastBar timeline.Date  `json:"last_bar"`
}

type barHistory struct {
	BySymbol map[string]*symbolCloses     `json:"by_symbol"`
	Sorted   []string                     `json:"sorted"`
	IDs      map[string]spec.InstrumentID `json:"ids"`
	scratch  rebalanceScratch
	MaxKeep  int `json:"max_keep"`
}

func newBarHistory(maxKeep int) *barHistory {
	if maxKeep < 2 {
		maxKeep = 2
	}
	return &barHistory{
		BySymbol: make(map[string]*symbolCloses),
		IDs:      make(map[string]spec.InstrumentID),
		scratch:  rebalanceScratch{weightsBps: make(map[string]int64)},
		MaxKeep:  maxKeep,
	}
}

func (h *barHistory) ensureScratch() {
	if h.scratch.weightsBps == nil {
		h.scratch.weightsBps = make(map[string]int64)
	}
	if h.BySymbol == nil {
		h.BySymbol = make(map[string]*symbolCloses)
	}
	if h.IDs == nil {
		h.IDs = make(map[string]spec.InstrumentID)
	}
}

func (h *barHistory) ingestStep(bars []stratBar, etfOnly bool) {
	h.ensureScratch()
	for _, bar := range bars {
		if !isVerifiedTradedBar(bar) {
			continue
		}
		if etfOnly && bar.ID.MarketType != spec.MarketETF {
			continue
		}
		sym := bar.ID.NativeSymbol
		seq := h.symbol(sym)
		if !seq.LastBar.IsZero() && !bar.Date.After(seq.LastBar) {
			continue
		}
		seq.LastBar = bar.Date
		h.IDs[sym] = bar.ID
		seq.push(bar.Close, h.MaxKeep)
	}
}

func (h *barHistory) symbol(sym string) *symbolCloses {
	if seq := h.BySymbol[sym]; seq != nil {
		return seq
	}
	seq := &symbolCloses{Closes: make([]fixed.Int128, 0, h.MaxKeep), SqRets: make([]int64, 0, h.MaxKeep)}
	h.BySymbol[sym] = seq
	h.Sorted = append(h.Sorted, sym)
	sort.Strings(h.Sorted)
	return seq
}

func (s *symbolCloses) push(closePx fixed.Int128, maxKeep int) {
	sqRet := noSquaredReturn
	if n := len(s.Closes); n > 0 {
		if ret, ok := clampedReturnBps(closePx, s.Closes[n-1]); ok {
			sqRet = ret * ret
		}
	}
	if len(s.Closes) == maxKeep {
		s.Closes = s.Closes[:copy(s.Closes, s.Closes[1:])]
		s.SqRets = s.SqRets[:copy(s.SqRets, s.SqRets[1:])]
	}
	s.Closes = append(s.Closes, closePx)
	s.SqRets = append(s.SqRets, sqRet)
}

func (h *barHistory) symbols() []string {
	return h.Sorted
}

func (h *barHistory) windowReturnBps(sym string, lookback, skip int) (int64, bool) {
	return h.BySymbol[sym].windowReturnBps(lookback, skip)
}

func (s *symbolCloses) windowReturnBps(lookback, skip int) (int64, bool) {
	if s == nil || len(s.Closes) < lookback+skip+1 {
		return 0, false
	}
	endIdx := len(s.Closes) - 1 - skip
	startIdx := endIdx - lookback
	if startIdx < 0 || endIdx <= startIdx {
		return 0, false
	}
	return clampedReturnBps(s.Closes[endIdx], s.Closes[startIdx])
}

func (h *barHistory) realizedVolBps(sym string, window int) (int64, bool) {
	return h.BySymbol[sym].realizedVolBps(window)
}

func (s *symbolCloses) realizedVolBps(window int) (int64, bool) {
	if s == nil || window < 2 || len(s.Closes) < window+1 {
		return 0, false
	}
	var sumHi, sumLo, carry uint64
	var count uint64
	for _, sqRet := range s.SqRets[len(s.SqRets)-window:] {
		if sqRet == noSquaredReturn {
			continue
		}
		sumLo, carry = bits.Add64(sumLo, uint64(sqRet), 0)
		sumHi += carry
		count++
	}
	if count == 0 {
		return 0, false
	}
	mean, _ := bits.Div64(sumHi, sumLo, count)
	return int64(isqrtUint64(mean)), true
}

func isqrtUint64(n uint64) uint64 {
	if n < 2 {
		return n
	}
	x := uint64(1) << ((bits.Len64(n) + 1) / 2)
	for {
		y := (x + n/x) / 2
		if y >= x {
			return x
		}
		x = y
	}
}

func inverseVolWeightsBps(vols map[string]int64, syms []string) map[string]int64 {
	out := make(map[string]int64, len(syms))
	addInverseVolWeightsBps(out, vols, syms)
	return out
}

func addInverseVolWeightsBps(out, vols map[string]int64, syms []string) {
	type invEntry struct {
		sym string
		w   *big.Int
	}
	var items []invEntry
	scale := big.NewInt(inverseVolScale)
	total := big.NewInt(0)
	for _, sym := range syms {
		v := vols[sym]
		if v <= 0 {
			continue
		}
		inv := new(big.Int).Quo(scale, big.NewInt(v))
		if inv.Sign() <= 0 {
			continue
		}
		items = append(items, invEntry{sym: sym, w: inv})
		total.Add(total, inv)
	}
	if total.Sign() <= 0 {
		return
	}
	bpsDenom := big.NewInt(fixed.BpsDenom)
	var allocated int64
	for _, it := range items {
		w := new(big.Int).Quo(new(big.Int).Mul(it.w, bpsDenom), total).Int64()
		if w > 0 && allocated+w <= fixed.BpsDenom {
			out[it.sym] = w
			allocated += w
		}
	}
}

func lastCompletedKRXSession(availUs int64, today timeline.Date) timeline.Date {
	cal := krxCalendar()
	if cal.IsTradingDay(today) && availUs >= cal.SessionCloseMicros(today) {
		return today
	}
	return cal.AddTradingDays(today, -1)
}

type seriesQueryReq struct {
	feed           *stratFeedState
	seriesName     string
	wantUnit       timeline.MetricUnit
	availUs        int64
	maxLagSessions int
}

func latestSeriesInt128(req seriesQueryReq) (fixed.Int128, error) {
	rec, ok := req.feed.LatestSeries[seriesMapKey(req.seriesName, "")]
	if !ok {
		today := timeline.DateFromKSTMicros(timeline.UtcMicros(req.availUs))
		return fixed.Int128{}, fmt.Errorf("%w: no %s print visible at %s", errRegimeSeriesMissing, req.seriesName, today.ISO())
	}
	if rec.Unit != req.wantUnit {
		return fixed.Int128{}, fmt.Errorf("%w: %s dated %s has unit %s, want %s", errRegimeSeriesInvalid, req.seriesName, rec.Date.ISO(), rec.Unit, req.wantUnit)
	}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(req.availUs))
	oldest := krxCalendar().AddTradingDays(lastCompletedKRXSession(req.availUs, today), -req.maxLagSessions)
	if rec.Date.Before(oldest) {
		return fixed.Int128{}, fmt.Errorf("%w: %s last dated %s, more than %d KRX session(s) before %s", errRegimeSeriesStale, req.seriesName, rec.Date.ISO(), req.maxLagSessions, today.ISO())
	}
	return rec.Value, nil
}

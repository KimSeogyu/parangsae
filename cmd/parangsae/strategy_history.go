package main

import (
	"math/bits"
	"sort"

	"parangsae/internal/engine"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

const noSquaredReturn int64 = -1

type symbolCloses struct {
	closes  []fixed.Price
	sqRets  []int64
	lastBar timeline.Date
}

type barHistory struct {
	bySymbol map[string]*symbolCloses
	sorted   []string
	markets  map[string]instrument.Market
	scratch  rebalanceScratch
	maxKeep  int
}

func newBarHistory(maxKeep int) *barHistory {
	if maxKeep < 2 {
		maxKeep = 2
	}
	return &barHistory{
		bySymbol: make(map[string]*symbolCloses),
		markets:  make(map[string]instrument.Market),
		scratch:  rebalanceScratch{weightsBps: make(map[string]int64)},
		maxKeep:  maxKeep,
	}
}

func isVerifiedTradedBar(bar pit.MarketBar) bool {
	return bar.VerifiedRaw && !bar.IsHalted && !bar.IsDelisted && !bar.Volume.IsZero() && bar.RawClose.Ticks() > 0
}

func (h *barHistory) ingest(ctx *engine.CausalContext, etfOnly bool) {
	today := ctx.Date()
	for cf := range ctx.StepFacts() {
		f := cf.Value()
		if f.Kind != timeline.FactBar {
			continue
		}
		bar, ok := f.Payload.(pit.MarketBar)
		if !ok || bar.Date != today || !isVerifiedTradedBar(bar) {
			continue
		}
		mkt := resolveBarMarket(bar)
		if etfOnly && mkt != instrument.MarketKRXETF {
			continue
		}
		seq := h.symbol(bar.Symbol)
		if !seq.lastBar.IsZero() && !bar.Date.After(seq.lastBar) {
			continue
		}
		seq.lastBar = bar.Date
		h.markets[bar.Symbol] = mkt
		seq.push(bar.RawClose, h.maxKeep)
	}
}

func (h *barHistory) symbol(sym string) *symbolCloses {
	if seq := h.bySymbol[sym]; seq != nil {
		return seq
	}
	seq := &symbolCloses{closes: make([]fixed.Price, 0, h.maxKeep), sqRets: make([]int64, 0, h.maxKeep)}
	h.bySymbol[sym] = seq
	h.sorted = append(h.sorted, sym)
	sort.Strings(h.sorted)
	return seq
}

func (s *symbolCloses) push(closePx fixed.Price, maxKeep int) {
	sqRet := noSquaredReturn
	if n := len(s.closes); n > 0 {
		if ret, ok := clampedReturnBps(closePx, s.closes[n-1]); ok {
			sqRet = ret * ret
		}
	}
	if len(s.closes) == maxKeep {
		s.closes = s.closes[:copy(s.closes, s.closes[1:])]
		s.sqRets = s.sqRets[:copy(s.sqRets, s.sqRets[1:])]
	}
	s.closes = append(s.closes, closePx)
	s.sqRets = append(s.sqRets, sqRet)
}

func (h *barHistory) symbols() []string {
	return h.sorted
}

func (h *barHistory) closes(sym string) []fixed.Price {
	if seq := h.bySymbol[sym]; seq != nil {
		return seq.closes
	}
	return nil
}

func (h *barHistory) windowReturnBps(sym string, lookback, skip int) (int64, bool) {
	seq := h.closes(sym)
	if len(seq) < lookback+skip+1 {
		return 0, false
	}
	endIdx := len(seq) - 1 - skip
	startIdx := endIdx - lookback
	if startIdx < 0 || endIdx <= startIdx {
		return 0, false
	}
	return clampedReturnBps(seq[endIdx], seq[startIdx])
}

func (h *barHistory) realizedVolBps(sym string, window int) (int64, bool) {
	seq := h.bySymbol[sym]
	if seq == nil || window < 2 || len(seq.closes) < window+1 {
		return 0, false
	}
	var sumHi, sumLo, carry uint64
	var count uint64
	for _, sqRet := range seq.sqRets[len(seq.sqRets)-window:] {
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
		w   int64
	}
	var buf [16]invEntry
	items := buf[:0]
	var total int64
	for _, sym := range syms {
		v := vols[sym]
		if v <= 0 {
			continue
		}
		inv := inverseVolScale / v
		if inv <= 0 {
			continue
		}
		items = append(items, invEntry{sym: sym, w: inv})
		total += inv
	}
	if total <= 0 {
		return
	}
	var allocated int64
	for _, it := range items {
		w := it.w * fixed.BpsDenom / total
		if w > 0 && allocated+w <= fixed.BpsDenom {
			out[it.sym] = w
			allocated += w
		}
	}
}

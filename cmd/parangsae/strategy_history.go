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

type barHistory struct {
	closes  map[string][]fixed.Price
	lastDt  map[string]timeline.Date
	markets map[string]instrument.Market
	maxKeep int
}

func newBarHistory(maxKeep int) *barHistory {
	if maxKeep < 2 {
		maxKeep = 2
	}
	return &barHistory{
		closes:  make(map[string][]fixed.Price),
		lastDt:  make(map[string]timeline.Date),
		markets: make(map[string]instrument.Market),
		maxKeep: maxKeep,
	}
}

func isVerifiedTradedBar(bar pit.MarketBar) bool {
	return bar.VerifiedRaw && !bar.IsHalted && !bar.IsDelisted && !bar.Volume.IsZero() && bar.RawClose.Ticks() > 0
}

func (h *barHistory) ingest(ctx *engine.CausalContext, etfOnly bool) {
	today := ctx.Date()
	for _, cf := range ctx.StepFacts() {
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
		if prevDt, seen := h.lastDt[bar.Symbol]; seen && !bar.Date.After(prevDt) {
			continue
		}
		h.lastDt[bar.Symbol] = bar.Date
		h.markets[bar.Symbol] = mkt
		h.push(bar.Symbol, bar.RawClose)
	}
}

func (h *barHistory) push(sym string, closePx fixed.Price) {
	seq := h.closes[sym]
	if seq == nil {
		seq = make([]fixed.Price, 0, h.maxKeep)
	}
	if len(seq) == h.maxKeep {
		copy(seq, seq[1:])
		seq = seq[:h.maxKeep-1]
	}
	h.closes[sym] = append(seq, closePx)
}

func (h *barHistory) symbols() []string {
	if len(h.closes) == 0 {
		return nil
	}
	out := make([]string, 0, len(h.closes))
	for sym := range h.closes {
		out = append(out, sym)
	}
	sort.Strings(out)
	return out
}

func (h *barHistory) windowReturnBps(sym string, lookback, skip int) (int64, bool) {
	seq := h.closes[sym]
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
	seq := h.closes[sym]
	if window < 2 || len(seq) < window+1 {
		return 0, false
	}
	var sumHi, sumLo, carry uint64
	var count uint64
	for i := len(seq) - window; i < len(seq); i++ {
		ret, ok := clampedReturnBps(seq[i], seq[i-1])
		if !ok {
			continue
		}
		sumLo, carry = bits.Add64(sumLo, uint64(ret*ret), 0)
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
	type invEntry struct {
		sym string
		w   int64
	}
	var items []invEntry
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
	out := make(map[string]int64, len(items))
	if total <= 0 {
		return out
	}
	var allocated int64
	for _, it := range items {
		w := it.w * fixed.BpsDenom / total
		if w > 0 && allocated+w <= fixed.BpsDenom {
			out[it.sym] = w
			allocated += w
		}
	}
	return out
}

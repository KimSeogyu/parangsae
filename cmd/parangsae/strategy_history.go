package main

import (
	"math/big"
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

func (h *barHistory) ingest(ctx *engine.CausalContext, etfOnly bool) {
	today := ctx.Date()
	for _, cf := range ctx.StepFacts() {
		f := cf.Value()
		if f.Kind != timeline.FactBar {
			continue
		}
		bar, ok := f.Payload.(pit.MarketBar)
		if !ok || bar.Date != today || !bar.VerifiedRaw || bar.IsHalted || bar.IsDelisted || bar.Volume.IsZero() || bar.RawClose.Ticks() <= 0 {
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
		seq := append(h.closes[bar.Symbol], bar.RawClose)
		if len(seq) > h.maxKeep {
			seq = append([]fixed.Price(nil), seq[len(seq)-h.maxKeep:]...)
		}
		h.closes[bar.Symbol] = seq
	}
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
	sumSq := new(big.Int)
	var sq, rb big.Int
	var count int64
	for i := len(seq) - window; i < len(seq); i++ {
		ret, ok := clampedReturnBps(seq[i], seq[i-1])
		if !ok {
			continue
		}
		rb.SetInt64(ret)
		sq.Mul(&rb, &rb)
		sumSq.Add(sumSq, &sq)
		count++
	}
	if count == 0 {
		return 0, false
	}
	var mean big.Int
	mean.Quo(sumSq, big.NewInt(count))
	return isqrtBig(&mean), true
}

func inverseVolWeightsBps(vols map[string]int64, syms []string) map[string]int64 {
	type invEntry struct {
		sym string
		w   *big.Int
	}
	var items []invEntry
	total := new(big.Int)
	lcmScale := big.NewInt(1_000_000_000)
	for _, sym := range syms {
		v := vols[sym]
		if v <= 0 {
			continue
		}
		inv := new(big.Int).Quo(lcmScale, big.NewInt(v))
		if inv.Sign() <= 0 {
			continue
		}
		items = append(items, invEntry{sym: sym, w: inv})
		total.Add(total, inv)
	}
	out := make(map[string]int64, len(items))
	if total.Sign() <= 0 {
		return out
	}
	bpsBig := big.NewInt(fixed.BpsDenom)
	var num, q big.Int
	var allocated int64
	for _, it := range items {
		num.Mul(it.w, bpsBig)
		q.Quo(&num, total)
		w := q.Int64()
		if w > 0 && allocated+w <= fixed.BpsDenom {
			out[it.sym] = w
			allocated += w
		}
	}
	return out
}

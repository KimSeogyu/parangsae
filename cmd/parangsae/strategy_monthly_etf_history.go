package main

import (
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type datedClose struct {
	date timeline.Date
	px   fixed.Price
}

type totalReturnHistory struct {
	series map[string][]datedClose
}

type returnWindow struct {
	months int
	skip   int
}

func (h totalReturnHistory) add(symbol string, d timeline.Date, px fixed.Price) {
	seq := h.series[symbol]
	if n := len(seq); n > 0 && !d.After(seq[n-1].date) {
		return
	}
	h.series[symbol] = append(seq, datedClose{date: d, px: px})
}

func (h totalReturnHistory) dropBefore(first timeline.Date) {
	for symbol, seq := range h.series {
		n := 0
		for n < len(seq) && seq[n].date.Before(first) {
			n++
		}
		h.series[symbol] = slices.Delete(seq, 0, n)
	}
}

func (h totalReturnHistory) lastClose(symbol string) (fixed.Price, bool) {
	seq := h.series[symbol]
	if len(seq) == 0 {
		return fixed.Price{}, false
	}
	return seq[len(seq)-1].px, true
}

func (h totalReturnHistory) rescale(symbol string, num, den int64) error {
	seq := h.series[symbol]
	for i := range seq {
		ticks, err := fixed.MulDivTrunc(seq[i].px.Ticks(), num, den)
		if err != nil {
			return err
		}
		if ticks <= 0 {
			return fmt.Errorf("%w: %s close on %s vanishes under adjustment %d/%d", errETFHistoryInvalid, symbol, seq[i].date.ISO(), num, den)
		}
		if seq[i].px, err = fixed.NewPrice(ticks); err != nil {
			return err
		}
	}
	return nil
}

func (h totalReturnHistory) applyDistribution(symbol string, perShare fixed.Price) error {
	last, ok := h.lastClose(symbol)
	if !ok {
		return nil
	}
	if perShare.Ticks() >= last.Ticks() {
		return fmt.Errorf("%w: %s distribution %s is not below its prior close %s", errETFHistoryInvalid, symbol, fixed.FormatDecimal(perShare.Ticks()), fixed.FormatDecimal(last.Ticks()))
	}
	return h.rescale(symbol, last.Ticks()-perShare.Ticks(), last.Ticks())
}

func (h totalReturnHistory) monthEndCloses(symbol string, month, n int) ([]int64, bool) {
	out := make([]int64, n)
	filled := 0
	seq := h.series[symbol]
	for i := len(seq) - 1; i >= 0 && filled < n; i-- {
		want := month - filled
		switch m := monthIndex(seq[i].date); {
		case m < want:
			return nil, false
		case m == want:
			out[n-1-filled] = seq[i].px.Ticks()
			filled++
		}
	}
	return out, filled == n
}

func (h totalReturnHistory) windowReturn(symbol string, month int, w returnWindow) (int64, bool, error) {
	closes, ok := h.monthEndCloses(symbol, month, w.months+1)
	if !ok {
		return 0, false, nil
	}
	first, last := closes[0], closes[w.months-w.skip]
	ret, err := fixed.MulDivTrunc(last-first, fixed.Scale, first)
	return ret, err == nil, err
}

func (h totalReturnHistory) dailyVol(symbol string, month, sessions int) (int64, bool, error) {
	seq := h.series[symbol]
	end := len(seq)
	for end > 0 && monthIndex(seq[end-1].date) > month {
		end--
	}
	if end < sessions+1 || monthIndex(seq[end-1].date) != month {
		return 0, false, nil
	}
	vol, err := sampleStdOfReturns(seq[end-sessions-1 : end])
	return vol, err == nil, err
}

func sampleStdOfReturns(closes []datedClose) (int64, error) {
	var sum, sumSquares int64
	for i := 1; i < len(closes); i++ {
		prev, cur := closes[i-1].px.Ticks(), closes[i].px.Ticks()
		ret, err := fixed.MulDivTrunc(cur-prev, fixed.Scale, prev)
		if err != nil {
			return 0, err
		}
		square, err := fixed.CheckedMul(ret, ret)
		if err != nil {
			return 0, err
		}
		if sumSquares, err = fixed.CheckedAdd(sumSquares, square); err != nil {
			return 0, err
		}
		if sum, err = fixed.CheckedAdd(sum, ret); err != nil {
			return 0, err
		}
	}
	n := int64(len(closes) - 1)
	meanSquares, err := fixed.MulDivCeil(sum, sum, n)
	if err != nil {
		return 0, err
	}
	return int64(isqrtUint64(uint64((sumSquares - meanSquares) / (n - 1)))), nil
}

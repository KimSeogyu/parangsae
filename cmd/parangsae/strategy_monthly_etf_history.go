package main

import (
	"fmt"
	"math/big"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type datedClose struct {
	Date timeline.Date `json:"date"`
	Px   fixed.Int128  `json:"px"`
}

type totalReturnHistory struct {
	Series map[string][]datedClose `json:"series"`
}

type returnWindow struct {
	months int
	skip   int
}

func (h totalReturnHistory) add(symbol string, d timeline.Date, px fixed.Int128) {
	seq := h.Series[symbol]
	if n := len(seq); n > 0 && !d.After(seq[n-1].Date) {
		return
	}
	h.Series[symbol] = append(seq, datedClose{Date: d, Px: px})
}

func (h totalReturnHistory) dropBefore(first timeline.Date) {
	for symbol, seq := range h.Series {
		n := 0
		for n < len(seq) && seq[n].Date.Before(first) {
			n++
		}
		h.Series[symbol] = slices.Delete(seq, 0, n)
	}
}

func (h totalReturnHistory) lastClose(symbol string) (fixed.Int128, bool) {
	seq := h.Series[symbol]
	if len(seq) == 0 {
		return fixed.Int128{}, false
	}
	return seq[len(seq)-1].Px, true
}

func (h totalReturnHistory) rescale(symbol string, num, den int64) error {
	num128 := fixed.Int128FromRaw(num)
	den128 := fixed.Int128FromRaw(den)
	seq := h.Series[symbol]
	for i := range seq {
		px, err := seq[i].Px.MulDivTrunc(num128, den128)
		if err != nil {
			return err
		}
		if px.Sign() <= 0 {
			return fmt.Errorf("%w: %s close on %s vanishes under adjustment %d/%d", errETFHistoryInvalid, symbol, seq[i].Date.ISO(), num, den)
		}
		seq[i].Px = px
	}
	return nil
}

func (h totalReturnHistory) applyDistribution(symbol string, perShare fixed.Int128) error {
	last, ok := h.lastClose(symbol)
	if !ok {
		return nil
	}
	if perShare.Cmp(last) >= 0 {
		return fmt.Errorf("%w: %s distribution %s is not below its prior close %s", errETFHistoryInvalid, symbol, perShare.String(), last.String())
	}
	num, err := last.Sub(perShare)
	if err != nil {
		return err
	}
	seq := h.Series[symbol]
	for i := range seq {
		px, err := seq[i].Px.MulDivTrunc(num, last)
		if err != nil {
			return err
		}
		if px.Sign() <= 0 {
			return fmt.Errorf("%w: %s close on %s vanishes under distribution", errETFHistoryInvalid, symbol, seq[i].Date.ISO())
		}
		seq[i].Px = px
	}
	return nil
}

func (h totalReturnHistory) monthEndCloses(symbol string, month, n int) ([]fixed.Int128, bool) {
	out := make([]fixed.Int128, n)
	filled := 0
	seq := h.Series[symbol]
	for i := len(seq) - 1; i >= 0 && filled < n; i-- {
		want := month - filled
		switch m := monthIndex(seq[i].Date); {
		case m < want:
			return nil, false
		case m == want:
			out[n-1-filled] = seq[i].Px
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
	diff, err := last.Sub(first)
	if err != nil {
		return 0, false, err
	}
	ret128, err := diff.MulDivTrunc(fixed.ScaleInt128, first)
	if err != nil {
		return 0, false, err
	}
	ret, err := ret128.RawToInt64()
	return ret, err == nil, err
}

func (h totalReturnHistory) dailyVol(symbol string, month, sessions int) (int64, bool, error) {
	seq := h.Series[symbol]
	end := len(seq)
	for end > 0 && monthIndex(seq[end-1].Date) > month {
		end--
	}
	if end < sessions+1 || monthIndex(seq[end-1].Date) != month {
		return 0, false, nil
	}
	vol, err := sampleStdOfReturns(seq[end-sessions-1 : end])
	return vol, err == nil, err
}

func sampleStdOfReturns(closes []datedClose) (int64, error) {
	var sum, sumSquares, sq, prod big.Int
	for i := 1; i < len(closes); i++ {
		diff, err := closes[i].Px.Sub(closes[i-1].Px)
		if err != nil {
			return 0, err
		}
		ret128, err := diff.MulDivTrunc(fixed.ScaleInt128, closes[i-1].Px)
		if err != nil {
			return 0, err
		}
		ret, err := ret128.RawToInt64()
		if err != nil {
			return 0, err
		}
		r := big.NewInt(ret)
		sq.Mul(r, r)
		sumSquares.Add(&sumSquares, &sq)
		sum.Add(&sum, r)
	}
	n := int64(len(closes) - 1)
	nBig := big.NewInt(n)
	prod.Mul(&sum, &sum)
	prod.Add(&prod, big.NewInt(n-1))
	prod.Quo(&prod, nBig)
	sumSquares.Sub(&sumSquares, &prod)
	if sumSquares.Sign() <= 0 {
		return 0, nil
	}
	sumSquares.Quo(&sumSquares, big.NewInt(n-1))
	var root big.Int
	root.Sqrt(&sumSquares)
	return root.Int64(), nil
}

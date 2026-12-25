package eval

import (
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

const float64Eps = 0x1p-52

var (
	ErrInsufficientData = errors.New("eval: insufficient observations")
	ErrInvalidInput     = errors.New("eval: non-finite or out-of-range value")
	ErrLengthMismatch   = errors.New("eval: slice length mismatch")
)

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func allFinite(x []float64) bool {
	for _, v := range x {
		if !isFinite(v) {
			return false
		}
	}
	return true
}

func dispersionTol(x []float64) float64 {
	scale := 1.0
	for _, v := range x {
		a := math.Abs(v)
		if a > scale {
			scale = a
		}
	}
	tol := 64.0 * float64Eps * scale
	if !isFinite(tol) {
		return math.MaxFloat64
	}
	if tol < 1e-12 {
		return 1e-12
	}
	return tol
}

func maxAbsDev(x []float64, m float64) (float64, bool) {
	maxDev := 0.0
	for _, v := range x {
		d := math.Abs(v - m)
		if !isFinite(d) {
			return 0, false
		}
		if d > maxDev {
			maxDev = d
		}
	}
	return maxDev, maxDev > 0
}

func Mean(x []float64) float64 {
	n := len(x)
	if n == 0 || !allFinite(x) {
		return 0
	}
	fn := float64(n)
	s := 0.0
	for _, v := range x {
		s += v
	}
	m0 := s / fn
	if !isFinite(m0) {
		m0 = 0
		for _, v := range x {
			m0 += v / fn
		}
	}
	corr := 0.0
	for _, v := range x {
		corr += v - m0
	}
	c := corr / fn
	if !isFinite(c) {
		c = 0
	}
	m := m0 + c
	if !isFinite(m) {
		return 0
	}
	return m
}

func SampleStd(x []float64) float64 {
	n := len(x)
	if n < 2 || !allFinite(x) {
		return 0
	}
	m := Mean(x)
	maxDev, ok := maxAbsDev(x, m)
	if !ok {
		return 0
	}
	ss := 0.0
	for _, v := range x {
		u := (v - m) / maxDev
		ss += u * u
	}
	sd := maxDev * math.Sqrt(ss/float64(n-1))
	if !isFinite(sd) || sd <= dispersionTol(x) {
		return 0
	}
	return sd
}

func AnnualizedSharpe(returns []float64, periodsPerYear float64) float64 {
	if len(returns) < 2 || !isFinite(periodsPerYear) || periodsPerYear <= 0 || !allFinite(returns) {
		return 0
	}
	sd := SampleStd(returns)
	if sd <= dispersionTol(returns) {
		return 0
	}
	sr := (Mean(returns) / sd) * math.Sqrt(periodsPerYear)
	if !isFinite(sr) {
		return 0
	}
	return sr
}

func HHI(weights []float64) float64 {
	if !allFinite(weights) {
		return 0
	}
	maxPos := 0.0
	for _, w := range weights {
		if w > maxPos {
			maxPos = w
		}
	}
	if maxPos <= 0 {
		return 0
	}
	sumU := 0.0
	sumU2 := 0.0
	for _, w := range weights {
		if w > 0 {
			u := w / maxPos
			sumU += u
			sumU2 += u * u
		}
	}
	if !isFinite(sumU) || !isFinite(sumU2) || sumU <= 0 {
		return 0
	}
	h := sumU2 / (sumU * sumU)
	if !isFinite(h) {
		return 0
	}
	return h
}

func SkewKurt(x []float64) (float64, float64) {
	n := len(x)
	if n < 4 || !allFinite(x) {
		return 0, 3.0
	}
	m := Mean(x)
	maxDev, ok := maxAbsDev(x, m)
	if !ok {
		return 0, 3.0
	}
	var m2, m3, m4 float64
	for _, v := range x {
		u := (v - m) / maxDev
		u2 := u * u
		m2 += u2
		m3 += u2 * u
		m4 += u2 * u2
	}
	fn := float64(n)
	m2 /= fn
	m3 /= fn
	m4 /= fn
	popStd := maxDev * math.Sqrt(m2)
	if !isFinite(m2) || !isFinite(m3) || !isFinite(m4) || m2 <= 0 || !isFinite(popStd) || popStd <= dispersionTol(x) {
		return 0, 3.0
	}
	skew := m3 / (m2 * math.Sqrt(m2))
	kurt := m4 / (m2 * m2)
	if !isFinite(skew) || !isFinite(kurt) {
		return 0, 3.0
	}
	return skew, kurt
}

type AppendixStats struct {
	TotalTrades   int     `json:"total_trades"`
	WinningTrades int     `json:"winning_trades"`
	WinRate       float64 `json:"win_rate"`
	AnnualSharpe  float64 `json:"annual_sharpe"`
	MaxDrawdown   float64 `json:"max_drawdown"`
	DSR           float64 `json:"dsr"`
	PnLHHI        float64 `json:"pnl_hhi"`
	RejectedCount int     `json:"rejected_count"`
}

func FormatStatFloat(v float64) (string, error) {
	if !isFinite(v) {
		return "", ErrInvalidInput
	}
	s := strconv.FormatFloat(v, 'f', 6, 64)
	if strings.ContainsRune(s, '.') {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	if s == "-0" || s == "" {
		return "0", nil
	}
	return s, nil
}

func int128RawFloat64(v fixed.Int128) float64 {
	if v.IsZero() {
		return 0
	}
	if raw, err := v.RawToInt64(); err == nil {
		return float64(raw)
	}
	f, _ := new(big.Float).SetInt(v.BigInt()).Float64()
	return f
}

func ratioReturn(prev, cur fixed.Int128) (float64, error) {
	diff, err := cur.Sub(prev)
	if err != nil {
		return 0, err
	}
	den := int128RawFloat64(prev)
	if !isFinite(den) || den <= 0 {
		return 0, ErrInvalidInput
	}
	r := int128RawFloat64(diff) / den
	if !isFinite(r) {
		return 0, ErrInvalidInput
	}
	return r, nil
}

func rfRatioReturn(prev, cur fixed.Int128) (float64, error) {
	if prev.IsZero() && cur.IsZero() {
		return 0, nil
	}
	if prev.Sign() <= 0 || cur.Sign() <= 0 {
		return 0, ErrInvalidInput
	}
	return ratioReturn(prev, cur)
}

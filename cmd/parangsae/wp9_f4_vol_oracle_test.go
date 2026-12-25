package main

import (
	"math"
	"math/big"
	"math/rand/v2"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func isqrtBig(n *big.Int) int64 {
	if n == nil || n.Sign() <= 0 {
		return 0
	}
	var r big.Int
	r.Sqrt(n)
	if !r.IsInt64() {
		return math.MaxInt64
	}
	return r.Int64()
}

func wp9OracleRealizedVolBps(seq []fixed.Int128, window int) (int64, bool) {
	if window < 2 || len(seq) < window+1 {
		return 0, false
	}
	start := len(seq) - window - 1
	sumSq := new(big.Int)
	var sq, rb big.Int
	count := int64(0)
	for i := start + 1; i < len(seq); i++ {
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

func wp9OracleInverseVolWeightsBps(vols map[string]int64, syms []string) map[string]int64 {
	type invEntry struct {
		sym string
		w   *big.Int
	}
	var items []invEntry
	total := new(big.Int)
	scale := big.NewInt(inverseVolScale)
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
	out := make(map[string]int64, len(items))
	if total.Sign() <= 0 {
		return out
	}
	var num, q big.Int
	var allocated int64
	for _, it := range items {
		num.Mul(it.w, big.NewInt(fixed.BpsDenom))
		q.Quo(&num, total)
		w := q.Int64()
		if w > 0 && allocated+w <= fixed.BpsDenom {
			out[it.sym] = w
			allocated += w
		}
	}
	return out
}

func wp9TicksFromPair(sel, mag byte) int64 {
	switch sel % 16 {
	case 13:
		return 0
	case 14:
		return 1
	case 15:
		return math.MaxInt64 - int64(mag)
	}
	ticks := int64(mag) + 1
	for range sel % 13 {
		ticks *= 10
	}
	return ticks
}

func wp9PricesFromBytes(raw []byte) []fixed.Int128 {
	out := make([]fixed.Int128, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		v := wp9TicksFromPair(raw[i], raw[i+1])
		if v <= 0 {
			continue
		}
		out = append(out, fixed.Int128FromRaw(v))
	}
	return out
}

func wp9VolsFromBytes(raw []byte) (map[string]int64, []string) {
	special := []int64{0, -1, 1, 2, 999_999_999, inverseVolScale, inverseVolScale + 1, maxAbsReturnBps, math.MaxInt64, math.MinInt64}
	names := []string{"A", "B", "C", "D", "E", "F"}
	vols := make(map[string]int64)
	var syms []string
	for i := 0; i+2 < len(raw); i += 3 {
		sym := names[int(raw[i])%len(names)]
		var v int64
		if raw[i+1]%4 == 0 {
			v = special[int(raw[i+2])%len(special)]
		} else {
			v = int64(raw[i+1])*int64(raw[i+2])*int64(1+int(raw[i])%7) - 50
		}
		vols[sym] = v
		syms = append(syms, sym)
	}
	return vols, syms
}

func wp9CheckVolAgainstOracle(t *testing.T, prices []fixed.Int128, window int) {
	t.Helper()
	h := newBarHistory(len(prices))
	for _, p := range prices {
		h.symbol("X").push(p, h.MaxKeep)
	}
	got, gotOK := h.realizedVolBps("X", window)
	want, wantOK := wp9OracleRealizedVolBps(prices, window)
	if got != want || gotOK != wantOK {
		t.Fatalf("realizedVolBps(window=%d, n=%d) = (%d,%v), math/big oracle = (%d,%v)", window, len(prices), got, gotOK, want, wantOK)
	}
}

func wp9CheckWeightsAgainstOracle(t *testing.T, vols map[string]int64, syms []string) {
	t.Helper()
	got := inverseVolWeightsBps(vols, syms)
	want := wp9OracleInverseVolWeightsBps(vols, syms)
	if len(got) != len(want) {
		t.Fatalf("inverseVolWeightsBps(%v,%v) = %v, math/big oracle = %v", vols, syms, got, want)
	}
	for sym, w := range want {
		if g, ok := got[sym]; !ok || g != w {
			t.Fatalf("inverseVolWeightsBps(%v,%v) = %v, math/big oracle = %v", vols, syms, got, want)
		}
	}
}

func FuzzWP9RealizedVolMatchesBigOracle(f *testing.F) {
	f.Add([]byte{3, 50, 3, 52, 3, 49, 3, 60, 3, 41, 3, 55}, uint16(3))
	f.Add([]byte{14, 0, 12, 255, 13, 0, 14, 0, 15, 0, 14, 0, 12, 9}, uint16(4))
	f.Add([]byte{4, 7, 4, 8, 4, 7, 4, 8, 4, 7, 4, 8, 4, 7, 4, 8, 4, 7, 4, 8, 4, 7, 4, 8}, uint16(20))
	f.Fuzz(func(t *testing.T, raw []byte, win uint16) {
		wp9CheckVolAgainstOracle(t, wp9PricesFromBytes(raw), 2+int(win%511))
	})
}

func FuzzWP9InverseVolWeightsMatchBigOracle(f *testing.F) {
	f.Add([]byte{0, 1, 200, 1, 1, 100, 2, 3, 50})
	f.Add([]byte{0, 0, 2, 1, 0, 8, 2, 0, 6, 3, 0, 4, 0, 0, 2})
	f.Fuzz(func(t *testing.T, raw []byte) {
		vols, syms := wp9VolsFromBytes(raw)
		wp9CheckWeightsAgainstOracle(t, vols, syms)
	})
}

func TestWP9IntegerVolAndWeightsMatchBigOracleOnRandomInputs(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(20261222, 9))
	for range 3000 {
		raw := make([]byte, 2*(2+rng.IntN(300)))
		for i := range raw {
			raw[i] = byte(rng.UintN(256))
		}
		wp9CheckVolAgainstOracle(t, wp9PricesFromBytes(raw), 2+rng.IntN(511))
		wp9CheckVolAgainstOracle(t, wp9PricesFromBytes(raw), 2+rng.IntN(len(raw)/2))
		vols, syms := wp9VolsFromBytes(raw[:3*min(len(raw)/3, 12)])
		wp9CheckWeightsAgainstOracle(t, vols, syms)
	}
}

func TestWP9IntegerSqrtIsExactFloor(t *testing.T) {
	t.Parallel()
	for _, n := range []uint64{0, 1, 2, 3, 4, 15, 16, 17, 143, 144, 145, 999_999_999_999, 1_000_000_000_000, 1<<62 - 1, 1 << 62, math.MaxUint64} {
		r := isqrtUint64(n)
		lo := new(big.Int).Mul(new(big.Int).SetUint64(r), new(big.Int).SetUint64(r))
		hi := new(big.Int).Add(new(big.Int).SetUint64(r), big.NewInt(1))
		hi.Mul(hi, hi)
		nb := new(big.Int).SetUint64(n)
		if lo.Cmp(nb) > 0 || hi.Cmp(nb) <= 0 {
			t.Fatalf("isqrtUint64(%d) = %d is not the exact floor square root", n, r)
		}
	}
}

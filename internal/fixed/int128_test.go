package fixed

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"testing"
)

func bigInt128Limits() (*big.Int, *big.Int) {
	maxVal := new(big.Int).Lsh(big.NewInt(1), 127)
	maxVal.Sub(maxVal, big.NewInt(1))
	minVal := new(big.Int).Lsh(big.NewInt(1), 127)
	minVal.Neg(minVal)
	return minVal, maxVal
}

func bigRatDiv128(a, b, d *big.Int, mode RoundMode) (*big.Int, bool) {
	num := new(big.Int).Mul(a, b)
	den := new(big.Int).Set(d)
	if den.Sign() < 0 {
		num.Neg(num)
		den.Neg(den)
	}
	q := new(big.Int)
	r := new(big.Int)
	q.QuoRem(num, den, r)
	if mode == RoundFloor && r.Sign() < 0 {
		q.Sub(q, big.NewInt(1))
	}
	if mode == RoundCeil && r.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	minVal, maxVal := bigInt128Limits()
	if q.Cmp(minVal) < 0 || q.Cmp(maxVal) > 0 {
		return nil, false
	}
	return q, true
}

func TestInt128BasicConstructorsAndConversions(t *testing.T) {
	if BpsZero.Int64() != 0 || BpsFull.Int64() != BpsDenom {
		t.Fatalf("unexpected BpsZero/BpsFull: %v / %v", BpsZero, BpsFull)
	}
	if MustBps(0).Int64() != 0 || MustBps(BpsDenom).Int64() != BpsDenom {
		t.Fatalf("unexpected MustBps bounds")
	}
	for _, bad := range []int64{-1, BpsDenom + 1} {
		func(v int64) {
			defer func() {
				if recover() == nil {
					t.Fatalf("MustBps(%d) did not panic", v)
				}
			}()
			_ = MustBps(v)
		}(bad)
	}

	sb := NewSignedBps(-12500)
	if sb.Int64() != -12500 {
		t.Fatalf("SignedBps got %d want -12500", sb.Int64())
	}
	rawSB, err := json.Marshal(sb)
	if err != nil || string(rawSB) != "-12500" {
		t.Fatalf("SignedBps MarshalJSON got (%s, %v)", rawSB, err)
	}
	var decSB SignedBps
	if err := json.Unmarshal(rawSB, &decSB); err != nil || decSB.Int64() != -12500 {
		t.Fatalf("SignedBps UnmarshalJSON got (%v, %v)", decSB, err)
	}
	if err := decSB.UnmarshalJSON([]byte(" null ")); err != nil || decSB.Int64() != -12500 {
		t.Fatalf("SignedBps null UnmarshalJSON failed: %v %v", decSB, err)
	}
	if err := decSB.UnmarshalJSON([]byte(`"bad"`)); err == nil {
		t.Fatalf("SignedBps invalid JSON should fail")
	}

	v, err := Int128FromInt(42)
	if err != nil {
		t.Fatal(err)
	}
	if w, err := v.WholeInt64(); err != nil || w != 42 {
		t.Fatalf("WholeInt64 got (%d, %v) want 42", w, err)
	}
	if z, err := Int128FromInt(0); err != nil || !z.IsZero() {
		t.Fatalf("Int128FromInt(0) got (%v, %v)", z, err)
	}
	minI, err := Int128FromInt(math.MinInt64)
	if err != nil {
		t.Fatal(err)
	}
	if w, err := minI.WholeInt64(); err != nil || w != math.MinInt64 {
		t.Fatalf("WholeInt64(MinInt64) got (%d, %v)", w, err)
	}

	min128 := Int128{hi: math.MinInt64, lo: 0}
	if _, err := min128.WholeInt64(); !errors.Is(err, ErrOverflow) {
		t.Fatalf("MinInt128 WholeInt64 expected ErrOverflow, got %v", err)
	}
	overWhole := Int128{hi: 1, lo: 0}
	for _, x := range []Int128{
		min128,
		{hi: math.MaxInt64, lo: math.MaxUint64},
	} {
		if _, err := x.RawToInt64(); !errors.Is(err, ErrOverflow) {
			t.Fatalf("RawToInt64 overflow expected for %v, got %v", x, err)
		}
	}
	_ = overWhole

	for _, raw := range []int64{0, 1, -1, math.MaxInt64, math.MinInt64} {
		r := Int128FromRaw(raw)
		got, err := r.RawToInt64()
		if err != nil || got != raw {
			t.Fatalf("RawToInt64(%d) got (%d, %v)", raw, got, err)
		}
	}

	bMax := Int128{hi: math.MaxInt64, lo: math.MaxUint64}
	if Int128FromBytes16(bMax.Bytes16()) != bMax {
		t.Fatalf("Bytes16 roundtrip failed for MaxInt128")
	}
	if Int128FromBytes16(min128.Bytes16()) != min128 {
		t.Fatalf("Bytes16 roundtrip failed for MinInt128")
	}
	bNegOne := Int128FromRaw(-1)
	if Int128FromBytes16(bNegOne.Bytes16()) != bNegOne {
		t.Fatalf("Bytes16 roundtrip failed for -1")
	}
}

func TestInt128ArithmeticAndComparisons(t *testing.T) {
	min128 := Int128{hi: math.MinInt64, lo: 0}
	max128 := Int128{hi: math.MaxInt64, lo: math.MaxUint64}
	zero := Int128{}
	one := Int128FromRaw(1)
	negOne := Int128FromRaw(-1)

	if min128.Sign() != -1 || zero.Sign() != 0 || one.Sign() != 1 || max128.Sign() != 1 {
		t.Fatalf("Sign mismatch")
	}
	if min128.Cmp(max128) != -1 || max128.Cmp(min128) != 1 || one.Cmp(one) != 0 {
		t.Fatalf("Cmp mismatch")
	}
	if Int128FromRaw(-2).Cmp(negOne) != -1 || negOne.Cmp(Int128FromRaw(-2)) != 1 {
		t.Fatalf("negative Cmp mismatch")
	}

	if _, err := min128.Neg(); !errors.Is(err, ErrOverflow) {
		t.Fatalf("MinInt128.Neg() expected ErrOverflow, got %v", err)
	}
	if _, err := min128.Abs(); !errors.Is(err, ErrOverflow) {
		t.Fatalf("MinInt128.Abs() expected ErrOverflow, got %v", err)
	}
	if absNeg, err := negOne.Abs(); err != nil || absNeg != one {
		t.Fatalf("(-1).Abs() got (%v, %v)", absNeg, err)
	}
	if absPos, err := one.Abs(); err != nil || absPos != one {
		t.Fatalf("(1).Abs() got (%v, %v)", absPos, err)
	}

	if _, err := max128.Add(one); !errors.Is(err, ErrOverflow) {
		t.Fatalf("MaxInt128 + 1 expected ErrOverflow, got %v", err)
	}
	if _, err := min128.Add(negOne); !errors.Is(err, ErrOverflow) {
		t.Fatalf("MinInt128 + (-1) expected ErrOverflow, got %v", err)
	}
	if sum, err := max128.Add(min128); err != nil || sum != negOne {
		t.Fatalf("Max + Min got (%v, %v) want -1", sum, err)
	}
	if _, err := min128.Sub(one); !errors.Is(err, ErrOverflow) {
		t.Fatalf("MinInt128 - 1 expected ErrOverflow, got %v", err)
	}
	if _, err := zero.Sub(min128); !errors.Is(err, ErrOverflow) {
		t.Fatalf("0 - MinInt128 expected ErrOverflow, got %v", err)
	}
	if diff, err := negOne.Sub(max128); err != nil || diff != min128 {
		t.Fatalf("-1 - MaxInt128 got (%v, %v) want MinInt128", diff, err)
	}
}

func TestInt128MulDivMatchesBigRatOracle(t *testing.T) {
	min128 := Int128{hi: math.MinInt64, lo: 0}
	max128 := Int128{hi: math.MaxInt64, lo: math.MaxUint64}
	big64, _ := Int128FromInt(1_000_000_000_000)
	negBig64, _ := big64.Neg()
	huge128 := Int128{hi: 1 << 40, lo: 123456789}
	negHuge128, _ := huge128.Neg()

	vals := []Int128{
		{}, Int128FromRaw(1), Int128FromRaw(-1), Int128FromRaw(7), Int128FromRaw(-7),
		ScaleInt128, Int128FromRaw(-ScaleInt128Val),
		big64, negBig64, huge128, negHuge128, max128, min128,
	}
	denoms := []Int128{
		Int128FromRaw(1), Int128FromRaw(-1), Int128FromRaw(3), Int128FromRaw(-3),
		Int128FromRaw(BpsDenom), ScaleInt128, Int128FromRaw(-ScaleInt128Val),
		{hi: 1, lo: 7}, {hi: -2, lo: 99}, max128, min128,
	}

	if _, err := ScaleInt128.MulDivTrunc(ScaleInt128, Int128{}); !errors.Is(err, ErrDivByZero) {
		t.Fatalf("expected ErrDivByZero, got %v", err)
	}

	for _, a := range vals {
		for _, b := range vals {
			for _, d := range denoms {
				ab := a.BigInt()
				bb := b.BigInt()
				db := d.BigInt()

				gotT, errT := a.MulDivTrunc(b, d)
				wantT, okT := bigRatDiv128(ab, bb, db, RoundTrunc)
				if okT {
					if errT != nil || gotT.BigInt().Cmp(wantT) != 0 {
						t.Fatalf("Trunc(%v,%v,%v) got (%v,%v) want %v", a, b, d, gotT.BigInt(), errT, wantT)
					}
				} else if !errors.Is(errT, ErrOverflow) {
					t.Fatalf("Trunc(%v,%v,%v) expected ErrOverflow, got (%v,%v)", a, b, d, gotT, errT)
				}

				gotF, errF := a.MulDivFloor(b, d)
				wantF, okF := bigRatDiv128(ab, bb, db, RoundFloor)
				if okF {
					if errF != nil || gotF.BigInt().Cmp(wantF) != 0 {
						t.Fatalf("Floor(%v,%v,%v) got (%v,%v) want %v", a, b, d, gotF.BigInt(), errF, wantF)
					}
				} else if !errors.Is(errF, ErrOverflow) {
					t.Fatalf("Floor(%v,%v,%v) expected ErrOverflow, got (%v,%v)", a, b, d, gotF, errF)
				}

				gotC, errC := a.MulDivCeil(b, d)
				wantC, okC := bigRatDiv128(ab, bb, db, RoundCeil)
				if okC {
					if errC != nil || gotC.BigInt().Cmp(wantC) != 0 {
						t.Fatalf("Ceil(%v,%v,%v) got (%v,%v) want %v", a, b, d, gotC.BigInt(), errC, wantC)
					}
				} else if !errors.Is(errC, ErrOverflow) {
					t.Fatalf("Ceil(%v,%v,%v) expected ErrOverflow, got (%v,%v)", a, b, d, gotC, errC)
				}
			}
		}
	}
}

func TestInt128FeeScaleAndSlippage(t *testing.T) {
	px := Int128FromRaw(100)
	if _, err := px.FeeCeil(Bps{ticks: -1}); !errors.Is(err, ErrNegative) {
		t.Fatalf("FeeCeil(-1) expected ErrNegative, got %v", err)
	}
	if _, err := px.FeeCeil(Bps{ticks: BpsDenom + 1}); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("FeeCeil(>10000) expected ErrInvalidBps, got %v", err)
	}
	if fee, err := px.FeeCeil(MustBps(35)); err != nil || fee != Int128FromRaw(1) {
		t.Fatalf("FeeCeil(100 raw, 35bps) got (%v, %v) want 1 raw", fee, err)
	}
	if _, err := px.ScaleBpsFloor(Bps{ticks: -1}); !errors.Is(err, ErrNegative) {
		t.Fatalf("ScaleBpsFloor(-1) expected ErrNegative, got %v", err)
	}
	if _, err := px.ScaleBpsFloor(Bps{ticks: BpsDenom + 1}); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("ScaleBpsFloor(>10000) expected ErrInvalidBps, got %v", err)
	}
	if sc, err := px.ScaleBpsFloor(MustBps(35)); err != nil || !sc.IsZero() {
		t.Fatalf("ScaleBpsFloor(100 raw, 35bps) got (%v, %v) want 0", sc, err)
	}
	if scNeg, err := Int128FromRaw(-100).ScaleBpsFloor(MustBps(35)); err != nil || scNeg != Int128FromRaw(-1) {
		t.Fatalf("ScaleBpsFloor(-100 raw, 35bps) got (%v, %v) want -1", scNeg, err)
	}

	if _, err := Int128FromRaw(-1).ApplySlippage(MustBps(10), true); !errors.Is(err, ErrNegative) {
		t.Fatalf("ApplySlippage negative px expected ErrNegative, got %v", err)
	}
	if _, err := px.ApplySlippage(Bps{ticks: -1}, true); !errors.Is(err, ErrNegative) {
		t.Fatalf("ApplySlippage negative bps expected ErrNegative, got %v", err)
	}
	if _, err := px.ApplySlippage(BpsFull, true); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("ApplySlippage BpsFull expected ErrInvalidBps, got %v", err)
	}
	if zeroOut, err := (Int128{}).ApplySlippage(MustBps(10), false); err != nil || !zeroOut.IsZero() {
		t.Fatalf("ApplySlippage(0) got (%v, %v)", zeroOut, err)
	}
	buyOut, err := Int128FromRaw(10000).ApplySlippage(MustBps(15), true)
	if err != nil || buyOut != Int128FromRaw(10015) {
		t.Fatalf("ApplySlippage buy got (%v, %v)", buyOut, err)
	}
	sellClamp, err := Int128FromRaw(1).ApplySlippage(MustBps(10), false)
	if err != nil || sellClamp != Int128FromRaw(1) {
		t.Fatalf("ApplySlippage sell 1-ULP clamp got (%v, %v)", sellClamp, err)
	}
	sellOut, err := Int128FromRaw(10000).ApplySlippage(MustBps(15), false)
	if err != nil || sellOut != Int128FromRaw(9985) {
		t.Fatalf("ApplySlippage sell got (%v, %v)", sellOut, err)
	}
}

func TestParseFormatAndJSONInt128(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"0", "0"},
		{"-0.0", "0"},
		{" 1,234,567.8900 ", "1234567.89"},
		{"-0.000000000001", "-0.000000000001"},
		{".5", "0.5"},
		{"-.5", "-0.5"},
		{"170141183460469231731687303.715884105727", "170141183460469231731687303.715884105727"},
		{"-170141183460469231731687303.715884105728", "-170141183460469231731687303.715884105728"},
	}
	for _, tc := range cases {
		got, err := ParseInt128(tc.in)
		if err != nil {
			t.Fatalf("ParseInt128(%q) failed: %v", tc.in, err)
		}
		if got.String() != tc.want || FormatInt128(got) != tc.want {
			t.Fatalf("ParseInt128(%q).String() got %q want %q", tc.in, got.String(), tc.want)
		}
		b, err := json.Marshal(got)
		if err != nil || string(b) != `"`+tc.want+`"` {
			t.Fatalf("MarshalJSON(%q) got (%s, %v)", tc.want, b, err)
		}
		var dec Int128
		if err := json.Unmarshal(b, &dec); err != nil || dec != got {
			t.Fatalf("UnmarshalJSON(%s) got (%v, %v)", b, dec, err)
		}
	}

	sample, _ := ParseInt128("42.125")
	keep := sample
	if err := keep.UnmarshalJSON([]byte(" null ")); err != nil || keep != sample {
		t.Fatalf("Int128 null UnmarshalJSON should be no-op")
	}
	if err := keep.UnmarshalJSON([]byte("123")); err == nil {
		t.Fatalf("Int128 unquoted JSON number must fail")
	}

	for _, bad := range []string{"", " ", "-", "+1", "1e5", "1E-2", ".", "1..2", "1,23.4", "1.2,3", "1.234567890123a"} {
		if _, err := ParseInt128(bad); !errors.Is(err, ErrInvalidText) {
			t.Fatalf("ParseInt128(%q) expected ErrInvalidText, got %v", bad, err)
		}
	}
	if _, err := ParseInt128("0.0000000000001"); !errors.Is(err, ErrPrecisionLoss) {
		t.Fatalf("expected ErrPrecisionLoss, got %v", err)
	}
	for _, over := range []string{
		"170141183460469231731687303.715884105728",
		"-170141183460469231731687303.715884105729",
		"999999999999999999999999999999999999999",
	} {
		if _, err := ParseInt128(over); !errors.Is(err, ErrOverflow) {
			t.Fatalf("ParseInt128(%q) expected ErrOverflow, got %v", over, err)
		}
	}
}

func TestParseQuantize(t *testing.T) {
	if _, err := ParseQuantize("1", Int128FromRaw(-1), RoundTrunc); !errors.Is(err, ErrNegative) {
		t.Fatalf("negative step expected ErrNegative, got %v", err)
	}
	if _, err := ParseQuantize("1", Int128{}, RoundMode(9)); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("invalid RoundMode expected ErrInvalidText, got %v", err)
	}

	one, _ := Int128FromInt(1)
	cases := []struct {
		raw  string
		step Int128
		mode RoundMode
		want string
	}{
		{"+1e-8", Int128{}, RoundTrunc, "0.00000001"},
		{"1.5e+2", Int128{}, RoundTrunc, "150"},
		{"0.00e1000", Int128{}, RoundTrunc, "0"},
		{"1e-13", Int128{}, RoundTrunc, "0"},
		{"1e-13", Int128{}, RoundFloor, "0"},
		{"1e-13", Int128{}, RoundCeil, "0.000000000001"},
		{"-1e-13", Int128{}, RoundTrunc, "0"},
		{"-1e-13", Int128{}, RoundFloor, "-0.000000000001"},
		{"-1e-13", Int128{}, RoundCeil, "0"},
		{"-1.25", one, RoundTrunc, "-1"},
		{"-1.25", one, RoundFloor, "-2"},
		{"-1.25", one, RoundCeil, "-1"},
		{"1.25", one, RoundCeil, "2"},
		{"1,234.50", one, RoundFloor, "1234"},
		{"1e-9999999", Int128{}, RoundCeil, "0.000000000001"},
	}
	for _, tc := range cases {
		got, err := ParseQuantize(tc.raw, tc.step, tc.mode)
		if err != nil {
			t.Fatalf("ParseQuantize(%q) failed: %v", tc.raw, err)
		}
		if got.String() != tc.want {
			t.Fatalf("ParseQuantize(%q, %v, %d) got %q want %q", tc.raw, tc.step, tc.mode, got.String(), tc.want)
		}
	}

	for _, bad := range []string{"", "+", "1e", "1e+", "1.2.3", "1,23.4", "abc"} {
		if _, err := ParseQuantize(bad, Int128{}, RoundTrunc); !errors.Is(err, ErrInvalidText) {
			t.Fatalf("ParseQuantize(%q) expected ErrInvalidText, got %v", bad, err)
		}
	}
	if _, err := ParseQuantize("1e9999999", Int128{}, RoundTrunc); !errors.Is(err, ErrOverflow) {
		t.Fatalf("ParseQuantize overflow expected ErrOverflow, got %v", err)
	}
}

package fixed

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"testing"
)

func ratFloor(a, b, d int64) (*big.Int, bool) {
	num := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	den := big.NewInt(d)
	if den.Sign() < 0 {
		num.Neg(num)
		den.Neg(den)
	}
	q := new(big.Int)
	r := new(big.Int)
	q.QuoRem(num, den, r)
	if r.Sign() < 0 {
		q.Sub(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return q, false
	}
	return q, true
}

func ratCeil(a, b, d int64) (*big.Int, bool) {
	num := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	den := big.NewInt(d)
	if den.Sign() < 0 {
		num.Neg(num)
		den.Neg(den)
	}
	q := new(big.Int)
	r := new(big.Int)
	q.QuoRem(num, den, r)
	if r.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return q, false
	}
	return q, true
}

func ratTrunc(a, b, d int64) (*big.Int, bool) {
	num := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	q := new(big.Int).Quo(num, big.NewInt(d))
	if !q.IsInt64() {
		return q, false
	}
	return q, true
}

func TestMulDivMatchesBigRatOracle(t *testing.T) {
	vals := []int64{
		0, 1, -1, 2, -2, 7, -7, 9999, -9999,
		Scale, -Scale, Scale + 1, -Scale - 1,
		1_000_000 * Scale, -1_000_000 * Scale,
		math.MaxInt64, math.MinInt64, math.MaxInt64 - 1, math.MinInt64 + 1,
	}
	denoms := []int64{1, -1, 3, -3, BpsDenom, Scale, -Scale, math.MaxInt64}
	for _, a := range vals {
		for _, b := range vals {
			for _, d := range denoms {
				gotT, errT := MulDivTrunc(a, b, d)
				wantT, okT := ratTrunc(a, b, d)
				if okT {
					if errT != nil || gotT != wantT.Int64() {
						t.Fatalf("trunc(%d,%d,%d): got (%d,%v) want (%d,nil)", a, b, d, gotT, errT, wantT.Int64())
					}
				} else if !errors.Is(errT, ErrOverflow) {
					t.Fatalf("trunc(%d,%d,%d): expected ErrOverflow, got (%d,%v)", a, b, d, gotT, errT)
				}

				gotF, errF := MulDivFloor(a, b, d)
				wantF, okF := ratFloor(a, b, d)
				if okF {
					if errF != nil || gotF != wantF.Int64() {
						t.Fatalf("floor(%d,%d,%d): got (%d,%v) want (%d,nil)", a, b, d, gotF, errF, wantF.Int64())
					}
				} else if !errors.Is(errF, ErrOverflow) {
					t.Fatalf("floor(%d,%d,%d): expected ErrOverflow, got (%d,%v)", a, b, d, gotF, errF)
				}

				gotC, errC := MulDivCeil(a, b, d)
				wantC, okC := ratCeil(a, b, d)
				if okC {
					if errC != nil || gotC != wantC.Int64() {
						t.Fatalf("ceil(%d,%d,%d): got (%d,%v) want (%d,nil)", a, b, d, gotC, errC, wantC.Int64())
					}
				} else if !errors.Is(errC, ErrOverflow) {
					t.Fatalf("ceil(%d,%d,%d): expected ErrOverflow, got (%d,%v)", a, b, d, gotC, errC)
				}
			}
		}
	}
}

func TestNotionalAndOverflowMatchesRustCore(t *testing.T) {
	p, err := PriceFromInt(50_000)
	if err != nil {
		t.Fatal(err)
	}
	q, err := QtyFromInt(200)
	if err != nil {
		t.Fatal(err)
	}
	n, err := CalcNotional(p, q)
	if err != nil {
		t.Fatal(err)
	}
	if n.Ticks() != 10_000_000*Scale {
		t.Fatalf("got %d want %d", n.Ticks(), 10_000_000*Scale)
	}
	maxP, _ := NewPrice(math.MaxInt64)
	maxQ, _ := NewQty(math.MaxInt64)
	if _, err := CalcNotional(maxP, maxQ); !errors.Is(err, ErrOverflow) {
		t.Fatalf("expected overflow, got %v", err)
	}
	fee, err := n.FeeCeil(NewBps(35))
	if err != nil {
		t.Fatal(err)
	}
	if fee.Ticks() != 35_000*Scale {
		t.Fatalf("fee got %d want %d", fee.Ticks(), 35_000*Scale)
	}
}

func TestParseAndFormatDecimal(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		fmt  string
	}{
		{"0", 0, "0"},
		{"50,000", 50_000 * Scale, "50000"},
		{"123.45", 123*Scale + 45_000_000, "123.45"},
		{"-0.00000001", -1, "-0.00000001"},
		{"0.35", 35_000_000, "0.35"},
	}
	for _, tc := range cases {
		got, err := ParseDecimal(tc.in)
		if err != nil {
			t.Fatalf("ParseDecimal(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("ParseDecimal(%q)=%d want %d", tc.in, got, tc.want)
		}
		if f := FormatDecimal(got); f != tc.fmt {
			t.Fatalf("FormatDecimal(%d)=%q want %q", got, f, tc.fmt)
		}
	}
	if _, err := ParseDecimal("1.123456789"); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("expected ErrInvalidText for >8 decimals, got %v", err)
	}
}

func FuzzMulDivMatchesBigRat(f *testing.F) {
	f.Add(int64(100_000_000), int64(250_000_000), int64(100_000_000))
	f.Add(int64(-999_999_999), int64(35), int64(10_000))
	f.Fuzz(func(t *testing.T, a, b, d int64) {
		if d == 0 {
			if _, err := MulDivFloor(a, b, 0); !errors.Is(err, ErrDivByZero) {
				t.Fatalf("expected ErrDivByZero")
			}
			return
		}
		gotF, errF := MulDivFloor(a, b, d)
		wantF, okF := ratFloor(a, b, d)
		if okF {
			if errF != nil || gotF != wantF.Int64() {
				t.Fatalf("floor mismatch (%d,%d,%d): %d vs %d", a, b, d, gotF, wantF.Int64())
			}
		} else if !errors.Is(errF, ErrOverflow) {
			t.Fatalf("floor overflow expected")
		}
		gotC, errC := MulDivCeil(a, b, d)
		wantC, okC := ratCeil(a, b, d)
		if okC {
			if errC != nil || gotC != wantC.Int64() {
				t.Fatalf("ceil mismatch (%d,%d,%d): %d vs %d", a, b, d, gotC, wantC.Int64())
			}
		} else if !errors.Is(errC, ErrOverflow) {
			t.Fatalf("ceil overflow expected")
		}
	})
}

func TestJSONRoundTripAndNegativeRejection(t *testing.T) {
	p, err := NewPrice(53_200*Scale + 12_340_000)
	if err != nil {
		t.Fatal(err)
	}
	q, err := QtyFromInt(125)
	if err != nil {
		t.Fatal(err)
	}
	n, err := CalcNotional(p, q)
	if err != nil {
		t.Fatal(err)
	}
	sample := struct {
		P  Price     `json:"p"`
		Q  Qty       `json:"q"`
		N  Notional  `json:"n"`
		SQ SignedQty `json:"sq"`
		C  Cash      `json:"c"`
		R  Ratio     `json:"r"`
		B  Bps       `json:"b"`
	}{
		P:  p,
		Q:  q,
		N:  n,
		SQ: NewSignedQty(-5 * Scale),
		C:  NewCash(-100*Scale - 50_000_000),
		R:  NewRatio(1*Scale + 25_000_000),
		B:  NewBps(35),
	}
	raw, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"p":"53200.1234","q":"125","n":"6650015.425","sq":"-5","c":"-100.5","r":"1.25","b":35}`
	if string(raw) != want {
		t.Fatalf("marshal got %s want %s", string(raw), want)
	}
	var decoded = sample
	decoded.P = Price{}
	decoded.Q = Qty{}
	decoded.N = Notional{}
	decoded.SQ = SignedQty{}
	decoded.C = Cash{}
	decoded.R = Ratio{}
	decoded.B = Bps{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != sample {
		t.Fatalf("round-trip mismatch: got %+v want %+v", decoded, sample)
	}
	var negP Price
	if err := json.Unmarshal([]byte(`"-1"`), &negP); !errors.Is(err, ErrNegative) {
		t.Fatalf("expected ErrNegative for negative Price, got %v", err)
	}
	var negQ Qty
	if err := json.Unmarshal([]byte(`"-0.1"`), &negQ); !errors.Is(err, ErrNegative) {
		t.Fatalf("expected ErrNegative for negative Qty, got %v", err)
	}
	var negN Notional
	if err := json.Unmarshal([]byte(`"-10"`), &negN); !errors.Is(err, ErrNegative) {
		t.Fatalf("expected ErrNegative for negative Notional, got %v", err)
	}
}

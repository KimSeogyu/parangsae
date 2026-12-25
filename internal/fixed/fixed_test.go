package fixed

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

func TestCheckedInt64AndNewBps(t *testing.T) {
	if v, err := CheckedAddInt64(10, -3); err != nil || v != 7 {
		t.Fatalf("CheckedAddInt64 got (%d, %v)", v, err)
	}
	if _, err := CheckedAddInt64(math.MaxInt64, 1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("CheckedAddInt64 overflow expected, got %v", err)
	}
	if _, err := CheckedAddInt64(math.MinInt64, -1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("CheckedAddInt64 underflow expected, got %v", err)
	}

	if v, err := CheckedSubInt64(10, 15); err != nil || v != -5 {
		t.Fatalf("CheckedSubInt64 got (%d, %v)", v, err)
	}
	if _, err := CheckedSubInt64(math.MinInt64, 1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("CheckedSubInt64 underflow expected, got %v", err)
	}
	if _, err := CheckedSubInt64(math.MaxInt64, -1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("CheckedSubInt64 overflow expected, got %v", err)
	}

	if v, err := CheckedMulInt64(-6, 7); err != nil || v != -42 {
		t.Fatalf("CheckedMulInt64 got (%d, %v)", v, err)
	}
	if v, err := CheckedMulInt64(0, math.MinInt64); err != nil || v != 0 {
		t.Fatalf("CheckedMulInt64(0, MinInt64) got (%d, %v)", v, err)
	}
	if _, err := CheckedMulInt64(math.MinInt64, -1); !errors.Is(err, ErrOverflow) {
		t.Fatalf("CheckedMulInt64(MinInt64, -1) overflow expected, got %v", err)
	}
	if _, err := CheckedMulInt64(math.MaxInt64, 2); !errors.Is(err, ErrOverflow) {
		t.Fatalf("CheckedMulInt64(MaxInt64, 2) overflow expected, got %v", err)
	}
	if v, err := CheckedMulInt64(math.MinInt64, 1); err != nil || v != math.MinInt64 {
		t.Fatalf("CheckedMulInt64(MinInt64, 1) got (%d, %v)", v, err)
	}

	for _, okVal := range []int64{0, 35, BpsDenom} {
		b, err := NewBps(okVal)
		if err != nil || b.Int64() != okVal {
			t.Fatalf("NewBps(%d) got (%v, %v)", okVal, b, err)
		}
	}
	for _, badVal := range []int64{-1, math.MinInt64, BpsDenom + 1, math.MaxInt64} {
		if _, err := NewBps(badVal); !errors.Is(err, ErrInvalidBps) {
			t.Fatalf("NewBps(%d) expected ErrInvalidBps, got %v", badVal, err)
		}
	}
}

func TestNotionalAndOverflowInt128(t *testing.T) {
	p, err := Int128FromInt(50_000)
	if err != nil {
		t.Fatal(err)
	}
	q, err := Int128FromInt(200)
	if err != nil {
		t.Fatal(err)
	}
	n, err := p.MulDivTrunc(q, ScaleInt128)
	if err != nil {
		t.Fatal(err)
	}
	wantNotional, _ := Int128FromInt(10_000_000)
	if n != wantNotional {
		t.Fatalf("got %v want %v", n, wantNotional)
	}
	maxVal := Int128{hi: math.MaxInt64, lo: math.MaxUint64}
	if _, err := maxVal.MulDivTrunc(maxVal, ScaleInt128); !errors.Is(err, ErrOverflow) {
		t.Fatalf("expected overflow, got %v", err)
	}
	bps35, err := NewBps(35)
	if err != nil {
		t.Fatal(err)
	}
	fee, err := n.FeeCeil(bps35)
	if err != nil {
		t.Fatal(err)
	}
	wantFee, _ := Int128FromInt(35_000)
	if fee != wantFee {
		t.Fatalf("fee got %v want %v", fee, wantFee)
	}
}

func TestParseAndFormatInt128Cases(t *testing.T) {
	cases := []struct {
		in   string
		want Int128
		fmt  string
	}{
		{"0", Int128{}, "0"},
		{"1,000", Int128FromRaw(1_000 * Scale), "1000"},
		{"50,000", Int128FromRaw(50_000 * Scale), "50000"},
		{"123,456", Int128FromRaw(123_456 * Scale), "123456"},
		{"1,234,567.89", Int128FromRaw(1_234_567*Scale + 890_000_000_000), "1234567.89"},
		{"-50,000.25", Int128FromRaw(-50_000*Scale - 250_000_000_000), "-50000.25"},
		{"123.45", Int128FromRaw(123*Scale + 450_000_000_000), "123.45"},
		{"-0.000000000001", Int128FromRaw(-1), "-0.000000000001"},
		{"0.35", Int128FromRaw(350_000_000_000), "0.35"},
	}
	for _, tc := range cases {
		got, err := ParseInt128(tc.in)
		if err != nil {
			t.Fatalf("ParseInt128(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("ParseInt128(%q)=%v want %v", tc.in, got, tc.want)
		}
		if f := FormatInt128(got); f != tc.fmt {
			t.Fatalf("FormatInt128(%v)=%q want %q", got, f, tc.fmt)
		}
	}
	invalid := []string{
		"+9,999,999",
		",100",
		"-,100",
		"+,100",
		"1,,000",
		"1,,00",
		"12,34",
		"1234,567",
		"1,000,",
		"1,234,56",
		"1.2,3",
		"1.234,567",
		"1,000.1,000",
		",",
		",.5",
	}
	for _, bad := range invalid {
		if _, err := ParseInt128(bad); !errors.Is(err, ErrInvalidText) {
			t.Fatalf("ParseInt128(%q): expected ErrInvalidText, got %v", bad, err)
		}
	}
	if _, err := ParseInt128("1.0000000000001"); !errors.Is(err, ErrPrecisionLoss) {
		t.Fatalf("expected ErrPrecisionLoss, got %v", err)
	}
}

func FuzzInt128MulDivMatchesBigRat(f *testing.F) {
	f.Add(int64(0), uint64(Scale), int64(0), uint64(250_000_000_000), int64(0), uint64(Scale))
	f.Add(int64(-1), ^uint64(999_999_998), int64(0), uint64(35), int64(0), uint64(BpsDenom))
	f.Add(int64(math.MaxInt64), uint64(math.MaxUint64), int64(0), uint64(1), int64(0), uint64(Scale))
	f.Add(int64(math.MinInt64), uint64(0), int64(-1), ^uint64(0), int64(0), uint64(1))
	f.Add(int64(1<<40), uint64(123456789), int64(0), uint64(Scale), int64(1), uint64(7))
	f.Fuzz(func(t *testing.T, aHi int64, aLo uint64, bHi int64, bLo uint64, dHi int64, dLo uint64) {
		a := Int128{hi: aHi, lo: aLo}
		b := Int128{hi: bHi, lo: bLo}
		d := Int128{hi: dHi, lo: dLo}
		if d.IsZero() {
			if _, err := a.MulDivTrunc(b, d); !errors.Is(err, ErrDivByZero) {
				t.Fatalf("expected ErrDivByZero for Trunc")
			}
			if _, err := a.MulDivFloor(b, d); !errors.Is(err, ErrDivByZero) {
				t.Fatalf("expected ErrDivByZero for Floor")
			}
			if _, err := a.MulDivCeil(b, d); !errors.Is(err, ErrDivByZero) {
				t.Fatalf("expected ErrDivByZero for Ceil")
			}
			return
		}
		ab, bb, db := a.BigInt(), b.BigInt(), d.BigInt()
		for _, tc := range []struct {
			mode RoundMode
			fn   func(Int128, Int128) (Int128, error)
		}{
			{RoundTrunc, a.MulDivTrunc},
			{RoundFloor, a.MulDivFloor},
			{RoundCeil, a.MulDivCeil},
		} {
			got, err := tc.fn(b, d)
			want, ok := bigRatDiv128(ab, bb, db, tc.mode)
			if ok {
				if err != nil || got.BigInt().Cmp(want) != 0 {
					t.Fatalf("mode %d mismatch (%v,%v,%v): got (%v,%v) want %v", tc.mode, a, b, d, got.BigInt(), err, want)
				}
			} else if !errors.Is(err, ErrOverflow) {
				t.Fatalf("mode %d overflow expected (%v,%v,%v), got (%v,%v)", tc.mode, a, b, d, got, err)
			}
		}
	})
}

func FuzzInt128StringAndBinaryRoundTrip(f *testing.F) {
	f.Add(int64(0), uint64(0), "0")
	f.Add(int64(0), uint64(1), "0.000000000001")
	f.Add(int64(-1), ^uint64(0), "-0.000000000001")
	f.Add(int64(0), uint64(50_000*Scale), "50,000")
	f.Add(int64(math.MaxInt64), uint64(math.MaxUint64), "1,234,567.89")
	f.Add(int64(math.MinInt64), uint64(0), "1.2,3")
	f.Fuzz(func(t *testing.T, hi int64, lo uint64, raw string) {
		a := Int128{hi: hi, lo: lo}
		if Int128FromBytes16(a.Bytes16()) != a {
			t.Fatalf("Bytes16 round-trip failed for %+v", a)
		}
		formatted := FormatInt128(a)
		got, err := ParseInt128(formatted)
		if err != nil || got != a {
			t.Fatalf("string round-trip failed for %+v -> %q: got (%+v, %v)", a, formatted, got, err)
		}
		if parsed, err := ParseInt128(raw); err == nil {
			trimmed := strings.TrimSpace(raw)
			if dot := strings.IndexByte(trimmed, '.'); dot >= 0 && strings.Contains(trimmed[dot+1:], ",") {
				t.Fatalf("ParseInt128(%q) accepted comma in fractional part", raw)
			}
			canonical := FormatInt128(parsed)
			reparsed, err2 := ParseInt128(canonical)
			if err2 != nil || reparsed != parsed {
				t.Fatalf("canonical round-trip failed for %q -> %v -> %q: got (%v, %v)", raw, parsed, canonical, reparsed, err2)
			}
			quantized, qErr := ParseQuantize(raw, Int128{}, RoundTrunc)
			if qErr != nil || quantized != parsed {
				t.Fatalf("ParseQuantize(%q) = (%v, %v), want %v", raw, quantized, qErr, parsed)
			}
		}
	})
}

func TestJSONRoundTripNullNoOpAndBpsBounds(t *testing.T) {
	p, err := ParseInt128("53200.1234")
	if err != nil {
		t.Fatal(err)
	}
	q, err := Int128FromInt(125)
	if err != nil {
		t.Fatal(err)
	}
	n, err := p.MulDivTrunc(q, ScaleInt128)
	if err != nil {
		t.Fatal(err)
	}
	b35, err := NewBps(35)
	if err != nil {
		t.Fatal(err)
	}
	type payload struct {
		P  Int128    `json:"p"`
		Q  Int128    `json:"q"`
		N  Int128    `json:"n"`
		SQ Int128    `json:"sq"`
		C  Int128    `json:"c"`
		B  Bps       `json:"b"`
		SB SignedBps `json:"sb"`
	}
	sample := payload{
		P:  p,
		Q:  q,
		N:  n,
		SQ: Int128FromRaw(-5 * Scale),
		C:  Int128FromRaw(-100*Scale - 500_000_000_000),
		B:  b35,
		SB: NewSignedBps(-15000),
	}
	raw, err := json.Marshal(sample)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"p":"53200.1234","q":"125","n":"6650015.425","sq":"-5","c":"-100.5","b":35,"sb":-15000}`
	if string(raw) != want {
		t.Fatalf("marshal got %s want %s", string(raw), want)
	}
	var decoded payload
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != sample {
		t.Fatalf("round-trip mismatch: got %+v want %+v", decoded, sample)
	}

	nullTarget := sample
	if err := json.Unmarshal([]byte(`{"p":null,"q":null,"n":null,"sq":null,"c":null,"b":null,"sb":null}`), &nullTarget); err != nil {
		t.Fatalf("null struct unmarshal failed: %v", err)
	}
	if nullTarget != sample {
		t.Fatalf("JSON null must be no-op on pre-populated struct: got %+v want %+v", nullTarget, sample)
	}

	var zeroTarget payload
	if err := json.Unmarshal([]byte(`{"p":null,"q":null,"n":null,"sq":null,"c":null,"b":null,"sb":null}`), &zeroTarget); err != nil {
		t.Fatalf("null zero-struct unmarshal failed: %v", err)
	}
	if zeroTarget != (payload{}) {
		t.Fatalf("JSON null into zero struct must stay zero: got %+v", zeroTarget)
	}

	bDirect := sample.B
	if err := bDirect.UnmarshalJSON([]byte(" null ")); err != nil || bDirect != sample.B {
		t.Fatalf("Bps direct null unmarshal failed: got (%v, %v)", bDirect, err)
	}
	for _, badJSON := range []string{"-1", "10001"} {
		if err := json.Unmarshal([]byte(badJSON), &bDirect); !errors.Is(err, ErrInvalidBps) {
			t.Fatalf("Bps UnmarshalJSON(%s) expected ErrInvalidBps, got %v", badJSON, err)
		}
		if bDirect != sample.B {
			t.Fatalf("failed Bps UnmarshalJSON modified receiver: got %v", bDirect)
		}
	}
}

package fixed

import (
	"errors"
	"testing"
)

func TestParseAndFormatFixedTypes(t *testing.T) {
	p, err := ParsePrice("123.45")
	if err != nil {
		t.Fatalf("ParsePrice: %v", err)
	}
	q, err := ParseQty("10.5")
	if err != nil {
		t.Fatalf("ParseQty: %v", err)
	}
	n, err := CalcNotional(p, q)
	if err != nil {
		t.Fatalf("CalcNotional: %v", err)
	}
	if got := FormatDecimal(n.Ticks()); got != "1296.225" {
		t.Fatalf("CalcNotional got %q want 1296.225", got)
	}
	c, err := ParseCash("-500.25")
	if err != nil {
		t.Fatalf("ParseCash: %v", err)
	}
	if got := FormatDecimal(c.Ticks()); got != "-500.25" {
		t.Fatalf("ParseCash got %q want -500.25", got)
	}
	if _, err := ParsePrice("-1"); !errors.Is(err, ErrNegative) {
		t.Fatalf("negative price err = %v want ErrNegative", err)
	}
	if _, err := ParseQty("-1"); !errors.Is(err, ErrNegative) {
		t.Fatalf("negative qty err = %v want ErrNegative", err)
	}
	if _, err := ParseCash("abc"); !errors.Is(err, ErrInvalidText) {
		t.Fatalf("invalid cash err = %v want ErrInvalidText", err)
	}
}

func TestCheckedMathAndConstructors(t *testing.T) {
	p1, err := NewPrice(Scale)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := PriceFromInt(1)
	if err != nil || p1 != p2 {
		t.Fatalf("PriceFromInt mismatch: %v vs %v (%v)", p1, p2, err)
	}
	q1, err := NewQty(2 * Scale)
	if err != nil {
		t.Fatal(err)
	}
	q2, err := QtyFromInt(2)
	if err != nil || q1 != q2 {
		t.Fatalf("QtyFromInt mismatch: %v vs %v (%v)", q1, q2, err)
	}
	if NewSignedQty(-Scale).Ticks() != -Scale {
		t.Fatal("NewSignedQty mismatch")
	}
	c1 := NewCash(5 * Scale)
	c2, err := CashFromInt(5)
	if err != nil || c1 != c2 {
		t.Fatalf("CashFromInt mismatch: %v vs %v (%v)", c1, c2, err)
	}
	n, err := NewNotional(Scale)
	if err != nil || n.Ticks() != Scale {
		t.Fatalf("NewNotional: %v (%v)", n, err)
	}
	if NewRatio(Scale).Ticks() != Scale || NewBps(25).Int64() != 25 || BpsDenom != 10_000 {
		t.Fatal("ratio/bps mismatch")
	}
	if ticks, err := ParseDecimal("3.25"); err != nil || ticks != 325_000_000 {
		t.Fatalf("ParseDecimal: %d (%v)", ticks, err)
	}
	if v, err := CheckedAdd(10, 20); err != nil || v != 30 {
		t.Fatalf("CheckedAdd: %d (%v)", v, err)
	}
	if v, err := CheckedSub(20, 5); err != nil || v != 15 {
		t.Fatalf("CheckedSub: %d (%v)", v, err)
	}
	if v, err := CheckedMul(6, 7); err != nil || v != 42 {
		t.Fatalf("CheckedMul: %d (%v)", v, err)
	}
	if v, err := MulDivFloor(5, 1, 2); err != nil || v != 2 {
		t.Fatalf("MulDivFloor: %d (%v)", v, err)
	}
	if v, err := MulDivCeil(5, 1, 2); err != nil || v != 3 {
		t.Fatalf("MulDivCeil: %d (%v)", v, err)
	}
}

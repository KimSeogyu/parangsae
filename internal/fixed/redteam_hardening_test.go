package fixed

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
)

func TestRedteamHardeningFixedBoundsAndJSON(t *testing.T) {
	subUnitPx := Int128FromRaw(Scale - 1)
	oneTickQty := Int128FromRaw(1)
	ceilNotional, err := subUnitPx.MulDivCeil(oneTickQty, ScaleInt128)
	if err != nil {
		t.Fatal(err)
	}
	if ceilNotional != Int128FromRaw(1) {
		t.Fatalf("expected MulDivCeil(Scale-1, 1, Scale) == 1, got %v", ceilNotional)
	}
	bps100, err := NewBps(100)
	if err != nil {
		t.Fatal(err)
	}
	fee, err := ceilNotional.FeeCeil(bps100)
	if err != nil {
		t.Fatal(err)
	}
	if fee != Int128FromRaw(1) {
		t.Fatalf("expected FeeCeil(1 raw, 100 bps) == 1, got %v", fee)
	}

	n100, err := Int128FromInt(100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewBps(BpsDenom + 1); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for NewBps(>10000), got %v", err)
	}
	if _, err := NewBps(25_000); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for NewBps(25000), got %v", err)
	}
	if _, err := NewBps(-1); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for NewBps(-1), got %v", err)
	}
	if exact100, err := n100.FeeCeil(BpsFull); err != nil || exact100 != n100 {
		t.Fatalf("expected FeeCeil(10000 bps) == gross notional, got (%v, %v)", exact100, err)
	}

	oneTickPx := Int128FromRaw(1)
	bps1, _ := NewBps(1)
	sellSlipped, err := oneTickPx.ApplySlippage(bps1, false)
	if err != nil {
		t.Fatalf("unexpected error on 1-tick sell slippage: %v", err)
	}
	if sellSlipped != Int128FromRaw(1) {
		t.Fatalf("expected 1-tick sell slippage floored to 1 ULP, got %v", sellSlipped)
	}
	bps9999, _ := NewBps(9_999)
	sellHighSlip, err := oneTickPx.ApplySlippage(bps9999, false)
	if err != nil || sellHighSlip != Int128FromRaw(1) {
		t.Fatalf("expected 1-tick sell with 9999 bps floored to 1 ULP, got (%v, %v)", sellHighSlip, err)
	}
	if _, err := oneTickPx.ApplySlippage(BpsFull, false); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for 100%% sell slippage, got %v", err)
	}
	px100, _ := Int128FromInt(100)
	if _, err := px100.ApplySlippage(BpsFull, true); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for 100%% buy slippage, got %v", err)
	}
	if _, err := px100.ApplySlippage(Bps{ticks: 1_000_000}, true); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for 1000000 bps buy slippage, got %v", err)
	}
	bps50, _ := NewBps(50)
	if zeroSlipped, err := (Int128{}).ApplySlippage(bps50, false); err != nil || !zeroSlipped.IsZero() {
		t.Fatalf("expected 0-ULP price to stay 0, got (%v, %v)", zeroSlipped, err)
	}

	var bNeg Bps
	if err := json.Unmarshal([]byte(`-1`), &bNeg); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for Bps JSON -1, got %v", err)
	}
	var bMin Bps
	minRaw, _ := json.Marshal(int64(math.MinInt64))
	if err := json.Unmarshal(minRaw, &bMin); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for Bps JSON MinInt64, got %v", err)
	}
	var bOver Bps
	if err := json.Unmarshal([]byte(`10001`), &bOver); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for Bps JSON 10001, got %v", err)
	}
	var bValid Bps
	if err := json.Unmarshal([]byte(`35`), &bValid); err != nil || bValid.Int64() != 35 {
		t.Fatalf("expected valid Bps 35, got (%d, %v)", bValid.Int64(), err)
	}
}

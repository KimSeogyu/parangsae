package fixed

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
)

func TestRedteamHardeningFixedBoundsAndJSON(t *testing.T) {
	subUnitPx, err := NewPrice(Scale - 1)
	if err != nil {
		t.Fatal(err)
	}
	oneTickQty, err := NewQty(1)
	if err != nil {
		t.Fatal(err)
	}
	ceilNotional, err := CalcNotionalCeil(subUnitPx, oneTickQty)
	if err != nil {
		t.Fatal(err)
	}
	if ceilNotional.Ticks() != 1 {
		t.Fatalf("expected CalcNotionalCeil(Scale-1, 1) == 1, got %d", ceilNotional.Ticks())
	}
	fee, err := ceilNotional.FeeCeil(NewBps(100))
	if err != nil {
		t.Fatal(err)
	}
	if fee.Ticks() != 1 {
		t.Fatalf("expected FeeCeil(1 tick, 100 bps) == 1, got %d", fee.Ticks())
	}

	n100, err := NotionalFromInt(100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n100.FeeCeil(NewBps(BpsDenom + 1)); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for FeeCeil(>10000 bps), got %v", err)
	}
	if _, err := n100.FeeCeil(NewBps(25_000)); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for FeeCeil(25000 bps), got %v", err)
	}
	if exact100, err := n100.FeeCeil(NewBps(BpsDenom)); err != nil || exact100 != n100 {
		t.Fatalf("expected FeeCeil(10000 bps) == gross notional, got (%v, %v)", exact100, err)
	}

	oneTickPx, err := NewPrice(1)
	if err != nil {
		t.Fatal(err)
	}
	sellSlipped, err := ApplySlippage(oneTickPx, NewBps(1), false)
	if err != nil {
		t.Fatalf("unexpected error on 1-tick sell slippage: %v", err)
	}
	if sellSlipped.Ticks() != 1 {
		t.Fatalf("expected 1-tick sell slippage floored to 1 tick, got %d", sellSlipped.Ticks())
	}
	sellHighSlip, err := ApplySlippage(oneTickPx, NewBps(9_999), false)
	if err != nil || sellHighSlip.Ticks() != 1 {
		t.Fatalf("expected 1-tick sell with 9999 bps floored to 1 tick, got (%d, %v)", sellHighSlip.Ticks(), err)
	}
	if _, err := ApplySlippage(oneTickPx, NewBps(BpsDenom), false); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for 100%% sell slippage, got %v", err)
	}
	px100, _ := PriceFromInt(100)
	if _, err := ApplySlippage(px100, NewBps(BpsDenom), true); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for 100%% buy slippage, got %v", err)
	}
	if _, err := ApplySlippage(px100, NewBps(1_000_000), true); !errors.Is(err, ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps for 1000000 bps buy slippage, got %v", err)
	}
	if zeroSlipped, err := ApplySlippage(Price{}, NewBps(50), false); err != nil || !zeroSlipped.IsZero() {
		t.Fatalf("expected 0-tick price to stay 0, got (%v, %v)", zeroSlipped, err)
	}

	var bNeg Bps
	if err := json.Unmarshal([]byte(`-1`), &bNeg); !errors.Is(err, ErrNegative) {
		t.Fatalf("expected ErrNegative for Bps JSON -1, got %v", err)
	}
	var bMin Bps
	minRaw, _ := json.Marshal(int64(math.MinInt64))
	if err := json.Unmarshal(minRaw, &bMin); !errors.Is(err, ErrNegative) {
		t.Fatalf("expected ErrNegative for Bps JSON MinInt64, got %v", err)
	}
	var bValid Bps
	if err := json.Unmarshal([]byte(`35`), &bValid); err != nil || bValid.Int64() != 35 {
		t.Fatalf("expected valid Bps 35, got (%d, %v)", bValid.Int64(), err)
	}
}

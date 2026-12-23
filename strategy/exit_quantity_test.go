package strategy_test

import (
	"testing"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/strategy"
)

const heldCoinTicks = 43_384_611_666_145_821

func coinHolderContext(t *testing.T) *strategy.Context {
	t.Helper()
	held, err := fixed.NewQty(heldCoinTicks)
	if err != nil {
		t.Fatal(err)
	}
	mark, err := fixed.NewPrice(2_000)
	if err != nil {
		t.Fatal(err)
	}
	equity, err := fixed.CashFromInt(20_000)
	if err != nil {
		t.Fatal(err)
	}
	return strategy.NewContext(strategy.ContextBindings{
		Cash:            func() fixed.Cash { return equity },
		Equity:          func() (fixed.Cash, error) { return equity, nil },
		PositionQty:     func(string) fixed.Qty { return held },
		HeldSymbols:     func() []string { return []string{"COIN"} },
		Mark:            func(string) (fixed.Price, bool) { return mark, true },
		HasPendingOrder: func(string) bool { return false },
		LatestBar: func(string) (intpit.MarketBar, bool) {
			return intpit.MarketBar{Symbol: "COIN", Market: instrument.MarketCryptoSpot, RawClose: mark}, true
		},
	})
}

func TestZeroWeightSellsExactlyTheHeldQuantity(t *testing.T) {
	for name, weights := range map[string]map[string]float64{"absent": nil, "explicit zero": {"COIN": 0}} {
		t.Run(name, func(t *testing.T) {
			orders, err := strategy.RebalanceWeights(coinHolderContext(t), weights)
			if err != nil {
				t.Fatal(err)
			}
			if len(orders) != 1 || orders[0].Side != strategy.SideSell || !orders[0].ReduceOnly {
				t.Fatalf("orders = %+v, want one reduce-only sell", orders)
			}
			if got := orders[0].Qty.Ticks(); got != heldCoinTicks {
				t.Fatalf("sell = %d ticks, want the held %d", got, int64(heldCoinTicks))
			}
		})
	}
}

func TestTargetSharesNeverSellsMoreThanHeldMinusTarget(t *testing.T) {
	for name, tc := range map[string]struct {
		target float64
		want   int64
	}{
		"full exit":         {target: 0, want: heldCoinTicks},
		"one tick is kept":  {target: 0.00000001, want: heldCoinTicks - 1},
		"one share is kept": {target: 1, want: heldCoinTicks - fixed.Scale},
	} {
		t.Run(name, func(t *testing.T) {
			ord, ok, err := strategy.TargetShares(coinHolderContext(t), "COIN", tc.target)
			if err != nil || !ok || ord.Side != strategy.SideSell || !ord.ReduceOnly {
				t.Fatalf("TargetShares = (%+v, %v, %v), want one reduce-only sell", ord, ok, err)
			}
			if got := ord.Qty.Ticks(); got != tc.want {
				t.Fatalf("sell = %d ticks, want %d", got, tc.want)
			}
		})
	}
}

func krxHolderContext(t *testing.T, heldTicks int64) *strategy.Context {
	t.Helper()
	held, err := fixed.NewQty(heldTicks)
	if err != nil {
		t.Fatal(err)
	}
	equity, err := fixed.CashFromInt(10_000_000)
	if err != nil {
		t.Fatal(err)
	}
	mark := krxPrice(t, 70_000)
	return strategy.NewContext(strategy.ContextBindings{
		Cash:            func() fixed.Cash { return equity },
		Equity:          func() (fixed.Cash, error) { return equity, nil },
		PositionQty:     func(string) fixed.Qty { return held },
		HeldSymbols:     func() []string { return []string{"005930"} },
		Mark:            func(string) (fixed.Price, bool) { return mark, true },
		HasPendingOrder: func(string) bool { return false },
		LatestBar: func(string) (intpit.MarketBar, bool) {
			return intpit.MarketBar{Symbol: "005930", Market: instrument.MarketKRXKOSPI, RawClose: mark}, true
		},
	})
}

func TestExitOfFractionalKRXHoldingSellsOnlyWholeShares(t *testing.T) {
	exits := map[string]func(*strategy.Context) ([]strategy.Order, error){
		"TargetShares": func(ctx *strategy.Context) ([]strategy.Order, error) {
			ord, ok, err := strategy.TargetShares(ctx, "005930", 0)
			if !ok {
				return nil, err
			}
			return []strategy.Order{ord}, err
		},
		"RebalanceWeights": func(ctx *strategy.Context) ([]strategy.Order, error) {
			return strategy.RebalanceWeights(ctx, nil)
		},
	}
	for name, exit := range exits {
		t.Run(name, func(t *testing.T) {
			orders, err := exit(krxHolderContext(t, 10*fixed.Scale+fixed.Scale/2))
			if err != nil || len(orders) != 1 || orders[0].Side != strategy.SideSell || orders[0].Qty.Ticks() != 10*fixed.Scale {
				t.Fatalf("exit of 10.5 shares = (%+v, %v), want one 10-share sell", orders, err)
			}
			orders, err = exit(krxHolderContext(t, fixed.Scale/2))
			if err != nil || len(orders) != 0 {
				t.Fatalf("exit of 0.5 shares = (%+v, %v), want no order and no error", orders, err)
			}
		})
	}
}

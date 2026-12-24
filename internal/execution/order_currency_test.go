package execution

import (
	"context"
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestOrderCurrencyMustMatchTheMarket(t *testing.T) {
	accepted := map[instrument.Market]ledger.Currency{
		0:                               ledger.CurrencyKRW,
		instrument.MarketKRXKOSPI:       ledger.CurrencyKRW,
		instrument.MarketKRXKOSDAQ:      ledger.CurrencyKRW,
		instrument.MarketKRXETF:         ledger.CurrencyKRW,
		instrument.MarketUS:             ledger.CurrencyUSD,
		instrument.MarketCryptoSpot:     ledger.CurrencyUSDT,
		instrument.MarketCryptoPerp:     ledger.CurrencyUSDT,
		instrument.MarketCryptoPerp + 1: "",
	}
	for market, own := range accepted {
		for _, ccy := range []ledger.Currency{"", ledger.CurrencyKRW, ledger.CurrencyUSD, ledger.CurrencyUSDT, "BTC"} {
			g := newKRWCappedExecutor(t)
			_, err := g.Dispatch(context.Background(), nil, oneUnitOrder(t, market, ccy))
			if own != "" && (ccy == "" || ccy == own) {
				if err != nil {
					t.Errorf("market %d with currency %q refused: %v", market, ccy, err)
				}
				continue
			}
			if !errors.Is(err, ErrInvalidOrder) {
				t.Errorf("market %d with currency %q: want ErrInvalidOrder, got %v", market, ccy, err)
			}
		}
	}
}

func TestReduceOnlyOrderCurrencyMustMatchTheMarket(t *testing.T) {
	order := oneUnitOrder(t, instrument.MarketUS, ledger.CurrencyKRW)
	order.ReduceOnly = true
	if _, err := newKRWCappedExecutor(t).Dispatch(context.Background(), nil, order); !errors.Is(err, ErrInvalidOrder) {
		t.Fatalf("want ErrInvalidOrder, got %v", err)
	}
}

func newKRWCappedExecutor(t *testing.T) *GuardedExecutor {
	t.Helper()
	krwCap, err := fixed.NotionalFromInt(1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	fx, err := fixed.PriceFromInt(1_400)
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGuardedExecutor(&stubMultiVenuePort{mode: ModePaper}, LiveSafetyFlags{
		Mode:          ModePaper,
		MaxOrderKRW:   krwCap,
		FXRatesToBase: map[ledger.Currency]fixed.Price{ledger.CurrencyUSD: fx, ledger.CurrencyUSDT: fx},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func oneUnitOrder(t *testing.T, market instrument.Market, ccy ledger.Currency) OrderRequest {
	t.Helper()
	qty, err := fixed.QtyFromInt(1)
	if err != nil {
		t.Fatal(err)
	}
	px, err := fixed.PriceFromInt(500)
	if err != nil {
		t.Fatal(err)
	}
	return OrderRequest{
		ClientOrderID: "cid-1",
		Symbol:        "SYM",
		Market:        market,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           qty,
		LimitPrice:    px,
		QuoteCurrency: ccy,
	}
}

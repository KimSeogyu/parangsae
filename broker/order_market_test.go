package broker_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/KimSeogyu/parangsae/broker"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestForeignVenuesRefuseOrdersTheKRWCapCannotValue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		open   func(baseURL string) (broker.Port, error)
		market instrument.Market
		symbol string
	}{
		{"alpaca order without a market", openPaperAlpaca, 0, "AAPL"},
		{"ibkr order without a market", openPaperIBKR, 0, "AAPL"},
		{"binance spot order without a market", openPaperBinance(broker.BinanceSpot), 0, "BTCUSDT"},
		{"binance perp order without a market", openPaperBinance(broker.BinancePerp), 0, "BTCUSDT"},
		{"binance spot pair quoted in BTC", openPaperBinance(broker.BinanceSpot), instrument.MarketCryptoSpot, "ETHBTC"},
		{"binance perp pair quoted in BTC", openPaperBinance(broker.BinancePerp), instrument.MarketCryptoPerp, "ETHBTC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()
			port, err := tc.open(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			fx, _ := fixed.PriceFromInt(1_400)
			krwCap, _ := fixed.NewNotional(1_000_000 * fixed.Scale)
			guard, err := broker.NewGuardedExecutor(port, broker.LiveSafetyFlags{
				Mode:          broker.ModePaper,
				MaxOrderKRW:   krwCap,
				FXRatesToBase: map[ledger.Currency]fixed.Price{ledger.CurrencyUSD: fx, ledger.CurrencyUSDT: fx},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			qty, _ := fixed.QtyFromInt(1)
			px, _ := fixed.PriceFromInt(500)
			order := broker.OrderRequest{
				ClientOrderID: "cid-1",
				Symbol:        tc.symbol,
				Market:        tc.market,
				Side:          ledger.SideBuy,
				Type:          broker.OrderLimit,
				TIF:           broker.TIFGTC,
				Qty:           qty,
				LimitPrice:    px,
			}
			if _, err := guard.Dispatch(context.Background(), nil, order); !errors.Is(err, execution.ErrInvalidOrder) {
				t.Errorf("guarded order: want ErrInvalidOrder, got %v", err)
			}
			if _, err := port.SubmitOrder(context.Background(), order); !errors.Is(err, execution.ErrInvalidOrder) || !errors.Is(err, execution.ErrOrderNotSent) {
				t.Errorf("direct order: want ErrInvalidOrder and ErrOrderNotSent, got %v", err)
			}
			if n := requests.Load(); n != 0 {
				t.Errorf("%d requests reached the venue", n)
			}
		})
	}
}

func openPaperAlpaca(baseURL string) (broker.Port, error) {
	return broker.NewAlpacaClient(broker.AlpacaConfig{Mode: broker.ModePaper, BaseURL: baseURL, APIKey: "k", APISecret: "s"})
}

func openPaperIBKR(baseURL string) (broker.Port, error) {
	return broker.NewIBKRClient(broker.IBKRConfig{Mode: broker.ModePaper, BaseURL: baseURL, AccountID: "U1", Token: "t"})
}

func openPaperBinance(venue broker.BinanceVenue) func(string) (broker.Port, error) {
	return func(baseURL string) (broker.Port, error) {
		return broker.NewBinanceClient(broker.BinanceConfig{Mode: broker.ModePaper, Venue: venue, BaseURL: baseURL, APIKey: "k", APISecret: "s"})
	}
}

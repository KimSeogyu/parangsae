package broker_test

import (
	"testing"

	"github.com/KimSeogyu/parangsae/broker"
)

func TestTradingClientsRefuseServersOfTheOtherMode(t *testing.T) {
	for _, venue := range []struct {
		name       string
		open       func(mode broker.Mode, baseURL string) error
		production []string
		sandbox    []string
	}{
		{
			name:       "alpaca",
			open:       openAlpaca,
			production: []string{"https://api.alpaca.markets", "https://API.alpaca.markets:443/", " https://api.alpaca.markets. "},
			sandbox:    []string{"https://paper-api.alpaca.markets", "https://broker-api.sandbox.alpaca.markets"},
		},
		{
			name:       "kis",
			open:       openKIS,
			production: []string{"https://openapi.koreainvestment.com:9443", "https://OpenAPI.koreainvestment.com./"},
			sandbox:    []string{"https://openapivts.koreainvestment.com:29443", "https://OPENAPIVTS.koreainvestment.com"},
		},
		{
			name:       "binance spot",
			open:       openBinance(broker.BinanceSpot),
			production: []string{"https://api.binance.com", "https://api1.binance.com", "https://api-gcp.binance.com", "https://api.binance.us", "https://API.BINANCE.COM."},
			sandbox:    []string{"https://testnet.binance.vision", "https://api1.testnet.binance.vision", "https://demo-api.binance.com"},
		},
		{
			name:       "binance perp",
			open:       openBinance(broker.BinancePerp),
			production: []string{"https://fapi.binance.com", "https://fapi.binance.com:443"},
			sandbox:    []string{"https://testnet.binancefuture.com", "https://demo-fapi.binance.com"},
		},
	} {
		t.Run(venue.name, func(t *testing.T) {
			for _, raw := range venue.production {
				if err := venue.open(broker.ModePaper, raw); err == nil {
					t.Errorf("paper mode accepted production server %q", raw)
				}
				if err := venue.open(broker.ModeLive, raw); err != nil {
					t.Errorf("live mode refused production server %q: %v", raw, err)
				}
			}
			for _, raw := range venue.sandbox {
				if err := venue.open(broker.ModeLive, raw); err == nil {
					t.Errorf("live mode accepted sandbox server %q", raw)
				}
				if err := venue.open(broker.ModePaper, raw); err != nil {
					t.Errorf("paper mode refused sandbox server %q: %v", raw, err)
				}
			}
			for _, raw := range []string{"", "http://127.0.0.1:8080", "https://notalpaca.markets", "https://notbinance.com"} {
				for _, mode := range []broker.Mode{broker.ModePaper, broker.ModeLive} {
					if err := venue.open(mode, raw); err != nil {
						t.Errorf("%s mode refused server %q: %v", mode, raw, err)
					}
				}
			}
		})
	}
}

func TestTradingClientsRefuseServerNamesThatHideTheirRealHost(t *testing.T) {
	for _, server := range []struct {
		open func(mode broker.Mode, baseURL string) error
		raw  string
	}{
		{openBinance(broker.BinanceSpot), "https://api.\uff42inance.com"},
		{openBinance(broker.BinanceSpot), "https://api.%EF%BD%82inance.com"},
		{openBinance(broker.BinanceSpot), "https://api.binance\u3002com"},
		{openBinance(broker.BinanceSpot), "https://api.binance.com.."},
		{openBinance(broker.BinanceSpot), "https://api.binance..com"},
		{openBinance(broker.BinanceSpot), "https://testnet.\uff42inance.vision"},
		{openAlpaca, "https://api.\uff41lpaca.markets"},
		{openAlpaca, "https://paper-api.alpaca\u3002markets"},
	} {
		for _, mode := range []broker.Mode{broker.ModePaper, broker.ModeLive} {
			if err := server.open(mode, server.raw); err == nil {
				t.Errorf("%s mode accepted server %+q", mode, server.raw)
			}
		}
	}
	for _, raw := range []string{"http://[::1]:8080", "http://localhost.:8080"} {
		if err := openAlpaca(broker.ModePaper, raw); err != nil {
			t.Errorf("paper mode refused server %q: %v", raw, err)
		}
	}
}

func openKIS(mode broker.Mode, baseURL string) error {
	_, err := broker.NewKISClient(broker.KISConfig{Mode: mode, BaseURL: baseURL, AppKey: "k", AppSecret: "s", AccountNo: "12345678"})
	return err
}

func openAlpaca(mode broker.Mode, baseURL string) error {
	_, err := broker.NewAlpacaClient(broker.AlpacaConfig{Mode: mode, BaseURL: baseURL, APIKey: "k", APISecret: "s"})
	return err
}

func openBinance(venue broker.BinanceVenue) func(broker.Mode, string) error {
	return func(mode broker.Mode, baseURL string) error {
		_, err := broker.NewBinanceClient(broker.BinanceConfig{Mode: mode, Venue: venue, BaseURL: baseURL, APIKey: "k", APISecret: "s"})
		return err
	}
}

func TestPaperBinanceClientRefusesAProductionQuoteServerSetting(t *testing.T) {
	store := broker.LoadSecretsFrom(nil, func(name string) string {
		return map[string]string{
			"BINANCE_API_KEY":    "k",
			"BINANCE_API_SECRET": "s",
			"BINANCE_BASE_URL":   "https://api.binance.com",
		}[name]
	})
	quotes, err := broker.LoadBinanceQuoteConfig(store, broker.BinanceSpot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.NewBinanceQuoteClient(quotes); err != nil {
		t.Fatalf("quotes may use the production server: %v", err)
	}
	trading, err := broker.LoadBinanceConfig(store, broker.ModePaper, broker.BinanceSpot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.NewBinanceClient(trading); err == nil {
		t.Fatal("paper trading must refuse the production server set for quotes")
	}
}

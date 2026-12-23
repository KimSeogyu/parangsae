package strategy_test

import (
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

func validBar(market instrument.Market) strategy.Bar {
	return strategy.Bar{
		Date: timeline.MakeDate(2024, time.July, 2), Symbol: "SYM", Market: market,
		Open: 100, High: 110, Low: 90, Close: 105, PrevClose: 100, Volume: 1000, VerifiedRaw: true,
	}
}

func TestNewBarFactIsAvailableWhenTheCSVLoaderPublishesTheSameBar(t *testing.T) {
	const csv = "date,open,high,low,close,volume\n2024-07-02,100,110,90,105,1000\n"
	markets := map[string]instrument.Market{
		"kospi": instrument.MarketKRXKOSPI, "kosdaq": instrument.MarketKRXKOSDAQ, "etf": instrument.MarketKRXETF,
		"us": instrument.MarketUS, "spot": instrument.MarketCryptoSpot, "perp": instrument.MarketCryptoPerp,
	}
	for name, market := range markets {
		t.Run(name, func(t *testing.T) {
			stream, err := data.LoadOHLCVCSV(strings.NewReader(csv), "SYM", market)
			if err != nil {
				t.Fatal(err)
			}
			want, ok := stream.LastAvailable()
			if !ok {
				t.Fatal("loaded stream is empty")
			}
			fact, err := strategy.NewBarFact(1, validBar(market))
			if err != nil {
				t.Fatal(err)
			}
			if fact.TS.Available != want || fact.TS.Event.Micros() != want.Micros() || fact.TS.Received.Micros() != want.Micros() {
				t.Fatalf("NewBarFact timestamps %+v, loader publishes at %d", fact.TS, want.Micros())
			}
		})
	}
}

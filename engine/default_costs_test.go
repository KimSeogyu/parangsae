package engine

import (
	"testing"

	"github.com/KimSeogyu/parangsae/instrument"
)

func TestDefaultConfigChargesTheDefaultCostsOfItsMarket(t *testing.T) {
	want := map[instrument.Market]instrument.CostSchedule{
		instrument.MarketKRXKOSPI:   instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		instrument.MarketKRXKOSDAQ:  instrument.DefaultKRXSchedule(instrument.MarketKRXKOSDAQ),
		instrument.MarketKRXETF:     instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		instrument.MarketUS:         instrument.DefaultUSSchedule(),
		instrument.MarketCryptoSpot: instrument.DefaultCryptoSpotSchedule(),
		instrument.MarketCryptoPerp: instrument.DefaultCryptoPerpSchedule(),
	}
	for market, costs := range want {
		name, err := instrument.FormatMarket(market)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(name, func(t *testing.T) {
			if got := DefaultConfig(market).Costs; got != costs {
				t.Fatalf("costs = %+v, want %+v", got, costs)
			}
		})
	}
}

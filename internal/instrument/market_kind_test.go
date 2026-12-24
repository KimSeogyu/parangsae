package instrument

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestMarketsOfOneKindPayTheSameSellTax(t *testing.T) {
	markets := []Market{MarketKRXKOSPI, MarketKRXKOSDAQ, MarketKRXETF, MarketUS, MarketCryptoSpot, MarketCryptoPerp}
	kinds := make(map[string]Market)
	for _, m := range markets {
		first, seen := kinds[KindOfMarket(m)]
		if !seen {
			kinds[KindOfMarket(m)] = m
			continue
		}
		for year := 2010; year <= 2027; year++ {
			date := timeline.MakeDate(year, time.July, 1)
			if got, want := KRXSellTaxBps(m, date), KRXSellTaxBps(first, date); got != want {
				t.Errorf("%s in %d: markets %d and %d pay %v and %v", KindOfMarket(m), year, first, m, want, got)
			}
		}
	}
	if len(kinds) != 5 {
		t.Errorf("kinds %v, want KOSPI and KOSDAQ together and every other market alone", kinds)
	}
}

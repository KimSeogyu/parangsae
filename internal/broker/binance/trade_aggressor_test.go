package binance

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/pit"
)

func TestSpotTradeAggressorFollowsBuyerIsMakerFlag(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame string
		want  pit.AggressorSide
	}{
		{"buyer initiated", `{"e":"trade","E":1672515782136,"s":"BNBBTC","t":12345,"p":"0.001","q":"100","T":1672515782136,"m":false,"M":true}`, pit.AggressorBuy},
		{"seller initiated", `{"e":"trade","E":1672515782136,"s":"BNBBTC","t":12345,"p":"0.001","q":"100","T":1672515782136,"m":true,"M":true}`, pit.AggressorSell},
		{"seller initiated without ignore flag", `{"e":"trade","E":1672515782136,"s":"BNBBTC","t":12345,"p":"0.001","q":"100","T":1672515782136,"m":true}`, pit.AggressorSell},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seq atomic.Uint64
			ev, err := parseWSMessage(VenueSpot, time.UnixMilli(1672515782200), &seq, []byte(tc.frame))
			if err != nil {
				t.Fatal(err)
			}
			tick, ok := ev.fact.Payload.(pit.TradeTick)
			if !ok || tick.AggressorSide != tc.want {
				t.Fatalf("want aggressor %v, got %+v", tc.want, ev.fact.Payload)
			}
		})
	}
}

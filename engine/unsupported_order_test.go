package engine_test

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type buyOnce struct{}

func (buyOnce) Name() string { return "buy_once" }

func (buyOnce) OnBar(*strategy.Context) ([]strategy.Order, error) {
	order, err := strategy.MarketBuy("SYM", 1)
	return []strategy.Order{order}, err
}

func TestRunNamesTheReasonItRefusesAnOrder(t *testing.T) {
	for name, tc := range map[string]struct {
		traded, account instrument.Market
		want            error
	}{
		"perpetual future": {instrument.MarketCryptoPerp, instrument.MarketCryptoPerp, engine.ErrPerpUnsupported},
		"other currency":   {instrument.MarketUS, instrument.MarketKRXKOSPI, engine.ErrForeignCurrency},
	} {
		t.Run(name, func(t *testing.T) {
			bar, err := strategy.NewBarFact(1, strategy.Bar{
				Date: timeline.MakeDate(2024, time.March, 4), Symbol: "SYM", Market: tc.traded,
				Open: 100, High: 100, Low: 100, Close: 100, PrevClose: 100, Volume: 1000, VerifiedRaw: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			stream, err := timeline.NewStream([]timeline.Fact{bar})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := engine.Run(stream, buyOnce{}, engine.DefaultConfig(tc.account)); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

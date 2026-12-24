package court

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/instrument"
	intcourt "github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

const thinETF = "069500"

type buyMoreThanTheDayTrades struct{}

func (buyMoreThanTheDayTrades) Name() string { return "buy_more_than_the_day_trades" }

func (buyMoreThanTheDayTrades) OnBar(*strategy.Context) ([]strategy.Order, error) {
	ord, err := strategy.MarketBuy(thinETF, 100)
	return []strategy.Order{ord}, err
}

func thinETFStream(t *testing.T, volume float64) *timeline.Stream {
	t.Helper()
	var facts []timeline.Fact
	for i, day := range []int{4, 5, 6, 7, 8} {
		f, err := strategy.NewBarFact(uint64(i+1), strategy.Bar{
			Date: timeline.MakeDate(2024, time.March, day), Symbol: thinETF, Market: instrument.MarketKRXETF,
			Open: 10_000, High: 10_000, Low: 10_000, Close: 10_000, PrevClose: 10_000, Volume: volume, VerifiedRaw: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		facts = append(facts, f)
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func TestAlphaTrackCapsKRXETFFillsUnderTheDefaultConfig(t *testing.T) {
	cfg := engine.DefaultConfig(instrument.MarketKRXETF)
	cfg.HoldoutStart = timeline.MakeDate(2025, time.January, 1)
	v, err := Judge(Request{
		HypothesisID:    "thin_etf",
		Stream:          thinETFStream(t, 50),
		StrategyFactory: func() strategy.Strategy { return buyMoreThanTheDayTrades{} },
		Config:          cfg,
		Track:           TrackAlpha,
	})
	if err != nil {
		t.Fatalf("the default config of KRX_ETF must be accepted by the alpha track: %v", err)
	}
	run, err := intcourt.DevRunOf(v)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Fills) == 0 {
		t.Fatal("the run must trade")
	}
	for _, fill := range run.Fills {
		if got := fill.Qty.Ticks() / fixed.Scale; got > 5 {
			t.Errorf("filled %d shares on %s, want at most 5 (10%% of a volume of 50)", got, fill.Date.ISO())
		}
	}
}

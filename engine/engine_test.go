package engine

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type testBuyHold struct {
	bought bool
}

func (s *testBuyHold) Name() string { return "test_buy_hold" }

func (s *testBuyHold) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	if s.bought || len(ctx.StepBars()) == 0 {
		return nil, nil
	}
	s.bought = true
	ord, err := strategy.MarketBuy("AAPL", 10)
	if err != nil {
		return nil, err
	}
	return []strategy.Order{ord}, nil
}

func TestEngineRunAndResultAccessors(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.March, 4)
	d2 := timeline.MakeDate(2024, time.March, 5)
	d3 := timeline.MakeDate(2024, time.March, 6)
	f1, err := strategy.NewBarFact(1, strategy.Bar{
		Date: d1, Symbol: "AAPL", Market: instrument.MarketUS,
		Open: 100, High: 102, Low: 99, Close: 101, PrevClose: 100, Volume: 10000, VerifiedRaw: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	f2, err := strategy.NewBarFact(2, strategy.Bar{
		Date: d2, Symbol: "AAPL", Market: instrument.MarketUS,
		Open: 102, High: 105, Low: 101, Close: 104, PrevClose: 101, Volume: 10000, VerifiedRaw: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	f3, err := strategy.NewBarFact(3, strategy.Bar{
		Date: d3, Symbol: "AAPL", Market: instrument.MarketUS,
		Open: 104, High: 108, Low: 103, Close: 107, PrevClose: 104, Volume: 10000, VerifiedRaw: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := timeline.NewStream([]timeline.Fact{f1, f2, f3})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig(instrument.MarketUS)
	res, err := Run(stream, &testBuyHold{}, cfg)
	if err != nil {
		t.Fatalf("engine.Run: %v", err)
	}
	if err := res.ConservationErr(); err != nil {
		t.Fatalf("conservation err: %v", err)
	}
	eq, err := res.FinalEquity()
	if err != nil || eq.Ticks() <= cfg.InitialCash.Ticks() {
		t.Fatalf("FinalEquity = %v (%v), want > %v", eq, err, cfg.InitialCash)
	}
	if len(res.EquityCurve()) != 3 || len(res.Fills()) != 1 || len(res.RejectedOrders()) != 0 || len(res.TradePnLs()) == 0 {
		t.Fatalf("unexpected result counts: curve=%d fills=%d rej=%d trades=%d",
			len(res.EquityCurve()), len(res.Fills()), len(res.RejectedOrders()), len(res.TradePnLs()))
	}
	if res.InternalResult() == nil {
		t.Fatal("InternalResult nil")
	}
}

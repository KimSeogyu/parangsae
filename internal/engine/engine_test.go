package engine

import (
	"errors"
	"testing"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type simpleEventStrat struct {
	bought bool
	sold   bool
}

func (s *simpleEventStrat) Name() string { return "simple_event" }

func (s *simpleEventStrat) OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error) {
	discs := ctx.ActiveDisclosures()
	if !s.bought && len(discs) > 0 {
		s.bought = true
		q, _ := fixed.QtyFromInt(100)
		return []execution.OrderRequest{{
			ClientOrderID: "buy-1",
			Symbol:        "005930",
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           q,
		}}, nil
	}
	if s.bought && !s.sold && ctx.Date().Int() >= 20240307 {
		s.sold = true
		q, _ := fixed.QtyFromInt(100)
		return []execution.OrderRequest{{
			ClientOrderID: "sell-1",
			Symbol:        "005930",
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           q,
		}}, nil
	}
	return nil, nil
}

func TestEngineBitemporalExecutionAndHoldoutSeal(t *testing.T) {
	mkBar := func(y int, m time.Month, d int, px int64) timeline.Fact {
		dt := timeline.MakeDate(y, m, d)
		p, _ := fixed.PriceFromInt(px)
		vol, _ := fixed.QtyFromInt(10_000)
		return timeline.Fact{
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(dt.KSTMarketCloseMicros()),
				Available: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
			},
			Symbol: "005930",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date:        dt,
				Symbol:      "005930",
				Market:      instrument.MarketKRXKOSPI,
				RawOpen:     p,
				RawHigh:     p,
				RawLow:      p,
				RawClose:    p,
				PrevClose:   p,
				AdjClose:    p,
				Volume:      vol,
				VerifiedRaw: true,
			},
		}
	}
	d1 := timeline.MakeDate(2024, time.March, 5)
	stream := timeline.NewStream([]timeline.Fact{
		mkBar(2024, time.March, 5, 10_000),
		{
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(d1.KSTMarketCloseMicros()),
				Available: timeline.NewAvailableTs(d1.KSTMarketCloseMicros()),
			},
			Seq:    2,
			Symbol: "005930",
			Kind:   timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo:     "20240305000001",
				StockCode:   "005930",
				EventTs:     timeline.NewEventTs(d1.KSTMarketCloseMicros()),
				AvailableTs: timeline.NewAvailableTs(d1.KSTMarketCloseMicros()),
			},
		},
		mkBar(2024, time.March, 6, 10_000),
		mkBar(2024, time.March, 7, 10_500),
		mkBar(2024, time.March, 8, 10_500),
		mkBar(2025, time.January, 2, 12_000),
	})

	initCash, _ := fixed.CashFromInt(5_000_000)
	cfg := RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(350),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
		AllowHoldout:    false,
	}
	res, err := Run(stream, &simpleEventStrat{}, cfg)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(res.Fills) != 2 {
		t.Fatalf("expected 2 fills (buy next open + sell next open), got %d", len(res.Fills))
	}
	if res.Fills[0].Date.ISO() != "2024-03-06" || res.Fills[1].Date.ISO() != "2024-03-08" {
		t.Fatalf("unexpected fill dates: %s, %s", res.Fills[0].Date.ISO(), res.Fills[1].Date.ISO())
	}
	for _, pt := range res.EquityCurve {
		if !pt.Date.Before(cfg.HoldoutStart) {
			t.Fatalf("holdout leaked into dev equity curve: %s", pt.Date.ISO())
		}
	}

	cfgBadUnlock := cfg
	cfgBadUnlock.AllowHoldout = true
	if _, err := Run(stream, &simpleEventStrat{}, cfgBadUnlock); !errors.Is(err, ErrHoldoutSealed) {
		t.Fatalf("expected ErrHoldoutSealed without token, got %v", err)
	}

	tok, err := NewHoldoutUnlockToken("sha256-prereg-fixed", "H1")
	if err != nil {
		t.Fatal(err)
	}
	cfgUnlock := cfg
	cfgUnlock.AllowHoldout = true
	cfgUnlock.UnlockToken = tok
	if _, err := Run(stream, &simpleEventStrat{}, cfgUnlock); err != nil {
		t.Fatalf("single-use holdout unlock failed: %v", err)
	}
	if _, err := Run(stream, &simpleEventStrat{}, cfgUnlock); !errors.Is(err, ErrHoldoutTokenUsed) {
		t.Fatalf("expected ErrHoldoutTokenUsed on second open, got %v", err)
	}
}

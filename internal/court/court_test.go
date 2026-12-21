package court

import (
	"strings"
	"testing"
	"time"

	"parangsae/internal/engine"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type multiTradeStrat struct {
	held bool
	seq  int
}

func (s *multiTradeStrat) Name() string { return "multi_trade_event" }

func (s *multiTradeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	discs := ctx.ActiveDisclosures()
	d := ctx.Date()
	if !s.held && len(discs) > s.seq {
		s.held = true
		s.seq = len(discs)
		q, _ := fixed.QtyFromInt(100)
		return []execution.OrderRequest{{
			ClientOrderID: "buy-" + d.Compact(),
			Symbol:        "005930",
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           q,
		}}, nil
	}
	if s.held {
		b, ok := ctx.LatestBar("005930")
		if ok && b.RawClose.Ticks() >= 11_000*fixed.Scale {
			s.held = false
			q, _ := fixed.QtyFromInt(100)
			return []execution.OrderRequest{{
				ClientOrderID: "sell-" + d.Compact(),
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideSell,
				Type:          execution.OrderMarket,
				Qty:           q,
			}}, nil
		}
	}
	return nil, nil
}

func buildSyntheticEdgeStream(startYear int) *timeline.Stream {
	var facts []timeline.Fact
	seq := uint64(1)
	mkBar := func(d timeline.Date, px int64) {
		p, _ := fixed.PriceFromInt(px)
		vol, _ := fixed.QtyFromInt(50_000)
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
		}
		facts = append(facts, timeline.Fact{
			TS: ts, Seq: seq, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				RawOpen: p, RawHigh: p, RawLow: p, RawClose: p, PrevClose: p, AdjClose: p,
				Volume: vol, VerifiedRaw: true,
			},
		})
		seq++
	}
	mkDisc := func(d timeline.Date, id string) {
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
		}
		facts = append(facts, timeline.Fact{
			TS: ts, Seq: seq, Symbol: "005930", Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{RceptNo: id, StockCode: "005930", EventTs: ts.Event, AvailableTs: ts.Available},
		})
		seq++
	}

	base := timeline.MakeDate(startYear, time.March, 4)
	prices := []int64{
		10_000, 10_000, 10_000, 11_500, 11_500, 11_500,
		10_000, 10_000, 10_000, 11_500, 11_500, 11_500,
		10_000, 10_000, 10_000, 11_500, 11_500, 11_500,
	}
	cur := base
	for i, px := range prices {
		for !instrument.IsKRXTradingDay(cur) {
			cur = cur.AddDays(1)
		}
		mkBar(cur, px)
		if i == 0 || i == 6 || i == 12 {
			mkDisc(cur, "RCEPT-"+cur.Compact())
		}
		cur = cur.AddDays(1)
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		panic(err)
	}
	return s
}

func TestCourtFourPropositionsDevAndHoldout(t *testing.T) {
	devStream := buildSyntheticEdgeStream(2024)
	holdStream := buildSyntheticEdgeStream(2025)
	initCash, _ := fixed.CashFromInt(5_000_000)
	cfg := engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(350),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	}

	devOnly, err := Judge(TrialRequest{
		HypothesisID:      "H1_EVENT",
		PreregSHA256:      "deadbeef12345678",
		CumulativeTrialsM: 1,
		Stream:            devStream,
		StrategyFactory:   func() engine.Strategy { return &multiTradeStrat{} },
		Config:            cfg,
	})
	if err != nil {
		t.Fatalf("dev Judge error: %v", err)
	}
	if devOnly.Status != StatusRefuted || !devOnly.Propositions[0].Passed || !devOnly.Propositions[1].Passed || !devOnly.Propositions[2].Passed || devOnly.Propositions[3].Passed {
		t.Fatalf("dev-only must pass P1..P3 and keep P4 FALSE until holdout:\n%s", FormatVerdict(devOnly))
	}

	tok, err := engine.NewHoldoutUnlockToken("deadbeef12345678", "H1_EVENT")
	if err != nil {
		t.Fatal(err)
	}
	full, err := Judge(TrialRequest{
		HypothesisID:      "H1_EVENT",
		PreregSHA256:      "deadbeef12345678",
		CumulativeTrialsM: 1,
		Stream:            devStream,
		StrategyFactory:   func() engine.Strategy { return &multiTradeStrat{} },
		Config:            cfg,
		HoldoutStream:     holdStream,
		HoldoutToken:      tok,
	})
	if err != nil {
		t.Fatalf("holdout Judge error: %v", err)
	}
	if full.Status != StatusProvenValid {
		t.Fatalf("expected PROVEN_VALID with holdout:\n%s", FormatVerdict(full))
	}
	if !strings.Contains(FormatVerdict(full), "VERDICT: PROVEN_VALID") {
		t.Fatalf("unexpected formatted verdict")
	}
}

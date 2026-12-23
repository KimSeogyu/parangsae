package engine_test

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type bookStepStrat struct {
	name string
	fn   func(ctx *engine.CausalContext, step int) ([]execution.OrderRequest, error)
	step int
}

func (s *bookStepStrat) Name() string { return s.name }
func (s *bookStepStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	cur := s.step
	s.step++
	return s.fn(ctx, cur)
}

func mustPx(t *testing.T, v int64) fixed.Price {
	t.Helper()
	p, err := fixed.PriceFromInt(v)
	if err != nil {
		t.Fatalf("PriceFromInt(%d): %v", v, err)
	}
	return p
}

func mustQtyInt(t *testing.T, v int64) fixed.Qty {
	t.Helper()
	q, err := fixed.QtyFromInt(v)
	if err != nil {
		t.Fatalf("QtyFromInt(%d): %v", v, err)
	}
	return q
}

func mustCashInt(t *testing.T, v int64) fixed.Cash {
	t.Helper()
	c, err := fixed.CashFromInt(v)
	if err != nil {
		t.Fatalf("CashFromInt(%d): %v", v, err)
	}
	return c
}

func bookTS(us timeline.UtcMicros) timeline.Timestamps {
	return timeline.Timestamps{
		Event:     timeline.NewEventTs(us),
		Available: timeline.NewAvailableTs(us),
		Received:  timeline.NewReceivedTs(us),
	}
}

func usBookCfg(t *testing.T, delay int) engine.RunConfig {
	t.Helper()
	return engine.RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   mustCashInt(t, 100_000),
		Costs:         instrument.CostSchedule{Explicit: true, Market: instrument.MarketUS, BuyFeeBps: fixed.NewBps(10), SellFeeBps: fixed.NewBps(10), SlippageBps: fixed.NewBps(5)},
		FillDelayBars: delay,
		Accounting:    ledger.AccountingFIFO,
	}
}

func TestL2BookSnapshotDeltaSequenceAndCloneIsolation(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	t1 := t0 + 1_000_000
	t2 := t0 + 2_000_000

	var seenSeqs []uint64
	var seenBids, seenAsks [][]pit.BookLevel
	facts := []timeline.Fact{
		{
			TS: bookTS(t0), Seq: 1, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 10, TimestampUs: t0,
				Bids: []pit.BookLevel{{Price: mustPx(t, 99), Qty: mustQtyInt(t, 5)}, {Price: mustPx(t, 100), Qty: mustQtyInt(t, 10)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 102), Qty: mustQtyInt(t, 8)}, {Price: mustPx(t, 101), Qty: mustQtyInt(t, 4)}},
			},
		},
		{
			TS: bookTS(t1), Seq: 2, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: false, Sequence: 11, TimestampUs: t1,
				Bids: []pit.BookLevel{{Price: mustPx(t, 100), Qty: fixed.Qty{}}, {Price: mustPx(t, 98), Qty: mustQtyInt(t, 7)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 101), Qty: mustQtyInt(t, 9)}},
			},
		},
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	strat := &bookStepStrat{
		name: "inspect",
		fn: func(ctx *engine.CausalContext, _ int) ([]execution.OrderRequest, error) {
			ob, ok := ctx.OrderBook("AAPL")
			if !ok {
				t.Fatalf("expected OrderBook(AAPL)")
			}
			seenSeqs = append(seenSeqs, ob.Sequence)
			seenBids = append(seenBids, append([]pit.BookLevel(nil), ob.Bids...))
			seenAsks = append(seenAsks, append([]pit.BookLevel(nil), ob.Asks...))
			if len(ob.Bids) > 0 {
				ob.Bids[0].Price = mustPx(t, 1)
			}
			ob2, _ := ctx.OrderBook("AAPL")
			if ob2.Bids[0].Price == mustPx(t, 1) {
				t.Fatalf("OrderBook mutated engine state")
			}
			return nil, nil
		},
	}
	res, err := engine.Run(stream, strat, usBookCfg(t, 1))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(seenSeqs) != 2 || seenSeqs[0] != 10 || seenSeqs[1] != 11 {
		t.Fatalf("unexpected sequences: %v", seenSeqs)
	}
	if seenBids[0][0].Price != mustPx(t, 100) || seenAsks[0][0].Price != mustPx(t, 101) {
		t.Fatalf("snapshot not sorted bids desc / asks asc: bids=%v asks=%v", seenBids[0], seenAsks[0])
	}
	if len(seenBids[1]) != 2 || seenBids[1][0].Price != mustPx(t, 99) || seenBids[1][1].Price != mustPx(t, 98) {
		t.Fatalf("delta delete/insert failed: bids=%v", seenBids[1])
	}
	if seenAsks[1][0].Qty != mustQtyInt(t, 9) {
		t.Fatalf("delta update qty failed: asks=%v", seenAsks[1])
	}
	if !res.VerifiedMarks["AAPL"] || res.Marks["AAPL"] != mustPx(t, 100) {
		t.Fatalf("expected midpoint mark 100 (99+101)/2, got %v verified=%v", res.Marks["AAPL"], res.VerifiedMarks["AAPL"])
	}

	staleStream, _ := timeline.NewStream([]timeline.Fact{
		facts[0],
		{
			TS: bookTS(t2), Seq: 3, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: false, Sequence: 9, TimestampUs: t2,
				Asks: []pit.BookLevel{{Price: mustPx(t, 101), Qty: mustQtyInt(t, 1)}},
			},
		},
	})
	if _, err := engine.Run(staleStream, &bookStepStrat{name: "noop", fn: func(*engine.CausalContext, int) ([]execution.OrderRequest, error) { return nil, nil }}, usBookCfg(t, 1)); !errors.Is(err, engine.ErrStaleBookSequence) {
		t.Fatalf("expected ErrStaleBookSequence, got %v", err)
	}

	deltaFirst, _ := timeline.NewStream([]timeline.Fact{facts[1]})
	if _, err := engine.Run(deltaFirst, &bookStepStrat{name: "noop", fn: func(*engine.CausalContext, int) ([]execution.OrderRequest, error) { return nil, nil }}, usBookCfg(t, 1)); !errors.Is(err, engine.ErrMissingBookSnapshot) {
		t.Fatalf("expected ErrMissingBookSnapshot, got %v", err)
	}
}

func TestL2BookWalkingMarketLimitFOKIOCAndTIFDay(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	t1 := t0 + 1_000_000
	t2 := t0 + 2_000_000
	t3 := t0 + 3_000_000

	stream, err := timeline.NewStream([]timeline.Fact{
		{
			TS: bookTS(t0), Seq: 1, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 1, TimestampUs: t0,
				Bids: []pit.BookLevel{{Price: mustPx(t, 99), Qty: mustQtyInt(t, 20)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 100), Qty: mustQtyInt(t, 5)}, {Price: mustPx(t, 102), Qty: mustQtyInt(t, 5)}},
			},
		},
		{
			TS: bookTS(t1), Seq: 2, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 2, TimestampUs: t1,
				Bids: []pit.BookLevel{{Price: mustPx(t, 99), Qty: mustQtyInt(t, 20)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 100), Qty: mustQtyInt(t, 5)}, {Price: mustPx(t, 102), Qty: mustQtyInt(t, 5)}},
			},
		},
		{
			TS: bookTS(t2), Seq: 3, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 3, TimestampUs: t2,
				Bids: []pit.BookLevel{{Price: mustPx(t, 101), Qty: mustQtyInt(t, 10)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 101), Qty: mustQtyInt(t, 4)}},
			},
		},
		{
			TS: bookTS(t3), Seq: 4, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 4, TimestampUs: t3,
				Bids: []pit.BookLevel{{Price: mustPx(t, 101), Qty: mustQtyInt(t, 10)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 101), Qty: mustQtyInt(t, 4)}},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}

	strat := &bookStepStrat{
		name: "book-walk",
		fn: func(ctx *engine.CausalContext, step int) ([]execution.OrderRequest, error) {
			switch step {
			case 0:
				return []execution.OrderRequest{
					{ClientOrderID: "1-fok-fail", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFFOK, Qty: mustQtyInt(t, 6), LimitPrice: mustPx(t, 100)},
					{ClientOrderID: "2-ioc-part", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFIOC, Qty: mustQtyInt(t, 7), LimitPrice: mustPx(t, 100)},
					{ClientOrderID: "3-day-walk", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFDay, Qty: mustQtyInt(t, 8), LimitPrice: mustPx(t, 102)},
				}, nil
			case 2:
				return []execution.OrderRequest{
					{ClientOrderID: "mkt-sell", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: mustQtyInt(t, 5), ReduceOnly: true},
				}, nil
			}
			return nil, nil
		},
	}

	res, err := engine.Run(stream, strat, usBookCfg(t, 1))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ConservationErr != nil {
		t.Fatalf("ConservationErr: %v", res.ConservationErr)
	}
	if len(res.RejectedOrders) < 2 {
		t.Fatalf("expected FOK reject and IOC remainder cancel, got %+v", res.RejectedOrders)
	}
	var gotFOK, gotIOC bool
	for _, r := range res.RejectedOrders {
		if r.ClientOrderID == "1-fok-fail" && r.Reason == "fok_insufficient_depth" {
			gotFOK = true
		}
		if r.ClientOrderID == "2-ioc-part" && r.Reason == "ioc_remainder_canceled" {
			gotIOC = true
		}
		if r.Reason == "expired_missing_bar" {
			t.Fatalf("unexpected expired_missing_bar on L2 stream: %+v", r)
		}
	}
	if !gotFOK || !gotIOC {
		t.Fatalf("missing expected rejections: gotFOK=%v gotIOC=%v rejected=%+v", gotFOK, gotIOC, res.RejectedOrders)
	}
	if len(res.Fills) != 4 {
		t.Fatalf("expected 4 fills (ioc 5@100, day 5@102 + rem 3@101, sell 5@101), got %d: %+v", len(res.Fills), res.Fills)
	}
	if res.Fills[0].Price != mustPx(t, 100) || res.Fills[0].Qty != mustQtyInt(t, 5) {
		t.Fatalf("unexpected fill[0]: %+v", res.Fills[0])
	}
	if res.Fills[1].Price != mustPx(t, 102) || res.Fills[1].Qty != mustQtyInt(t, 5) {
		t.Fatalf("unexpected fill[1] (intra-step depth tracking must avoid double-spend at 100): %+v", res.Fills[1])
	}
	if res.Fills[2].Price != mustPx(t, 101) || res.Fills[2].Qty != mustQtyInt(t, 3) {
		t.Fatalf("unexpected fill[2] (TIFDay remainder working at t2): %+v", res.Fills[2])
	}
	if res.Fills[3].Price != mustPx(t, 101) || res.Fills[3].Qty != mustQtyInt(t, 5) || res.Fills[3].Side != ledger.SideSell {
		t.Fatalf("unexpected fill[3]: %+v", res.Fills[3])
	}
	if !res.AllFillsVerifiedRaw || !res.VerifiedMarks["AAPL"] {
		t.Fatalf("expected verified raw fills and terminal mark")
	}
}

func TestQuoteL1FallbackAndTradeTickMarksAndDelay(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	t1 := t0 + 1_000_000
	t2 := t0 + 2_000_000

	stream, err := timeline.NewStream([]timeline.Fact{
		{
			TS: bookTS(t0), Seq: 1, Symbol: "MSFT", Kind: timeline.FactQuoteL1,
			Payload: pit.QuoteL1{Symbol: "MSFT", Market: instrument.MarketUS, BidPrice: mustPx(t, 200), BidQty: mustQtyInt(t, 10), AskPrice: mustPx(t, 202), AskQty: mustQtyInt(t, 10), TimestampUs: t0},
		},
		{
			TS: bookTS(t1), Seq: 2, Symbol: "MSFT", Kind: timeline.FactQuoteL1,
			Payload: pit.QuoteL1{Symbol: "MSFT", Market: instrument.MarketUS, BidPrice: mustPx(t, 204), BidQty: mustQtyInt(t, 10), AskPrice: mustPx(t, 206), AskQty: mustQtyInt(t, 10), TimestampUs: t1},
		},
		{
			TS: bookTS(t2), Seq: 3, Symbol: "MSFT", Kind: timeline.FactTradeTick,
			Payload: pit.TradeTick{Symbol: "MSFT", Market: instrument.MarketUS, Price: mustPx(t, 210), Qty: mustQtyInt(t, 5), AggressorSide: pit.AggressorBuy, TradeID: "tr1", TimestampUs: t2},
		},
	})
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	strat := func() engine.Strategy {
		return &bookStepStrat{
			name: "l1-delay",
			fn: func(ctx *engine.CausalContext, step int) ([]execution.OrderRequest, error) {
				if step == 0 {
					return []execution.OrderRequest{{
						ClientOrderID: "fok-l1", Symbol: "MSFT", Market: instrument.MarketUS,
						Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFFOK, Qty: mustQtyInt(t, 5),
					}}, nil
				}
				return nil, nil
			},
		}
	}
	res1, err := engine.Run(stream, strat(), usBookCfg(t, 1))
	if err != nil {
		t.Fatalf("Run delay=1: %v", err)
	}
	if len(res1.Fills) != 1 || res1.Fills[0].Price != mustPx(t, 206) {
		t.Fatalf("expected delay=1 fill at t1 ask 206, got %+v", res1.Fills)
	}
	if res1.Marks["MSFT"] != mustPx(t, 210) || !res1.VerifiedMarks["MSFT"] {
		t.Fatalf("expected terminal TradeTick mark 210, got %v verified=%v", res1.Marks["MSFT"], res1.VerifiedMarks["MSFT"])
	}

	res2, err := engine.Run(stream, strat(), usBookCfg(t, 2))
	if err != nil {
		t.Fatalf("Run delay=2: %v", err)
	}
	if len(res2.Fills) != 1 || res2.Fills[0].Price != mustPx(t, 206) || res2.FillDecisionTimes[0].Micros() != t2 {
		t.Fatalf("expected delay=2 fill at t2 decision time, got fills=%+v times=%+v", res2.Fills, res2.FillDecisionTimes)
	}
}

func TestCrossedL2DeltaRejected(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	t1 := t0 + 1_000_000
	stream, err := timeline.NewStream([]timeline.Fact{
		{
			TS: bookTS(t0), Seq: 1, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 1, TimestampUs: t0,
				Bids: []pit.BookLevel{{Price: mustPx(t, 100), Qty: mustQtyInt(t, 10)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 101), Qty: mustQtyInt(t, 10)}},
			},
		},
		{
			TS: bookTS(t1), Seq: 2, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: false, Sequence: 2, TimestampUs: t1,
				Bids: []pit.BookLevel{{Price: mustPx(t, 102), Qty: mustQtyInt(t, 5)}},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	noop := &bookStepStrat{name: "noop", fn: func(*engine.CausalContext, int) ([]execution.OrderRequest, error) { return nil, nil }}
	if _, err := engine.Run(stream, noop, usBookCfg(t, 1)); !errors.Is(err, pit.ErrInvalidOrderBookL2) {
		t.Fatalf("expected pit.ErrInvalidOrderBookL2 for crossed delta, got %v", err)
	}
}

func TestTIFFOKMultiSliceShortMarginRejectsAtomically(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.January, 2)
	t0 := d1.USMarketOpenMicros()
	t1 := t0 + 1_000_000
	stream, err := timeline.NewStream([]timeline.Fact{
		{
			TS: bookTS(t0), Seq: 1, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 1, TimestampUs: t0,
				Bids: []pit.BookLevel{{Price: mustPx(t, 100), Qty: mustQtyInt(t, 5)}, {Price: mustPx(t, 99), Qty: mustQtyInt(t, 6)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 101), Qty: mustQtyInt(t, 10)}},
			},
		},
		{
			TS: bookTS(t1), Seq: 2, Symbol: "AAPL", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "AAPL", Market: instrument.MarketUS, IsSnapshot: true, Sequence: 2, TimestampUs: t1,
				Bids: []pit.BookLevel{{Price: mustPx(t, 100), Qty: mustQtyInt(t, 5)}, {Price: mustPx(t, 99), Qty: mustQtyInt(t, 6)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 101), Qty: mustQtyInt(t, 10)}},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	cfg := usBookCfg(t, 1)
	cfg.InitialCash = mustCashInt(t, 1_000)
	cfg.AllowShort = true
	cfg.ShortCollateralBps = fixed.NewBps(10500)
	strat := &bookStepStrat{
		name: "fok-short-margin",
		fn: func(_ *engine.CausalContext, step int) ([]execution.OrderRequest, error) {
			if step == 0 {
				return []execution.OrderRequest{
					{ClientOrderID: "1-fok-short", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFFOK, Qty: mustQtyInt(t, 11), LocateID: "loc-1"},
					{ClientOrderID: "2-day-short", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFDay, Qty: mustQtyInt(t, 1), LocateID: "loc-1"},
				}, nil
			}
			return nil, nil
		},
	}
	res, err := engine.Run(stream, strat, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.RejectedOrders) != 1 || res.RejectedOrders[0].ClientOrderID != "1-fok-short" || res.RejectedOrders[0].Reason != ledger.ErrInsufficientMargin.Error() {
		t.Fatalf("expected 1-fok-short rejected with ErrInsufficientMargin, got %+v", res.RejectedOrders)
	}
	if len(res.Fills) != 1 || res.Fills[0].Qty != mustQtyInt(t, 1) || res.Fills[0].Price != mustPx(t, 100) {
		t.Fatalf("expected 0 fills from 1-fok-short and 1 fill @ 100 from 2-day-short (no consumed depth), got %+v", res.Fills)
	}
}

func TestCryptoL2BookUTCDateAndT0Settlement(t *testing.T) {
	t0 := timeline.UtcMicros(time.Date(2024, time.January, 6, 23, 0, 0, 0, time.UTC).UnixMicro())
	t1 := t0 + 1_000_000
	t2 := t0 + 2_000_000
	wantDate := timeline.MakeDate(2024, time.January, 6)
	stream, err := timeline.NewStream([]timeline.Fact{
		{
			TS: bookTS(t0), Seq: 1, Symbol: "BTCUSDT", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, IsSnapshot: true, Sequence: 1, TimestampUs: t0,
				Bids: []pit.BookLevel{{Price: mustPx(t, 44000), Qty: mustQtyInt(t, 5)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 44010), Qty: mustQtyInt(t, 5)}},
			},
		},
		{
			TS: bookTS(t1), Seq: 2, Symbol: "BTCUSDT", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, IsSnapshot: true, Sequence: 2, TimestampUs: t1,
				Bids: []pit.BookLevel{{Price: mustPx(t, 44000), Qty: mustQtyInt(t, 5)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 44010), Qty: mustQtyInt(t, 5)}},
			},
		},
		{
			TS: bookTS(t2), Seq: 3, Symbol: "BTCUSDT", Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, IsSnapshot: true, Sequence: 3, TimestampUs: t2,
				Bids: []pit.BookLevel{{Price: mustPx(t, 44020), Qty: mustQtyInt(t, 5)}},
				Asks: []pit.BookLevel{{Price: mustPx(t, 44030), Qty: mustQtyInt(t, 5)}},
			},
		},
	})
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	cfg := engine.RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   mustCashInt(t, 100_000),
		Costs:         instrument.DefaultCryptoSpotSchedule(),
		FillDelayBars: 1,
		Accounting:    ledger.AccountingFIFO,
	}
	strat := &bookStepStrat{
		name: "crypto-t0",
		fn: func(_ *engine.CausalContext, step int) ([]execution.OrderRequest, error) {
			switch step {
			case 0:
				return []execution.OrderRequest{{
					ClientOrderID: "buy-btc", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot,
					Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFIOC, Qty: mustQtyInt(t, 1),
				}}, nil
			case 1:
				return []execution.OrderRequest{{
					ClientOrderID: "sell-btc", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot,
					Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFIOC, Qty: mustQtyInt(t, 1), ReduceOnly: true,
				}}, nil
			}
			return nil, nil
		},
	}
	res, err := engine.Run(stream, strat, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Fills) != 2 {
		t.Fatalf("expected 2 fills, got %d", len(res.Fills))
	}
	sell := res.Fills[1]
	if sell.Date != wantDate || sell.SettleDate != wantDate {
		t.Fatalf("expected crypto UTC date %s and T+0 SettleDate %s, got Date=%s SettleDate=%s", wantDate.ISO(), wantDate.ISO(), sell.Date.ISO(), sell.SettleDate.ISO())
	}
}

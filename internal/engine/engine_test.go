package engine

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type funcStrat struct {
	name string
	fn   func(ctx *CausalContext) ([]execution.OrderRequest, error)
}

func (s *funcStrat) Name() string {
	if s.name == "" {
		return "func_strat"
	}
	return s.name
}

func (s *funcStrat) OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error) {
	return s.fn(ctx)
}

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

func mkTestKRXBarFact(seq uint64, dt timeline.Date, sym string, mkt instrument.Market, o, h, l, c, prev int64) timeline.Fact {
	po, _ := fixed.PriceFromInt(o)
	ph, _ := fixed.PriceFromInt(h)
	pl, _ := fixed.PriceFromInt(l)
	pc, _ := fixed.PriceFromInt(c)
	pp, _ := fixed.PriceFromInt(prev)
	vol, _ := fixed.QtyFromInt(10_000)
	return timeline.Fact{
		TS: timeline.Timestamps{
			Event:     timeline.NewEventTs(dt.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
		},
		Seq:    seq,
		Symbol: sym,
		Kind:   timeline.FactBar,
		Payload: pit.MarketBar{
			Date:        dt,
			Symbol:      sym,
			Market:      mkt,
			RawOpen:     po,
			RawHigh:     ph,
			RawLow:      pl,
			RawClose:    pc,
			PrevClose:   pp,
			AdjClose:    pc,
			Volume:      vol,
			VerifiedRaw: true,
		},
	}
}

func mustStream(t testing.TB, facts []timeline.Fact) *timeline.Stream {
	t.Helper()
	s, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	return s
}

func TestEngineBitemporalExecutionAndHoldoutSeal(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.March, 5)
	stream := mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, timeline.MakeDate(2024, time.March, 5), "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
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
		mkTestKRXBarFact(3, timeline.MakeDate(2024, time.March, 6), "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(4, timeline.MakeDate(2024, time.March, 7), "005930", instrument.MarketKRXKOSPI, 10_500, 10_500, 10_500, 10_500, 10_000),
		mkTestKRXBarFact(5, timeline.MakeDate(2024, time.March, 8), "005930", instrument.MarketKRXKOSPI, 10_500, 10_500, 10_500, 10_500, 10_500),
		mkTestKRXBarFact(6, timeline.MakeDate(2025, time.January, 2), "005930", instrument.MarketKRXKOSPI, 12_000, 12_000, 12_000, 12_000, 10_500),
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
	if len(res.Fills) != 2 || len(res.FillDecisionTimes) != 2 || !res.AllFillsVerifiedRaw {
		t.Fatalf("expected 2 verified fills, got fills=%d times=%d verified=%v", len(res.Fills), len(res.FillDecisionTimes), res.AllFillsVerifiedRaw)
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
	if _, err := tok.OpenSession("wrong-sha", "H1"); !errors.Is(err, ErrHoldoutTokenMismatch) {
		t.Fatalf("expected ErrHoldoutTokenMismatch, got %v", err)
	}
	sess, err := tok.OpenSession("sha256-prereg-fixed", "H1")
	if err != nil {
		t.Fatalf("OpenSession failed: %v", err)
	}
	if _, err := tok.OpenSession("sha256-prereg-fixed", "H1"); !errors.Is(err, ErrHoldoutTokenUsed) {
		t.Fatalf("expected ErrHoldoutTokenUsed on second OpenSession, got %v", err)
	}

	cfgSess := cfg
	cfgSess.AllowHoldout = true
	cfgSess.HoldoutSession = sess
	holdRes1, err := Run(stream, &simpleEventStrat{}, cfgSess)
	if err != nil {
		t.Fatalf("holdout session run 1 failed: %v", err)
	}
	if len(holdRes1.EquityCurve) != 1 || holdRes1.EquityCurve[0].Date.ISO() != "2025-01-02" {
		t.Fatalf("expected holdout run to filter >= HoldoutStart, got %+v", holdRes1.EquityCurve)
	}
	if _, err := Run(stream, &simpleEventStrat{}, cfgSess); err != nil {
		t.Fatalf("holdout session run 2 while open failed: %v", err)
	}
	sess.Close()
	if _, err := Run(stream, &simpleEventStrat{}, cfgSess); !errors.Is(err, ErrHoldoutTokenUsed) {
		t.Fatalf("expected ErrHoldoutTokenUsed after sess.Close(), got %v", err)
	}
}

func TestIntradayDisclosureExecutesNextDayOpenAndSetsCurDate(t *testing.T) {
	kst := time.FixedZone("KST", 9*3600)
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)

	preMarketTs := timeline.UtcMicros(time.Date(2024, time.May, 2, 8, 0, 0, 0, kst).UnixMicro())
	intradayTs := timeline.UtcMicros(time.Date(2024, time.May, 2, 10, 0, 0, 0, kst).UnixMicro())

	stream := mustStream(t, []timeline.Fact{
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(preMarketTs), Available: timeline.NewAvailableTs(preMarketTs)},
			Seq:    1,
			Symbol: "000660",
			Kind:   timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo:     "20240502000001",
				StockCode:   "000660",
				EventTs:     timeline.NewEventTs(preMarketTs),
				AvailableTs: timeline.NewAvailableTs(preMarketTs),
			},
		},
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(intradayTs), Available: timeline.NewAvailableTs(intradayTs)},
			Seq:    2,
			Symbol: "005930",
			Kind:   timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo:     "20240502000002",
				StockCode:   "005930",
				EventTs:     timeline.NewEventTs(intradayTs),
				AvailableTs: timeline.NewAvailableTs(intradayTs),
			},
		},
		mkTestKRXBarFact(3, d1, "000660", instrument.MarketKRXKOSPI, 100_000, 102_000, 99_000, 101_000, 100_000),
		mkTestKRXBarFact(4, d1, "005930", instrument.MarketKRXKOSPI, 70_000, 71_000, 69_000, 70_500, 70_000),
		mkTestKRXBarFact(5, d2, "000660", instrument.MarketKRXKOSPI, 102_000, 103_000, 101_000, 102_500, 101_000),
		mkTestKRXBarFact(6, d2, "005930", instrument.MarketKRXKOSPI, 75_000, 76_000, 74_000, 75_500, 70_500),
	})

	submitted := make(map[string]bool)
	var seenDates []string
	strat := &funcStrat{
		name: "intraday_check",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date().IsZero() {
				t.Fatalf("ctx.Date() must never be zero at dt=%d", ctx.DecisionTime().Micros())
			}
			seenDates = append(seenDates, ctx.Date().ISO())
			var out []execution.OrderRequest
			q, _ := fixed.QtyFromInt(10)
			for _, disc := range ctx.ActiveDisclosures() {
				if submitted[disc.RceptNo] {
					continue
				}
				submitted[disc.RceptNo] = true
				out = append(out, execution.OrderRequest{
					ClientOrderID: "buy-" + disc.StockCode,
					Symbol:        disc.StockCode,
					Market:        instrument.MarketKRXKOSPI,
					Side:          ledger.SideBuy,
					Type:          execution.OrderMarket,
					Qty:           q,
				})
			}
			return out, nil
		},
	}

	initCash, _ := fixed.CashFromInt(10_000_000)
	res, err := Run(stream, strat, RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(seenDates) != 4 || seenDates[0] != "2024-05-02" || seenDates[1] != "2024-05-02" {
		t.Fatalf("unexpected step dates: %v", seenDates)
	}
	if len(res.Fills) != 2 {
		t.Fatalf("expected 2 fills, got %d", len(res.Fills))
	}
	if res.Fills[0].Symbol != "000660" || res.Fills[0].Date.ISO() != "2024-05-02" {
		t.Fatalf("pre-market 08:00 KST order must fill on 2024-05-02 open, got %+v", res.Fills[0])
	}
	if res.Fills[1].Symbol != "005930" || res.Fills[1].Date.ISO() != "2024-05-03" {
		t.Fatalf("intraday 10:00 KST order must NOT fill retroactively on 2024-05-02 09:00 open; got %+v", res.Fills[1])
	}
}

func TestPreMarketHoldoutDisclosureBlockedFromDev(t *testing.T) {
	kst := time.FixedZone("KST", 9*3600)
	devDay := timeline.MakeDate(2024, time.December, 30)
	holdDay := timeline.MakeDate(2025, time.January, 2)
	preMarketHoldout := timeline.UtcMicros(time.Date(2025, time.January, 1, 8, 0, 0, 0, kst).UnixMicro())

	stream := mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, devDay, "005930", instrument.MarketKRXKOSPI, 70_000, 70_000, 70_000, 70_000, 70_000),
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(preMarketHoldout), Available: timeline.NewAvailableTs(preMarketHoldout)},
			Seq:    2,
			Symbol: "005930",
			Kind:   timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo:     "20250101000001",
				StockCode:   "005930",
				EventTs:     timeline.NewEventTs(preMarketHoldout),
				AvailableTs: timeline.NewAvailableTs(preMarketHoldout),
			},
		},
		mkTestKRXBarFact(3, holdDay, "005930", instrument.MarketKRXKOSPI, 72_000, 72_000, 72_000, 72_000, 70_000),
	})

	countDisclosures := func(allow bool, tok *HoldoutUnlockToken) int {
		maxDisc := 0
		strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if n := len(ctx.ActiveDisclosures()); n > maxDisc {
				maxDisc = n
			}
			return nil, nil
		}}
		initCash, _ := fixed.CashFromInt(1_000_000)
		res, err := Run(stream, strat, RunConfig{
			Mode:          execution.ModeBacktest,
			InitialCash:   initCash,
			Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
			FillDelayBars: 1,
			HoldoutStart:  timeline.MakeDate(2025, time.January, 1),
			AllowHoldout:  allow,
			UnlockToken:   tok,
		})
		if err != nil {
			t.Fatalf("Run(allow=%v) failed: %v", allow, err)
		}
		if !allow && len(res.EquityCurve) != 1 {
			t.Fatalf("expected 1 dev step, got %d", len(res.EquityCurve))
		}
		return maxDisc
	}

	if got := countDisclosures(false, nil); got != 0 {
		t.Fatalf("pre-market 2025-01-01 08:00 KST disclosure leaked into dev: %d", got)
	}
	tok, _ := NewHoldoutUnlockToken("sha-1", "H1")
	if got := countDisclosures(true, tok); got != 1 {
		t.Fatalf("expected pre-market 2025-01-01 08:00 KST disclosure in holdout, got %d", got)
	}
}

func TestLimitOrdersReduceOnlyAndPerBarMarketTax(t *testing.T) {
	var facts []timeline.Fact
	seq := uint64(1)
	start := timeline.MakeDate(2024, time.June, 3)
	var dates []timeline.Date
	cur := start
	for len(dates) < 25 {
		if instrument.IsKRXTradingDay(cur) && instrument.IsNYSETradingDay(cur) {
			dates = append(dates, cur)
		}
		cur = cur.AddDays(1)
	}

	for i, d := range dates {
		openPx := int64(10_000)
		highPx := int64(10_200)
		lowPx := int64(9_900)
		closePx := int64(10_000)
		prevPx := int64(10_000)
		isHalted := false
		switch i {
		case 1:
			openPx, highPx, lowPx, closePx = 9_700, 10_000, 9_650, 9_900
		case 2:
			openPx, highPx, lowPx, closePx = 10_100, 10_200, 9_950, 10_050
		case 3:
			openPx, highPx, lowPx, closePx = 10_000, 10_000, 10_000, 10_000
			isHalted = true
		case 4:
			openPx, highPx, lowPx, closePx = 10_500, 10_600, 10_400, 10_500
		}
		po, _ := fixed.PriceFromInt(openPx)
		ph, _ := fixed.PriceFromInt(highPx)
		pl, _ := fixed.PriceFromInt(lowPx)
		pc, _ := fixed.PriceFromInt(closePx)
		pp, _ := fixed.PriceFromInt(prevPx)
		vol, _ := fixed.QtyFromInt(10_000)
		facts = append(facts, timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(d.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros())},
			Seq:    seq,
			Symbol: "035720",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: "035720", Market: instrument.MarketKRXKOSDAQ,
				RawOpen: po, RawHigh: ph, RawLow: pl, RawClose: pc, PrevClose: pp, AdjClose: pc,
				Volume: vol, IsHalted: isHalted, VerifiedRaw: true,
			},
		})
		seq++

		usP, _ := fixed.PriceFromInt(100)
		facts = append(facts, timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(d.USMarketCloseMicros()), Available: timeline.NewAvailableTs(d.USMarketCloseMicros())},
			Seq:    seq,
			Symbol: "AAPL",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: "AAPL", Market: instrument.MarketUS,
				RawOpen: usP, RawHigh: usP, RawLow: usP, RawClose: usP, PrevClose: usP, AdjClose: usP,
				Volume: vol, VerifiedRaw: true,
			},
		})
		seq++
	}

	stream := mustStream(t, facts)
	q10, _ := fixed.QtyFromInt(10)
	q50, _ := fixed.QtyFromInt(50)
	p9900, _ := fixed.PriceFromInt(9_900)
	p9950, _ := fixed.PriceFromInt(9_950)
	p10300, _ := fixed.PriceFromInt(10_300)
	p8000, _ := fixed.PriceFromInt(8_000)
	p9000, _ := fixed.PriceFromInt(9_000)
	pOffGrid, _ := fixed.PriceFromInt(9_903)
	qFrac, _ := fixed.NewQty(fixed.Scale / 2)

	fired := make(map[string]bool)
	strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		d := ctx.Date()
		isKRXStep := ctx.DecisionTime().Micros() == d.KSTMarketCloseMicros()
		if isKRXStep && d == dates[0] && !fired["d0"] {
			fired["d0"] = true
			return []execution.OrderRequest{
				{ClientOrderID: "buy-gap-limit", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFDay, Qty: q10, LimitPrice: p9900},
				{ClientOrderID: "buy-day-unreach", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFDay, Qty: q10, LimitPrice: p9000},
				{ClientOrderID: "buy-gtc-ttl", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFGTC, Qty: q10, LimitPrice: p8000},
				{ClientOrderID: "buy-off-grid", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFDay, Qty: q10, LimitPrice: pOffGrid},
				{ClientOrderID: "ro-flat-sell", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q10, ReduceOnly: true},
				{ClientOrderID: "ro-buy-bad", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10, ReduceOnly: true},
				{ClientOrderID: "frac-krx", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qFrac},
				{ClientOrderID: "buy-gap-limit", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFDay, Qty: q10, LimitPrice: p9900},
				{ClientOrderID: "us-buy", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10},
			}, nil
		}
		if isKRXStep && d == dates[1] && !fired["d1"] {
			fired["d1"] = true
			return []execution.OrderRequest{
				{ClientOrderID: "buy-clamped-limit", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFDay, Qty: q10, LimitPrice: p9950},
				{ClientOrderID: "ro-oversized", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q50, ReduceOnly: true},
				{ClientOrderID: "us-sell", Symbol: "AAPL", Market: instrument.MarketUS, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q10, ReduceOnly: true},
			}, nil
		}
		if isKRXStep && d == dates[2] && !fired["d2"] {
			fired["d2"] = true
			q20, _ := fixed.QtyFromInt(20)
			return []execution.OrderRequest{
				{ClientOrderID: "sell-gtc-rest-halt", Symbol: "035720", Market: instrument.MarketKRXKOSDAQ, Side: ledger.SideSell, Type: execution.OrderLimit, TIF: execution.TIFGTC, Qty: q20, LimitPrice: p10300, ReduceOnly: true},
			}, nil
		}
		return nil, nil
	}}

	initCash, _ := fixed.CashFromInt(50_000_000)
	usDefaultCosts := instrument.CostSchedule{
		Explicit:    true,
		Market:      instrument.MarketUS,
		BuyFeeBps:   fixed.NewBps(2),
		SellFeeBps:  fixed.NewBps(2),
		SlippageBps: fixed.NewBps(50),
	}
	res, err := Run(stream, strat, RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         usDefaultCosts,
		FillDelayBars: 1,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if len(res.Decisions) == 0 || res.Decisions[0].Orders[0].Side != ledger.SideSell {
		t.Fatalf("CompareOrderRequests must sort SideSell before SideBuy, got %+v", res.Decisions[0].Orders[0])
	}

	fillBySymDate := make(map[string]ledger.FillEvent)
	for _, f := range res.Fills {
		fillBySymDate[f.Symbol+":"+f.Date.ISO()+":"+fmt.Sprint(f.Side)] = f
	}

	gapBuy, ok := fillBySymDate["035720:"+dates[1].ISO()+":1"]
	if !ok {
		t.Fatalf("missing gap buy fill on %s", dates[1].ISO())
	}
	wantGapSlipped, _ := fixed.ApplySlippage(mustPrice(9_700), fixed.NewBps(50), true)
	if gapBuy.Price != wantGapSlipped {
		t.Fatalf("gap buy price got %d want %d", gapBuy.Price.Ticks(), wantGapSlipped.Ticks())
	}

	clampBuy, ok := fillBySymDate["035720:"+dates[2].ISO()+":1"]
	if !ok {
		t.Fatalf("missing clamped buy fill on %s", dates[2].ISO())
	}
	if clampBuy.Price != p9950 {
		t.Fatalf("limit buy must clamp slippage at LimitPrice 9950, got %d", clampBuy.Price.Ticks())
	}

	gtcSell, ok := fillBySymDate["035720:"+dates[4].ISO()+":2"]
	if !ok {
		t.Fatalf("expected GTC sell to rest through halted bar %s and fill on %s, fills=%+v", dates[3].ISO(), dates[4].ISO(), res.Fills)
	}
	wantSellSlipped, _ := fixed.ApplySlippage(mustPrice(10_500), fixed.NewBps(50), false)
	if gtcSell.Price != wantSellSlipped {
		t.Fatalf("gap-up sell limit price got %d want %d", gtcSell.Price.Ticks(), wantSellSlipped.Ticks())
	}
	if gtcSell.Tax.Ticks() == 0 {
		t.Fatalf("expected 2024 KOSDAQ 18bps statutory sell tax even when RunConfig.Costs.Market == MarketUS")
	}
	sellNotional, _ := fixed.CalcNotional(gtcSell.Price, gtcSell.Qty)
	wantTax, _ := sellNotional.FeeCeil(fixed.NewBps(18))
	if gtcSell.Tax != wantTax {
		t.Fatalf("KOSDAQ sell tax got %d want %d", gtcSell.Tax.Ticks(), wantTax.Ticks())
	}

	usSell, ok := fillBySymDate["AAPL:"+dates[1].ISO()+":2"]
	if !ok {
		t.Fatalf("missing US sell fill on %s, fills=%+v", dates[1].ISO(), res.Fills)
	}
	if usSell.Tax.Ticks() != 0 {
		t.Fatalf("US sell tax must be 0, got %d", usSell.Tax.Ticks())
	}

	reasons := make(map[string]string)
	for _, r := range res.RejectedOrders {
		reasons[r.ClientOrderID+":"+r.Reason] = r.Reason
	}
	for _, wantKey := range []string{
		"ro-buy-bad:reduce_only_buy_forbidden",
		"frac-krx:fractional_krx_qty",
		"buy-gap-limit:duplicate_client_order_id",
		"buy-off-grid:limit_price_off_tick_grid",
		"buy-day-unreach:limit_not_reached",
		"ro-flat-sell:reduce_only_no_position",
		"ro-oversized:reduce_only_exceeds_position",
		"buy-gtc-ttl:expired_gtc_ttl",
	} {
		if _, ok := reasons[wantKey]; !ok {
			t.Fatalf("missing expected rejection %q in %+v", wantKey, res.RejectedOrders)
		}
	}
}

func mustPrice(w int64) fixed.Price {
	p, err := fixed.PriceFromInt(w)
	if err != nil {
		panic(err)
	}
	return p
}

func TestAccrueInterestBeforeSettlementAndMissingBarOrderExpiry(t *testing.T) {
	dThu := timeline.MakeDate(2024, time.June, 13)
	dFri := timeline.MakeDate(2024, time.June, 14)
	dMon := timeline.MakeDate(2024, time.June, 17)
	dTue := timeline.MakeDate(2024, time.June, 18)
	dWed := timeline.MakeDate(2024, time.June, 19)
	dThu2 := timeline.MakeDate(2024, time.June, 20)
	dFri2 := timeline.MakeDate(2024, time.June, 21)

	p5k, _ := fixed.PriceFromInt(5_000)
	stream := mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, dThu, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(2, dFri, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(3, dMon, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(4, dTue, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(dTue.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(dTue.KSTMarketCloseMicros())},
			Seq:    5,
			Symbol: "005930",
			Kind:   timeline.FactCorpAction,
			Payload: ledger.CorpAction{
				Date:              dTue,
				Symbol:            "005930",
				Kind:              ledger.CorpRightsEntitlement,
				Num:               1,
				Den:               2,
				CashPerShare:      p5k,
				EntitlementSymbol: "005930R",
			},
		},
		mkTestKRXBarFact(6, dWed, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 10_000),
		mkTestKRXBarFact(7, dThu2, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 11_000),
		mkTestKRXBarFact(8, dFri2, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 11_000),
	})

	q100, _ := fixed.QtyFromInt(100)
	q90, _ := fixed.QtyFromInt(90)
	q10, _ := fixed.QtyFromInt(10)
	var monInterest, wedInterest fixed.Cash
	var monCash, tueCash fixed.Cash
	strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		switch ctx.Date() {
		case dThu:
			return []execution.OrderRequest{
				{ClientOrderID: "buy-all", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q100},
				{ClientOrderID: "buy-vanished", Symbol: "999999", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10},
			}, nil
		case dFri:
			return []execution.OrderRequest{
				{ClientOrderID: "sell-90", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q90, ReduceOnly: true},
			}, nil
		case dMon:
			monCash = ctx.Cash()
			monInterest = ctx.Ledger().InterestEarned
		case dTue:
			tueCash = ctx.Cash()
		case dWed:
			wedInterest = ctx.Ledger().InterestEarned
		}
		return nil, nil
	}}

	initCash, _ := fixed.CashFromInt(1_010_000)
	res, err := Run(stream, strat, RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(3650),
		FillDelayBars:   1,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if res.EquityCurve[2].PendingCash.Ticks() <= 0 {
		t.Fatalf("expected positive pending T+2 receivable on Monday after sell")
	}
	wantMonToTue, _ := fixed.MulDivFloor(monCash.Ticks(), 3650*1, 10_000*365)
	wantTueToWed, _ := fixed.MulDivFloor(tueCash.Ticks(), 3650*1, 10_000*365)
	gotDeltaInterest := wedInterest.Ticks() - monInterest.Ticks()
	if gotDeltaInterest != wantMonToTue+wantTueToWed {
		t.Fatalf("expected unsettled T+2 proceeds settling Wednesday to earn 0 interest over Mon->Wed: got delta=%d want=%d",
			gotDeltaInterest, wantMonToTue+wantTueToWed)
	}

	foundExpired := false
	for _, r := range res.RejectedOrders {
		if r.ClientOrderID == "buy-vanished" && r.Reason == "expired_missing_bar" {
			foundExpired = true
		}
	}
	if !foundExpired {
		t.Fatalf("expected buy-vanished to expire with expired_missing_bar, got %+v", res.RejectedOrders)
	}
	if !res.VerifiedMarks["005930R"] || res.Marks["005930R"].Ticks() != 6_000*fixed.Scale {
		t.Fatalf("expected intrinsic mark 6000 with VerifiedMarks=true on 005930R, got mark=%d verified=%v", res.Marks["005930R"].Ticks(), res.VerifiedMarks["005930R"])
	}
}

func TestCausalContextClosedOutsideOnDecision(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	stream := mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, d1, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(2, d2, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 10_000),
	})

	var stashed *CausalContext
	panickedWithClosed := false
	strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		if stashed == nil {
			_ = ctx.Cash()
			_ = ctx.HeldSymbols()
			_ = ctx.StepFacts()
			stashed = ctx
			return nil, nil
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					if err, ok := r.(error); ok && errors.Is(err, ErrContextClosed) {
						panickedWithClosed = true
					}
				}
			}()
			_, _ = stashed.LatestBar("005930")
		}()
		return nil, nil
	}}

	initCash, _ := fixed.CashFromInt(1_000_000)
	if _, err := Run(stream, strat, RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1,
	}); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !panickedWithClosed {
		t.Fatalf("expected stashed CausalContext access on next step to panic with ErrContextClosed")
	}

	panickedAfterRun := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				if err, ok := r.(error); ok && errors.Is(err, ErrContextClosed) {
					panickedAfterRun = true
				}
			}
		}()
		_ = stashed.Cash()
	}()
	if !panickedAfterRun {
		t.Fatalf("expected stashed CausalContext.Cash() after Run to panic with ErrContextClosed")
	}
}

func TestSymbolEpisodeZeroTickIdentityAcrossSplitsDividendsRightsDelistAndOpenMTM(t *testing.T) {
	var dates []timeline.Date
	cur := timeline.MakeDate(2024, time.April, 1)
	for len(dates) < 10 {
		if instrument.IsKRXTradingDay(cur) {
			dates = append(dates, cur)
		}
		cur = cur.AddDays(1)
	}

	var facts []timeline.Fact
	seq := uint64(1)
	syms := []string{"SYM_SPLIT_SELL", "SYM_CORP", "SYM_RIGHTS", "SYM_DELIST", "SYM_OPEN"}
	for i, d := range dates {
		for _, sym := range syms {
			if sym == "SYM_DELIST" && i > 5 {
				continue
			}
			px := int64(10_000 + i*500)
			prev := int64(10_000 + max(0, i-1)*500)
			facts = append(facts, mkTestKRXBarFact(seq, d, sym, instrument.MarketKRXKOSPI, px, px+200, px-200, px, prev))
			seq++
		}
		switch i {
		case 3:
			divPx, _ := fixed.PriceFromInt(250)
			facts = append(facts, timeline.Fact{
				TS:  timeline.Timestamps{Event: timeline.NewEventTs(d.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros())},
				Seq: seq, Symbol: "SYM_CORP", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d, Symbol: "SYM_CORP", Kind: ledger.CorpCashDividend, CashPerShare: divPx},
			})
			seq++
			subPx, _ := fixed.PriceFromInt(7_000)
			facts = append(facts, timeline.Fact{
				TS:  timeline.Timestamps{Event: timeline.NewEventTs(d.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros())},
				Seq: seq, Symbol: "SYM_RIGHTS", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d, Symbol: "SYM_RIGHTS", Kind: ledger.CorpRightsEntitlement, Num: 1, Den: 2, CashPerShare: subPx, EntitlementSymbol: "SYM_RIGHTS_R"},
			})
			seq++
		case 4:
			cilPx, _ := fixed.PriceFromInt(12_000)
			facts = append(facts, timeline.Fact{
				TS:  timeline.Timestamps{Event: timeline.NewEventTs(d.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros())},
				Seq: seq, Symbol: "SYM_CORP", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d, Symbol: "SYM_CORP", Kind: ledger.CorpSplit, Num: 1, Den: 3, CashPerShare: cilPx},
			})
			seq++
		case 5:
			delistPx, _ := fixed.PriceFromInt(8_500)
			facts = append(facts, timeline.Fact{
				TS:  timeline.Timestamps{Event: timeline.NewEventTs(d.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros())},
				Seq: seq, Symbol: "SYM_DELIST", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d, Symbol: "SYM_DELIST", Kind: ledger.CorpDelist, CashPerShare: delistPx},
			})
			seq++
		case 6:
			subPx, _ := fixed.PriceFromInt(7_000)
			facts = append(facts, timeline.Fact{
				TS:  timeline.Timestamps{Event: timeline.NewEventTs(d.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros())},
				Seq: seq, Symbol: "SYM_RIGHTS", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d, Symbol: "SYM_RIGHTS", Kind: ledger.CorpRightsExercise, Num: 1, Den: 1, CashPerShare: subPx, EntitlementSymbol: "SYM_RIGHTS_R"},
			})
			seq++
			zeroPx, _ := fixed.NewPrice(0)
			facts = append(facts, timeline.Fact{
				TS:  timeline.Timestamps{Event: timeline.NewEventTs(d.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros())},
				Seq: seq, Symbol: "SYM_OPEN", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{Date: d, Symbol: "SYM_OPEN", Kind: ledger.CorpRightsEntitlement, Num: 1, Den: 2, CashPerShare: zeroPx, EntitlementSymbol: "SYM_OPEN_R"},
			})
			seq++
		}
	}

	stream := mustStream(t, facts)
	q40, _ := fixed.QtyFromInt(40)
	q10, _ := fixed.QtyFromInt(10)
	q20, _ := fixed.QtyFromInt(20)
	strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		d := ctx.Date()
		switch d {
		case dates[0]:
			return []execution.OrderRequest{
				{ClientOrderID: "b-split-1", Symbol: "SYM_SPLIT_SELL", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q20},
				{ClientOrderID: "b-corp", Symbol: "SYM_CORP", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10},
				{ClientOrderID: "b-rights", Symbol: "SYM_RIGHTS", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q20},
				{ClientOrderID: "b-delist", Symbol: "SYM_DELIST", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10},
				{ClientOrderID: "b-open", Symbol: "SYM_OPEN", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q40},
			}, nil
		case dates[1]:
			return []execution.OrderRequest{
				{ClientOrderID: "b-split-2", Symbol: "SYM_SPLIT_SELL", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q20},
			}, nil
		case dates[3]:
			return []execution.OrderRequest{
				{ClientOrderID: "s-split-1", Symbol: "SYM_SPLIT_SELL", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q10},
				{ClientOrderID: "s-rights-under", Symbol: "SYM_RIGHTS", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q20},
			}, nil
		case dates[4]:
			return []execution.OrderRequest{
				{ClientOrderID: "s-split-2", Symbol: "SYM_SPLIT_SELL", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q10},
			}, nil
		case dates[5]:
			remCorp := ctx.PositionQty("SYM_CORP")
			return []execution.OrderRequest{
				{ClientOrderID: "s-split-3", Symbol: "SYM_SPLIT_SELL", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q10},
				{ClientOrderID: "s-corp", Symbol: "SYM_CORP", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: remCorp},
			}, nil
		case dates[6]:
			remRights := ctx.PositionQty("SYM_RIGHTS")
			return []execution.OrderRequest{
				{ClientOrderID: "s-split-4", Symbol: "SYM_SPLIT_SELL", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q10},
				{ClientOrderID: "s-rights-ex", Symbol: "SYM_RIGHTS", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: remRights},
			}, nil
		}
		return nil, nil
	}}

	initCash, _ := fixed.CashFromInt(50_000_000)
	res, err := Run(stream, strat, RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(res.RejectedOrders) != 0 {
		t.Fatalf("unexpected rejections: %+v", res.RejectedOrders)
	}
	if len(res.TradePnLs) != 5 {
		t.Fatalf("expected 5 symbol episodes (4 closed + 1 open), got %d: %+v", len(res.TradePnLs), res.TradePnLs)
	}

	closedCount := 0
	openCount := 0
	var sumEpisodeTicks int64
	for _, tr := range res.TradePnLs {
		sumEpisodeTicks += tr.NetPnL.Ticks()
		if tr.Closed {
			closedCount++
		} else {
			openCount++
			if tr.Symbol != "SYM_OPEN" {
				t.Fatalf("expected SYM_OPEN to be the open episode, got %+v", tr)
			}
		}
	}
	if closedCount != 4 || openCount != 1 {
		t.Fatalf("expected 4 closed and 1 open episode, got closed=%d open=%d", closedCount, openCount)
	}
	if !res.ZeroBasisEntitlements["SYM_OPEN_R"] {
		t.Fatalf("expected ZeroBasisEntitlements[SYM_OPEN_R] == true")
	}

	finalEq := res.EquityCurve[len(res.EquityCurve)-1].Equity.Ticks()
	expectedTotal := finalEq - initCash.Ticks() - res.FinalLedger.InterestEarned.Ticks()
	if sumEpisodeTicks != expectedTotal {
		t.Fatalf("0-tick episode identity violated: sum(TradePnLs)=%d != FinalEquity-InitialCash-InterestEarned=%d (diff=%d)",
			sumEpisodeTicks, expectedTotal, sumEpisodeTicks-expectedTotal)
	}
}

func BenchmarkEngineRun10YearScale(b *testing.B) {
	const numDays = 2_500
	const numSyms = 200
	syms := make([]string, numSyms)
	for s := 0; s < numSyms; s++ {
		syms[s] = fmt.Sprintf("%06d", s+1)
	}
	p10k, _ := fixed.PriceFromInt(10_000)
	vol, _ := fixed.QtyFromInt(50_000)

	facts := make([]timeline.Fact, 0, numDays*numSyms)
	cur := timeline.MakeDate(2015, time.January, 2)
	seq := uint64(1)
	for day := 0; day < numDays; day++ {
		for cur.Weekday() == time.Saturday || cur.Weekday() == time.Sunday {
			cur = cur.AddDays(1)
		}
		us := cur.KSTMarketCloseMicros()
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(us),
			Available: timeline.NewAvailableTs(us),
		}
		for s := 0; s < numSyms; s++ {
			facts = append(facts, timeline.Fact{
				TS:     ts,
				Seq:    seq,
				Symbol: syms[s],
				Kind:   timeline.FactBar,
				Payload: pit.MarketBar{
					Date:        cur,
					Symbol:      syms[s],
					Market:      instrument.MarketKRXKOSPI,
					RawOpen:     p10k,
					RawHigh:     p10k,
					RawLow:      p10k,
					RawClose:    p10k,
					PrevClose:   p10k,
					AdjClose:    p10k,
					Volume:      vol,
					VerifiedRaw: true,
				},
			})
			seq++
		}
		cur = cur.AddDays(1)
	}

	stream := mustStream(b, facts)
	initCash, _ := fixed.CashFromInt(100_000_000)
	cfg := RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
	}
	noop := &funcStrat{name: "bench_noop", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		_, _ = ctx.LatestBar("000001")
		_ = ctx.Cash()
		return nil, nil
	}}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := Run(stream, noop, cfg)
		if err != nil {
			b.Fatal(err)
		}
		if len(res.EquityCurve) != numDays {
			b.Fatalf("got %d steps want %d", len(res.EquityCurve), numDays)
		}
	}
}

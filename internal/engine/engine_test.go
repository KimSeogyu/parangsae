package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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
	cfgBadUnlock.AuthorizeHoldout(nil)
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
	cfgSess.AuthorizeHoldout(sess)
	holdRes1, err := Run(stream, &simpleEventStrat{}, cfgSess)
	if err != nil {
		t.Fatalf("holdout session run 1 failed: %v", err)
	}
	if len(holdRes1.EquityCurve) != 1 || holdRes1.EquityCurve[0].Date.ISO() != "2025-01-02" {
		t.Fatalf("expected holdout run to filter >= HoldoutStart, got %+v", holdRes1.EquityCurve)
	}
	if _, err := Run(stream, &simpleEventStrat{}, cfgSess); !errors.Is(err, ErrHoldoutTokenUsed) {
		t.Fatalf("expected ErrHoldoutTokenUsed on second Run of single-use session, got %v", err)
	}
	tok2, err := NewHoldoutUnlockToken("sha256-prereg-fixed-2", "H2")
	if err != nil {
		t.Fatal(err)
	}
	sess2, err := tok2.OpenSession("sha256-prereg-fixed-2", "H2")
	if err != nil {
		t.Fatal(err)
	}
	cfgSess2 := cfg
	cfgSess2.AuthorizeHoldout(sess2)
	sess2.Close()
	if _, err := Run(stream, &simpleEventStrat{}, cfgSess2); !errors.Is(err, ErrHoldoutTokenUsed) {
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
		rc := RunConfig{
			Mode:          execution.ModeBacktest,
			InitialCash:   initCash,
			Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
			FillDelayBars: 1,
			HoldoutStart:  timeline.MakeDate(2025, time.January, 1),
		}
		if allow {
			sess, err := tok.OpenSession("sha-1", "H1")
			if err != nil {
				t.Fatalf("OpenSession failed: %v", err)
			}
			defer sess.Close()
			rc.AuthorizeHoldout(sess)
		}
		res, err := Run(stream, strat, rc)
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
				RawOpen: po, RawHigh: ph, RawLow: pl, RawClose: pc, PrevClose: pp,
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
				RawOpen: usP, RawHigh: usP, RawLow: usP, RawClose: usP, PrevClose: usP,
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
	mixedOrders := func(ctx *CausalContext) ([]execution.OrderRequest, error) {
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
	}

	initCash, _ := fixed.CashFromInt(50_000_000)
	runTrading := func(symbol string, costMarket instrument.Market) *RunResult {
		clear(fired)
		strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			orders, err := mixedOrders(ctx)
			return slices.DeleteFunc(orders, func(o execution.OrderRequest) bool { return o.Symbol != symbol }), err
		}}
		res, err := Run(stream, strat, RunConfig{
			Mode:        execution.ModeBacktest,
			InitialCash: initCash,
			Costs: instrument.CostSchedule{
				Explicit:    true,
				Market:      costMarket,
				BuyFeeBps:   fixed.NewBps(2),
				SellFeeBps:  fixed.NewBps(2),
				SlippageBps: fixed.NewBps(50),
			},
			FillDelayBars: 1,
		})
		if err != nil {
			t.Fatalf("Run trading %s failed: %v", symbol, err)
		}
		return res
	}
	res := runTrading("035720", instrument.MarketKRXETF)
	usRes := runTrading("AAPL", instrument.MarketUS)

	if len(res.Decisions) == 0 || res.Decisions[0].Orders[0].Side != ledger.SideSell {
		t.Fatalf("CompareOrderRequests must sort SideSell before SideBuy, got %+v", res.Decisions[0].Orders[0])
	}

	fillBySymDate := make(map[string]ledger.FillEvent)
	for _, f := range slices.Concat(res.Fills, usRes.Fills) {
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
		t.Fatalf("expected 2024 KOSDAQ 18bps statutory sell tax even when RunConfig.Costs.Market == MarketKRXETF")
	}
	sellNotional, _ := fixed.CalcNotional(gtcSell.Price, gtcSell.Qty)
	wantTax, _ := sellNotional.FeeCeil(fixed.NewBps(18))
	if gtcSell.Tax != wantTax {
		t.Fatalf("KOSDAQ sell tax got %d want %d", gtcSell.Tax.Ticks(), wantTax.Ticks())
	}

	usSell, ok := fillBySymDate["AAPL:"+dates[1].ISO()+":2"]
	if !ok {
		t.Fatalf("missing US sell fill on %s, fills=%+v", dates[1].ISO(), usRes.Fills)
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

func TestASTRA03ForgedHoldoutTokensAndJSONRejected(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.March, 5)
	d2 := timeline.MakeDate(2025, time.January, 2)
	stream := mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, d1, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(2, d2, "005930", instrument.MarketKRXKOSPI, 12_000, 12_000, 12_000, 12_000, 10_000),
	})
	initCash, _ := fixed.CashFromInt(5_000_000)
	baseCfg := RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1,
		HoldoutStart:  timeline.MakeDate(2025, time.January, 1),
	}

	forgedTok := &HoldoutUnlockToken{preregSHA256: "forged-sha", hypothesisID: "H_FORGED"}
	if _, err := forgedTok.OpenSession("forged-sha", "H_FORGED"); !errors.Is(err, ErrHoldoutSealed) {
		t.Fatalf("expected ErrHoldoutSealed on unminted HoldoutUnlockToken, got %v", err)
	}

	forgedSess := &HoldoutSession{preregSHA256: "forged-sha", hypothesisID: "H_FORGED"}
	cfgForgedSess := baseCfg
	cfgForgedSess.AuthorizeHoldout(forgedSess)
	if _, err := Run(stream, &simpleEventStrat{}, cfgForgedSess); !errors.Is(err, ErrHoldoutSealed) {
		t.Fatalf("expected ErrHoldoutSealed on unminted HoldoutSession, got %v", err)
	}

	cfgJSON := baseCfg
	if err := json.Unmarshal([]byte(`{"AllowHoldout":true,"allowHoldout":true}`), &cfgJSON); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}
	resJSON, err := Run(stream, &simpleEventStrat{}, cfgJSON)
	if err != nil {
		t.Fatalf("expected JSON-unmarshaled RunConfig to remain sealed in dev mode, got err=%v", err)
	}
	for _, pt := range resJSON.EquityCurve {
		if !pt.Date.Before(baseCfg.HoldoutStart) {
			t.Fatalf("JSON forgery leaked holdout date %s into dev run", pt.Date.ISO())
		}
	}
}

func TestASTRA04SplitAndUnverifiedBarsInvalidateVerifiedMarksWithoutPhantomSpike(t *testing.T) {
	d0 := timeline.MakeDate(2024, time.May, 2)
	d1 := timeline.MakeDate(2024, time.May, 3)
	d2 := timeline.MakeDate(2024, time.May, 7)
	splitOpenTs := d2.KSTMarketOpenMicros()
	p10k, _ := fixed.PriceFromInt(10_000)
	p1k, _ := fixed.PriceFromInt(1_000)
	vol, _ := fixed.QtyFromInt(50_000)

	stream := mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, d0, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(2, d1, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(splitOpenTs), Available: timeline.NewAvailableTs(splitOpenTs)},
			Seq:    3,
			Symbol: "005930",
			Kind:   timeline.FactCorpAction,
			Payload: ledger.CorpAction{
				Date:   d2,
				Symbol: "005930",
				Kind:   ledger.CorpSplit,
				Num:    10,
				Den:    1,
			},
		},
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d2.KSTMarketCloseMicros())},
			Seq:    4,
			Symbol: "005930",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				RawOpen: p1k, RawHigh: p1k, RawLow: p1k, RawClose: p1k, PrevClose: p10k,
				Volume: vol, VerifiedRaw: false,
			},
		},
	})

	bought := false
	strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		if !bought && ctx.Date() == d0 {
			bought = true
			q, _ := fixed.QtyFromInt(100)
			return []execution.OrderRequest{{
				ClientOrderID: "buy-100",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				Qty:           q,
			}}, nil
		}
		return nil, nil
	}}

	initCash, _ := fixed.CashFromInt(2_000_000)
	res, err := Run(stream, strat, RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.VerifiedMarks["005930"] {
		t.Fatalf("expected VerifiedMarks[005930] to be invalidated after 10:1 CorpSplit and unverified bar")
	}
	for _, pt := range res.EquityCurve {
		if pt.Equity.Ticks() > 3_000_000*fixed.Scale {
			t.Fatalf("phantom 10x pre-bar MTM spike at dt=%d equity=%s", pt.DecisionTime.Micros(), fixed.FormatDecimal(pt.Equity.Ticks()))
		}
	}

	d3 := timeline.MakeDate(2024, time.May, 8)
	sameStepStream := mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, d0, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(2, d1, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(3, d2, "005930", instrument.MarketKRXKOSPI, 1_000, 1_000, 1_000, 1_000, 1_000),
		{
			TS:      timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d2.KSTMarketCloseMicros())},
			Seq:     4,
			Symbol:  "005930",
			Kind:    timeline.FactCorpAction,
			Payload: ledger.CorpAction{Date: d2, Symbol: "005930", Kind: ledger.CorpSplit, Num: 10, Den: 1},
		},
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(d3.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d3.KSTMarketCloseMicros())},
			Seq:    5,
			Symbol: "005930",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				RawOpen: p1k, RawHigh: p1k, RawLow: p1k, RawClose: p1k, PrevClose: p1k,
				Volume: vol, IsHalted: true, VerifiedRaw: true,
			},
		},
	})
	bought2 := false
	res2, err := Run(sameStepStream, &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		if !bought2 && ctx.Date() == d0 {
			bought2 = true
			q, _ := fixed.QtyFromInt(100)
			return []execution.OrderRequest{{
				ClientOrderID: "buy-100-s2",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				Qty:           q,
			}}, nil
		}
		return nil, nil
	}}, RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1,
	})
	if err != nil {
		t.Fatalf("Run sameStepStream failed: %v", err)
	}
	if res2.Marks["005930"] != p1k {
		t.Fatalf("expected same-step split + verified bar mark to remain 1,000 KRW (not double-scaled), got %d", res2.Marks["005930"].Ticks())
	}
	if res2.VerifiedMarks["005930"] {
		t.Fatalf("expected trailing halted bar on d3 to invalidate VerifiedMarks[005930]")
	}
}

func TestASTRA17MultiHopRightsReparentingZeroTickIdentity(t *testing.T) {
	t.Run("multi_hop_chain_005930_to_rt_to_000660", func(t *testing.T) {
		d0 := timeline.MakeDate(2024, time.June, 3)
		d1 := timeline.MakeDate(2024, time.June, 4)
		d2 := timeline.MakeDate(2024, time.June, 5)
		d3 := timeline.MakeDate(2024, time.June, 7)
		d4 := timeline.MakeDate(2024, time.June, 10)
		subPx, _ := fixed.PriceFromInt(5_000)

		stream := mustStream(t, []timeline.Fact{
			mkTestKRXBarFact(1, d0, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
			mkTestKRXBarFact(2, d0, "000660", instrument.MarketKRXKOSPI, 20_000, 20_000, 20_000, 20_000, 20_000),
			mkTestKRXBarFact(3, d1, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
			mkTestKRXBarFact(4, d1, "000660", instrument.MarketKRXKOSPI, 20_000, 20_000, 20_000, 20_000, 20_000),
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d2.KSTMarketCloseMicros())},
				Seq:    5,
				Symbol: "005930",
				Kind:   timeline.FactCorpAction,
				Payload: ledger.CorpAction{
					Date:              d2,
					Symbol:            "005930",
					Kind:              ledger.CorpRightsEntitlement,
					Num:               1,
					Den:               2,
					CashPerShare:      subPx,
					EntitlementSymbol: "005930.RT",
				},
			},
			mkTestKRXBarFact(6, d2, "005930", instrument.MarketKRXKOSPI, 10_500, 10_500, 10_500, 10_500, 10_000),
			mkTestKRXBarFact(7, d2, "000660", instrument.MarketKRXKOSPI, 21_000, 21_000, 21_000, 21_000, 20_000),
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(d3.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d3.KSTMarketCloseMicros())},
				Seq:    8,
				Symbol: "000660",
				Kind:   timeline.FactCorpAction,
				Payload: ledger.CorpAction{
					Date:              d3,
					Symbol:            "000660",
					Kind:              ledger.CorpRightsExercise,
					Num:               1,
					Den:               1,
					CashPerShare:      subPx,
					EntitlementSymbol: "005930.RT",
				},
			},
			mkTestKRXBarFact(9, d3, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 10_500),
			mkTestKRXBarFact(10, d3, "000660", instrument.MarketKRXKOSPI, 22_000, 22_000, 22_000, 22_000, 21_000),
			mkTestKRXBarFact(11, d4, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 11_000),
			mkTestKRXBarFact(12, d4, "000660", instrument.MarketKRXKOSPI, 23_000, 23_000, 23_000, 23_000, 22_000),
		})

		q20, _ := fixed.QtyFromInt(20)
		strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			switch ctx.Date() {
			case d0:
				return []execution.OrderRequest{
					{ClientOrderID: "buy-under", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q20},
				}, nil
			case d3:
				qHynix := ctx.PositionQty("000660")
				return []execution.OrderRequest{
					{ClientOrderID: "sell-under", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q20, ReduceOnly: true},
					{ClientOrderID: "sell-hynix", Symbol: "000660", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: qHynix, ReduceOnly: true},
				}, nil
			}
			return nil, nil
		}}

		initCash, _ := fixed.CashFromInt(10_000_000)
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
		var sumPnL int64
		for _, tr := range res.TradePnLs {
			sumPnL += tr.NetPnL.Ticks()
		}
		finalEq := res.EquityCurve[len(res.EquityCurve)-1].Equity.Ticks()
		want := finalEq - initCash.Ticks() - res.FinalLedger.InterestEarned.Ticks()
		if sumPnL != want {
			t.Fatalf("ASTRA-17 multi-hop 0-tick episode identity broken: sum(TradePnLs)=%d != want=%d (diff=%d)", sumPnL, want, sumPnL-want)
		}
	})

	t.Run("prepurchased_rt_before_entitlement_and_exercise_into_000660", func(t *testing.T) {
		d0 := timeline.MakeDate(2024, time.June, 3)
		d1 := timeline.MakeDate(2024, time.June, 4)
		d2 := timeline.MakeDate(2024, time.June, 5)
		d3 := timeline.MakeDate(2024, time.June, 7)
		d4 := timeline.MakeDate(2024, time.June, 10)
		subPx, _ := fixed.PriceFromInt(5_000)

		stream := mustStream(t, []timeline.Fact{
			mkTestKRXBarFact(1, d0, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
			mkTestKRXBarFact(2, d0, "005930.RT", instrument.MarketKRXKOSPI, 2_000, 2_000, 2_000, 2_000, 2_000),
			mkTestKRXBarFact(3, d0, "000660", instrument.MarketKRXKOSPI, 20_000, 20_000, 20_000, 20_000, 20_000),
			mkTestKRXBarFact(4, d1, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
			mkTestKRXBarFact(5, d1, "005930.RT", instrument.MarketKRXKOSPI, 2_000, 2_000, 2_000, 2_000, 2_000),
			mkTestKRXBarFact(6, d1, "000660", instrument.MarketKRXKOSPI, 20_000, 20_000, 20_000, 20_000, 20_000),
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d2.KSTMarketCloseMicros())},
				Seq:    7,
				Symbol: "005930",
				Kind:   timeline.FactCorpAction,
				Payload: ledger.CorpAction{
					Date:              d2,
					Symbol:            "005930",
					Kind:              ledger.CorpRightsEntitlement,
					Num:               1,
					Den:               2,
					CashPerShare:      subPx,
					EntitlementSymbol: "005930.RT",
				},
			},
			mkTestKRXBarFact(8, d2, "005930", instrument.MarketKRXKOSPI, 10_500, 10_500, 10_500, 10_500, 10_000),
			mkTestKRXBarFact(9, d2, "005930.RT", instrument.MarketKRXKOSPI, 2_500, 2_500, 2_500, 2_500, 2_000),
			mkTestKRXBarFact(10, d2, "000660", instrument.MarketKRXKOSPI, 21_000, 21_000, 21_000, 21_000, 20_000),
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(d3.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d3.KSTMarketCloseMicros())},
				Seq:    11,
				Symbol: "000660",
				Kind:   timeline.FactCorpAction,
				Payload: ledger.CorpAction{
					Date:              d3,
					Symbol:            "000660",
					Kind:              ledger.CorpRightsExercise,
					Num:               1,
					Den:               1,
					CashPerShare:      subPx,
					EntitlementSymbol: "005930.RT",
				},
			},
			mkTestKRXBarFact(12, d3, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 10_500),
			mkTestKRXBarFact(13, d3, "000660", instrument.MarketKRXKOSPI, 22_000, 22_000, 22_000, 22_000, 21_000),
			mkTestKRXBarFact(14, d4, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 11_000),
			mkTestKRXBarFact(15, d4, "000660", instrument.MarketKRXKOSPI, 23_000, 23_000, 23_000, 23_000, 22_000),
		})

		q20, _ := fixed.QtyFromInt(20)
		q10, _ := fixed.QtyFromInt(10)
		strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			switch ctx.Date() {
			case d0:
				return []execution.OrderRequest{
					{ClientOrderID: "buy-under", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q20},
					{ClientOrderID: "buy-pre-rt", Symbol: "005930.RT", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10},
				}, nil
			case d3:
				qHynix := ctx.PositionQty("000660")
				return []execution.OrderRequest{
					{ClientOrderID: "sell-under", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q20, ReduceOnly: true},
					{ClientOrderID: "sell-hynix", Symbol: "000660", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: qHynix, ReduceOnly: true},
				}, nil
			}
			return nil, nil
		}}

		initCash, _ := fixed.CashFromInt(10_000_000)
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
		if len(res.TradePnLs) != 1 {
			t.Fatalf("expected connected 005930 + 005930.RT + 000660 tree to emit 1 unified episode, got %d: %+v", len(res.TradePnLs), res.TradePnLs)
		}
		finalEq := res.EquityCurve[len(res.EquityCurve)-1].Equity.Ticks()
		want := finalEq - initCash.Ticks() - res.FinalLedger.InterestEarned.Ticks()
		if res.TradePnLs[0].NetPnL.Ticks() != want {
			t.Fatalf("ASTRA-17 prepurchased RT 0-tick episode identity broken: got=%d != want=%d", res.TradePnLs[0].NetPnL.Ticks(), want)
		}
	})
}

func TestASTRA21KRXSellTaxEvaluatedOnTPlus2SettlementDate(t *testing.T) {
	cases := []struct {
		name      string
		buyReqDt  timeline.Date
		buyFillDt timeline.Date
		sellDt    timeline.Date
		wantBps   int64
	}{
		{
			name:      "2025_12_29_settles_2026_01_02_at_20bps",
			buyReqDt:  timeline.MakeDate(2025, time.December, 24),
			buyFillDt: timeline.MakeDate(2025, time.December, 26),
			sellDt:    timeline.MakeDate(2025, time.December, 29),
			wantBps:   20,
		},
		{
			name:      "2019_05_30_settles_2019_06_03_at_25bps",
			buyReqDt:  timeline.MakeDate(2019, time.May, 28),
			buyFillDt: timeline.MakeDate(2019, time.May, 29),
			sellDt:    timeline.MakeDate(2019, time.May, 30),
			wantBps:   25,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream := mustStream(t, []timeline.Fact{
				mkTestKRXBarFact(1, tc.buyReqDt, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
				mkTestKRXBarFact(2, tc.buyFillDt, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
				mkTestKRXBarFact(3, tc.sellDt, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
			})
			q100, _ := fixed.QtyFromInt(100)
			strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				switch ctx.Date() {
				case tc.buyReqDt:
					return []execution.OrderRequest{{
						ClientOrderID: "buy",
						Symbol:        "005930",
						Market:        instrument.MarketKRXKOSPI,
						Side:          ledger.SideBuy,
						Type:          execution.OrderMarket,
						Qty:           q100,
					}}, nil
				case tc.buyFillDt:
					return []execution.OrderRequest{{
						ClientOrderID: "sell",
						Symbol:        "005930",
						Market:        instrument.MarketKRXKOSPI,
						Side:          ledger.SideSell,
						Type:          execution.OrderMarket,
						Qty:           q100,
						ReduceOnly:    true,
					}}, nil
				}
				return nil, nil
			}}
			initCash, _ := fixed.CashFromInt(5_000_000)
			res, err := Run(stream, strat, RunConfig{
				Mode:          execution.ModeBacktest,
				InitialCash:   initCash,
				Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
				FillDelayBars: 1,
			})
			if err != nil {
				t.Fatalf("Run failed: %v", err)
			}
			if len(res.Fills) != 2 {
				t.Fatalf("expected 2 fills, got %d", len(res.Fills))
			}
			sellFill := res.Fills[1]
			notional, _ := fixed.CalcNotional(sellFill.Price, sellFill.Qty)
			wantTax, _ := notional.FeeCeil(fixed.NewBps(tc.wantBps))
			if sellFill.Tax != wantTax {
				t.Fatalf("sell on %s (settle %s): got tax=%d want=%d (%d bps)", tc.sellDt.ISO(), sellFill.SettleDate.ISO(), sellFill.Tax.Ticks(), wantTax.Ticks(), tc.wantBps)
			}
		})
	}
}

func TestASTRA30ExactMarketOpenBoundaryAndMixedUSKSTStepDate(t *testing.T) {
	t.Run("exact_090000_kst_submission_fills_next_session_open", func(t *testing.T) {
		d1 := timeline.MakeDate(2024, time.May, 2)
		d2 := timeline.MakeDate(2024, time.May, 3)
		openTs := d1.KSTMarketOpenMicros()

		stream := mustStream(t, []timeline.Fact{
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(openTs), Available: timeline.NewAvailableTs(openTs)},
				Seq:    1,
				Symbol: "005930",
				Kind:   timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo:     "20240502090000",
					StockCode:   "005930",
					EventTs:     timeline.NewEventTs(openTs),
					AvailableTs: timeline.NewAvailableTs(openTs),
				},
			},
			mkTestKRXBarFact(2, d1, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
			mkTestKRXBarFact(3, d2, "005930", instrument.MarketKRXKOSPI, 11_000, 11_000, 11_000, 11_000, 10_000),
		})
		sent := false
		strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if !sent && len(ctx.ActiveDisclosures()) > 0 {
				sent = true
				q, _ := fixed.QtyFromInt(10)
				return []execution.OrderRequest{{
					ClientOrderID: "buy-at-0900",
					Symbol:        "005930",
					Market:        instrument.MarketKRXKOSPI,
					Side:          ledger.SideBuy,
					Type:          execution.OrderMarket,
					Qty:           q,
				}}, nil
			}
			return nil, nil
		}}
		initCash, _ := fixed.CashFromInt(1_000_000)
		res, err := Run(stream, strat, RunConfig{
			Mode:          execution.ModeBacktest,
			InitialCash:   initCash,
			Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
			FillDelayBars: 1,
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if len(res.Fills) != 1 || res.Fills[0].Date != d2 {
			t.Fatalf("order submitted at exact 09:00:00 KST on %s must fill on %s open, got %+v", d1.ISO(), d2.ISO(), res.Fills)
		}
	})

	t.Run("mixed_us_and_0100_kst_disclosure_preserves_us_ctx_date_and_blocks_premature_t2_settlement", func(t *testing.T) {
		kst := time.FixedZone("KST", 9*3600)
		dMay30 := timeline.MakeDate(2024, time.May, 30)
		dMay31 := timeline.MakeDate(2024, time.May, 31)
		dJun03 := timeline.MakeDate(2024, time.June, 3)
		dJun04 := timeline.MakeDate(2024, time.June, 4)

		disc0100KST := timeline.UtcMicros(time.Date(2024, time.June, 4, 1, 0, 0, 0, kst).UnixMicro())
		usP, _ := fixed.PriceFromInt(100)
		vol, _ := fixed.QtyFromInt(10_000)

		stream := mustStream(t, []timeline.Fact{
			mkTestKRXBarFact(1, dMay30, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
			mkTestKRXBarFact(2, dMay31, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
			mkTestKRXBarFact(3, dJun03, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(disc0100KST), Available: timeline.NewAvailableTs(disc0100KST)},
				Seq:    4,
				Symbol: "005930",
				Kind:   timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo:     "20240604000001",
					StockCode:   "005930",
					EventTs:     timeline.NewEventTs(disc0100KST),
					AvailableTs: timeline.NewAvailableTs(disc0100KST),
				},
			},
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(dJun03.USMarketCloseMicros()), Available: timeline.NewAvailableTs(dJun03.USMarketCloseMicros())},
				Seq:    5,
				Symbol: "AAPL",
				Kind:   timeline.FactBar,
				Payload: pit.MarketBar{
					Date: dJun03, Symbol: "AAPL", Market: instrument.MarketUS,
					RawOpen: usP, RawHigh: usP, RawLow: usP, RawClose: usP, PrevClose: usP,
					Volume: vol, VerifiedRaw: true,
				},
			},
			mkTestKRXBarFact(6, dJun04, "005930", instrument.MarketKRXKOSPI, 10_000, 10_000, 10_000, 10_000, 10_000),
		})

		q100, _ := fixed.QtyFromInt(100)
		var aaplStepCtxDate timeline.Date
		var pendingAt0100KST, pendingAtAAPLClose, pendingAtJun04KRX fixed.Cash

		strat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			us := ctx.DecisionTime().Micros()
			switch us {
			case dMay30.KSTMarketCloseMicros():
				return []execution.OrderRequest{{
					ClientOrderID: "buy-krx",
					Symbol:        "005930",
					Market:        instrument.MarketKRXKOSPI,
					Side:          ledger.SideBuy,
					Type:          execution.OrderMarket,
					Qty:           q100,
				}}, nil
			case dMay31.KSTMarketCloseMicros():
				return []execution.OrderRequest{{
					ClientOrderID: "sell-krx",
					Symbol:        "005930",
					Market:        instrument.MarketKRXKOSPI,
					Side:          ledger.SideSell,
					Type:          execution.OrderMarket,
					Qty:           q100,
					ReduceOnly:    true,
				}}, nil
			case disc0100KST:
				pendingAt0100KST, _ = ctx.PendingCash()
			case dJun03.USMarketCloseMicros():
				aaplStepCtxDate = ctx.Date()
				pendingAtAAPLClose, _ = ctx.PendingCash()
			case dJun04.KSTMarketCloseMicros():
				pendingAtJun04KRX, _ = ctx.PendingCash()
			}
			return nil, nil
		}}

		initCash, _ := fixed.CashFromInt(1_100_000)
		if _, err := Run(stream, strat, RunConfig{
			Mode:          execution.ModeBacktest,
			InitialCash:   initCash,
			Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
			FillDelayBars: 1,
		}); err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if aaplStepCtxDate != dJun03 {
			t.Fatalf("expected AAPL 2024-06-03 bar step ctx.Date() == 2024-06-03, got %s", aaplStepCtxDate.ISO())
		}
		if pendingAt0100KST.Ticks() <= 0 || pendingAtAAPLClose.Ticks() <= 0 {
			t.Fatalf("expected 2024-06-05/04 KRX pending cash NOT to settle prematurely at 01:00 KST on 2024-06-03 UTC; got 0100=%d aapl=%d",
				pendingAt0100KST.Ticks(), pendingAtAAPLClose.Ticks())
		}
		_ = pendingAtJun04KRX
	})
}

func TestASTRAR206CorpRightsExerciseAt0900IntoUnmarkedTargetSymbol(t *testing.T) {
	d0 := timeline.MakeDate(2024, time.July, 1)
	d1 := timeline.MakeDate(2024, time.July, 2)
	d2 := timeline.MakeDate(2024, time.July, 3)
	d3 := timeline.MakeDate(2024, time.July, 4)

	subPx, _ := fixed.PriceFromInt(40_000)
	openD2 := d2.KSTMarketOpenMicros()

	stream := mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, d0, "005935.RT", instrument.MarketKRXKOSPI, 5_000, 5_000, 5_000, 5_000, 5_000),
		mkTestKRXBarFact(2, d1, "005935.RT", instrument.MarketKRXKOSPI, 5_000, 5_000, 5_000, 5_000, 5_000),
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(openD2), Available: timeline.NewAvailableTs(openD2)},
			Seq:    3,
			Symbol: "005935",
			Kind:   timeline.FactCorpAction,
			Payload: ledger.CorpAction{
				Date:              d2,
				Symbol:            "005935",
				Kind:              ledger.CorpRightsExercise,
				Num:               1,
				Den:               1,
				CashPerShare:      subPx,
				EntitlementSymbol: "005935.RT",
			},
		},
		mkTestKRXBarFact(4, d2, "005935", instrument.MarketKRXKOSPI, 51_000, 53_000, 50_000, 52_000, 40_000),
		mkTestKRXBarFact(5, d3, "005935", instrument.MarketKRXKOSPI, 52_500, 53_000, 52_000, 52_500, 52_000),
	})

	q10, _ := fixed.QtyFromInt(10)
	buyOnlyStrat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		if ctx.DecisionTime().Micros() == d0.KSTMarketCloseMicros() {
			return []execution.OrderRequest{{
				ClientOrderID: "buy-rt",
				Symbol:        "005935.RT",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				Qty:           q10,
			}}, nil
		}
		return nil, nil
	}}

	initCash, _ := fixed.CashFromInt(2_000_000)

	resAt0900, err := Run(stream, buyOnlyStrat, RunConfig{
		Mode:              execution.ModeBacktest,
		InitialCash:       initCash,
		Costs:             instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps:   fixed.NewBps(300),
		FillDelayBars:     1,
		StopAfterDecision: timeline.NewDecisionTime(openD2),
	})
	if err != nil {
		t.Fatalf("Run stopped at 09:00 KST CorpRightsExercise failed: %v", err)
	}
	if resAt0900.ConservationErr != nil {
		t.Fatalf("unexpected ConservationErr at 09:00 KST: %v", resAt0900.ConservationErr)
	}
	if got := resAt0900.Marks["005935"]; got != subPx {
		t.Fatalf("expected provisional mark %d at 09:00 KST, got %d", subPx.Ticks(), got.Ticks())
	}
	if resAt0900.VerifiedMarks["005935"] {
		t.Fatalf("provisional mark at 09:00 KST must have VerifiedMarks[\"005935\"] == false")
	}
	if err := resAt0900.FinalLedger.VerifyConservation(resAt0900.Marks); err != nil {
		t.Fatalf("VerifyConservation at 09:00 KST failed: %v", err)
	}

	resAt1530, err := Run(stream, buyOnlyStrat, RunConfig{
		Mode:              execution.ModeBacktest,
		InitialCash:       initCash,
		Costs:             instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps:   fixed.NewBps(300),
		FillDelayBars:     1,
		StopAfterDecision: timeline.NewDecisionTime(d2.KSTMarketCloseMicros()),
	})
	if err != nil {
		t.Fatalf("Run through 15:30 KST failed: %v", err)
	}
	wantClose, _ := fixed.PriceFromInt(52_000)
	if got := resAt1530.Marks["005935"]; got != wantClose {
		t.Fatalf("expected verified close mark %d at 15:30 KST, got %d", wantClose.Ticks(), got.Ticks())
	}
	if !resAt1530.VerifiedMarks["005935"] {
		t.Fatalf("expected VerifiedMarks[\"005935\"] == true after 15:30 KST verified bar")
	}
	if err := resAt1530.FinalLedger.VerifyConservation(resAt1530.Marks); err != nil {
		t.Fatalf("VerifyConservation at 15:30 KST failed: %v", err)
	}

	sellStrat := &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		switch ctx.DecisionTime().Micros() {
		case d0.KSTMarketCloseMicros():
			return []execution.OrderRequest{{
				ClientOrderID: "buy-rt-2",
				Symbol:        "005935.RT",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				Qty:           q10,
			}}, nil
		case d2.KSTMarketCloseMicros():
			return []execution.OrderRequest{{
				ClientOrderID: "sell-target",
				Symbol:        "005935",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideSell,
				Type:          execution.OrderMarket,
				Qty:           ctx.PositionQty("005935"),
				ReduceOnly:    true,
			}}, nil
		}
		return nil, nil
	}}
	resFull, err := Run(stream, sellStrat, RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
	})
	if err != nil {
		t.Fatalf("full Run failed: %v", err)
	}
	var sumPnL int64
	for _, tr := range resFull.TradePnLs {
		sumPnL += tr.NetPnL.Ticks()
	}
	finalEq := resFull.EquityCurve[len(resFull.EquityCurve)-1].Equity.Ticks()
	wantPnL := finalEq - initCash.Ticks() - resFull.FinalLedger.InterestEarned.Ticks()
	if sumPnL != wantPnL {
		t.Fatalf("0-tick episode conservation mismatch: sumPnL=%d want=%d", sumPnL, wantPnL)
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

func TestAstra2VerifiedCloseMarkRejectsCorruptedOHLCAndZeroVolume(t *testing.T) {
	d := timeline.MakeDate(2024, time.May, 2)
	p10k, _ := fixed.PriceFromInt(10_000)
	p11k, _ := fixed.PriceFromInt(11_000)
	p9k, _ := fixed.PriceFromInt(9_000)
	vol, _ := fixed.QtyFromInt(100)

	cases := []struct {
		name string
		bar  pit.MarketBar
		want bool
	}{
		{
			name: "valid_krx_bar",
			bar:  pit.MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p11k, RawLow: p9k, RawClose: p10k, Volume: vol, VerifiedRaw: true},
			want: true,
		},
		{
			name: "zero_volume",
			bar:  pit.MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p11k, RawLow: p9k, RawClose: p10k, Volume: fixed.Qty{}, VerifiedRaw: true},
			want: false,
		},
		{
			name: "zero_open",
			bar:  pit.MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: fixed.Price{}, RawHigh: p11k, RawLow: p9k, RawClose: p10k, Volume: vol, VerifiedRaw: true},
			want: false,
		},
		{
			name: "low_above_close",
			bar:  pit.MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p11k, RawLow: p11k, RawClose: p10k, Volume: vol, VerifiedRaw: true},
			want: false,
		},
		{
			name: "open_above_high",
			bar:  pit.MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p11k, RawHigh: p10k, RawLow: p9k, RawClose: p10k, Volume: vol, VerifiedRaw: true},
			want: false,
		},
		{
			name: "close_above_high",
			bar:  pit.MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p9k, RawHigh: p10k, RawLow: p9k, RawClose: p11k, Volume: vol, VerifiedRaw: true},
			want: false,
		},
		{
			name: "low_above_open",
			bar:  pit.MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p9k, RawHigh: p11k, RawLow: p10k, RawClose: p10k, Volume: vol, VerifiedRaw: true},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isValidVerifiedCloseMark(tc.bar); got != tc.want {
				t.Fatalf("isValidVerifiedCloseMark(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestAstra2KRXWholeShareEnforcedAtFillExecution(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	p10k, _ := fixed.PriceFromInt(10_000)
	vol, _ := fixed.QtyFromInt(10_000)
	fracQty, _ := fixed.NewQty(fixed.Scale + fixed.Scale/2)

	mkBar := func(seq uint64, d timeline.Date) timeline.Fact {
		us := d.KSTMarketCloseMicros()
		return timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(us), Available: timeline.NewAvailableTs(us)},
			Seq:    seq,
			Symbol: "005930",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				RawOpen: p10k, RawHigh: p10k, RawLow: p10k, RawClose: p10k, PrevClose: p10k,
				Volume: vol, VerifiedRaw: true,
			},
		}
	}
	stream := mustStream(t, []timeline.Fact{mkBar(1, d1), mkBar(2, d2)})
	initCash, _ := fixed.CashFromInt(1_000_000)

	for _, ordMkt := range []instrument.Market{instrument.MarketUS, 0} {
		t.Run(fmt.Sprintf("ord_market_%d", ordMkt), func(t *testing.T) {
			sent := false
			strat := &funcStrat{name: "frac_krx", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if !sent && ctx.Date() == d1 {
					sent = true
					return []execution.OrderRequest{{
						ClientOrderID: fmt.Sprintf("frac-%d", ordMkt),
						Symbol:        "005930",
						Market:        ordMkt,
						Side:          ledger.SideBuy,
						Type:          execution.OrderMarket,
						Qty:           fracQty,
						Date:          d1,
					}}, nil
				}
				return nil, nil
			}}
			if ordMkt == 0 {
				var emptyFacts []timeline.Fact
				discUs := d1.AddDays(-1).KSTMarketCloseMicros()
				emptyFacts = append(emptyFacts, timeline.Fact{
					TS:     timeline.Timestamps{Event: timeline.NewEventTs(discUs), Available: timeline.NewAvailableTs(discUs)},
					Seq:    1,
					Symbol: "005930",
					Kind:   timeline.FactDisclosure,
					Payload: pit.DisclosureRecord{
						RceptNo: "20240501000001", StockCode: "005930", ReportName: "init",
						EventTs: timeline.NewEventTs(discUs), AvailableTs: timeline.NewAvailableTs(discUs),
					},
				})
				emptyFacts = append(emptyFacts, mkBar(2, d2))
				s0 := mustStream(t, emptyFacts)
				sent = false
				strat0 := &funcStrat{name: "frac_krx_prebar", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
					if !sent {
						sent = true
						return []execution.OrderRequest{{
							ClientOrderID: "frac-prebar",
							Symbol:        "005930",
							Market:        0,
							Side:          ledger.SideBuy,
							Type:          execution.OrderMarket,
							Qty:           fracQty,
							Date:          ctx.Date(),
						}}, nil
					}
					return nil, nil
				}}
				res, err := Run(s0, strat0, RunConfig{
					Mode: execution.ModeBacktest, InitialCash: initCash,
					Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
				})
				if err != nil {
					t.Fatal(err)
				}
				if len(res.Fills) != 0 {
					t.Fatalf("expected 0 fills for fractional KRX qty with pre-bar ord.Market=0, got %+v", res.Fills)
				}
				if len(res.RejectedOrders) != 1 || res.RejectedOrders[0].Reason != "fractional_krx_qty" {
					t.Fatalf("expected fractional_krx_qty rejection, got %+v", res.RejectedOrders)
				}
				return
			}
			res, err := Run(stream, strat, RunConfig{
				Mode: execution.ModeBacktest, InitialCash: initCash,
				Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
			})
			if !errors.Is(err, ErrForeignCurrency) || res != nil {
				t.Fatalf("a fractional KRX order spoofed as MarketUS must fail the KRW run without a fill, got res=%+v err=%v", res, err)
			}
		})
	}
}

func TestAstra2USCorpActionOnHoldoutMinusOneStaysInDev(t *testing.T) {
	cutoff := timeline.MakeDate(2025, time.January, 1)
	dUS := timeline.MakeDate(2024, time.December, 31)
	closeUs := dUS.USMarketCloseMicros()
	divPerShare, _ := fixed.PriceFromInt(1)
	f := timeline.Fact{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(closeUs), Available: timeline.NewAvailableTs(closeUs)},
		Seq:    1,
		Symbol: "AAPL",
		Kind:   timeline.FactCorpAction,
		Payload: ledger.CorpAction{
			Date:         dUS,
			Symbol:       "AAPL",
			Market:       instrument.MarketUS,
			Kind:         ledger.CorpCashDividend,
			CashPerShare: divPerShare,
		},
	}
	if !IsDevFact(f, cutoff) {
		t.Fatalf("expected US CorpAction on HoldoutStart-1 (21:00 UTC) to stay in Dev")
	}
	if valid, _ := IsValidHoldoutFact(f, cutoff); valid {
		t.Fatalf("expected US CorpAction on HoldoutStart-1 to be excluded from Holdout")
	}
	s := mustStream(t, []timeline.Fact{f})
	if FilterDevStream(s, cutoff).Len() != 1 {
		t.Fatalf("FilterDevStream dropped US CorpAction on HoldoutStart-1")
	}
	if FilterHoldoutStream(s, cutoff).Len() != 0 {
		t.Fatalf("FilterHoldoutStream retained US CorpAction on HoldoutStart-1")
	}
}

func TestAstra2MixedKRXUSDoesNotExpireKRXOrderOnHolidayOrSubmitDay(t *testing.T) {
	subDay := timeline.MakeDate(2024, time.September, 13)
	h1 := timeline.MakeDate(2024, time.September, 16)
	h2 := timeline.MakeDate(2024, time.September, 17)
	h3 := timeline.MakeDate(2024, time.September, 18)
	h4 := timeline.MakeDate(2024, time.September, 19)
	h5 := timeline.MakeDate(2024, time.September, 20)
	reopen := timeline.MakeDate(2024, time.September, 23)
	extraUS := []timeline.Date{
		subDay,
		h1,
		h2,
		h3,
		h4,
		h5,
	}

	p10k, _ := fixed.PriceFromInt(10_000)
	p100, _ := fixed.PriceFromInt(100)
	vol, _ := fixed.QtyFromInt(10_000)

	var facts []timeline.Fact
	seq := uint64(1)
	subUs := subDay.KSTMarketCloseMicros()
	facts = append(facts, timeline.Fact{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(subUs), Available: timeline.NewAvailableTs(subUs)},
		Seq:    seq,
		Symbol: "005930",
		Kind:   timeline.FactBar,
		Payload: pit.MarketBar{
			Date: subDay, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
			RawOpen: p10k, RawHigh: p10k, RawLow: p10k, RawClose: p10k, PrevClose: p10k,
			Volume: vol, VerifiedRaw: true,
		},
	})
	seq++
	for _, d := range extraUS {
		usClose := d.USMarketCloseMicros()
		facts = append(facts, timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(usClose), Available: timeline.NewAvailableTs(usClose)},
			Seq:    seq,
			Symbol: "SPY",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: "SPY", Market: instrument.MarketUS,
				RawOpen: p100, RawHigh: p100, RawLow: p100, RawClose: p100, PrevClose: p100,
				Volume: vol, VerifiedRaw: true,
			},
		})
		seq++
	}
	reopenUs := reopen.KSTMarketCloseMicros()
	facts = append(facts, timeline.Fact{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(reopenUs), Available: timeline.NewAvailableTs(reopenUs)},
		Seq:    seq,
		Symbol: "005930",
		Kind:   timeline.FactBar,
		Payload: pit.MarketBar{
			Date: reopen, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
			RawOpen: p10k, RawHigh: p10k, RawLow: p10k, RawClose: p10k, PrevClose: p10k,
			Volume: vol, VerifiedRaw: true,
		},
	})

	stream := mustStream(t, facts)
	initCash, _ := fixed.CashFromInt(1_000_000)
	q1, _ := fixed.QtyFromInt(1)
	sent := false
	strat := &funcStrat{name: "mixed_krx_us", fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
		if !sent && ctx.Date() == subDay {
			sent = true
			return []execution.OrderRequest{{
				ClientOrderID: "krx-across-chuseok",
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				Qty:           q1,
				Date:          subDay,
			}}, nil
		}
		return nil, nil
	}}
	res, err := Run(stream, strat, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash,
		Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.RejectedOrders) != 0 {
		t.Fatalf("KRX order must not expire due to NYSE sessions during Chuseok, got %+v", res.RejectedOrders)
	}
	if len(res.Fills) != 1 || res.Fills[0].Date != reopen {
		t.Fatalf("expected KRX order to fill on reopen %s, got %+v", reopen.ISO(), res.Fills)
	}
}

func TestWave1StopStopLimitMOCParticipationAndETFZeroTax(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.May, 4)
	d2 := timeline.MakeDate(2026, time.May, 6)
	d3 := timeline.MakeDate(2026, time.May, 7)
	p := func(w int64) fixed.Price {
		px, _ := fixed.PriceFromInt(w)
		return px
	}
	q := func(n int64) fixed.Qty {
		qty, _ := fixed.QtyFromInt(n)
		return qty
	}
	mkBar := func(d timeline.Date, sym string, mkt instrument.Market, o, h, l, c, prev, vol int64) timeline.Fact {
		ts := d.KSTMarketCloseMicros()
		return timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(ts), Available: timeline.NewAvailableTs(ts), Received: timeline.NewReceivedTs(ts)},
			Symbol: sym,
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: sym, Market: mkt,
				RawOpen: p(o), RawHigh: p(h), RawLow: p(l), RawClose: p(c), PrevClose: p(prev),
				Volume: q(vol), VerifiedRaw: true,
			},
		}
	}

	stream, err := timeline.NewStream([]timeline.Fact{
		mkBar(d1, "069500", instrument.MarketKRXETF, 35_000, 35_000, 35_000, 35_000, 35_000, 100),
		mkBar(d2, "069500", instrument.MarketKRXETF, 35_100, 35_300, 35_050, 35_250, 35_000, 100),
		mkBar(d3, "069500", instrument.MarketKRXETF, 35_200, 35_400, 35_150, 35_350, 35_250, 100),
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	costs := instrument.CostSchedule{Explicit: true, Market: instrument.MarketKRXETF, BuyFeeBps: fixed.NewBps(1), SellFeeBps: fixed.NewBps(1), SlippageBps: fixed.NewBps(0)}

	mocStrat := &funcStrat{
		name: "moc_strat",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			switch ctx.Date() {
			case d1:
				return []execution.OrderRequest{{ClientOrderID: "moc-buy", Symbol: "069500", Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFMOC, Qty: q(10)}}, nil
			case d2:
				return []execution.OrderRequest{{ClientOrderID: "moc-sell", Symbol: "069500", Market: instrument.MarketKRXETF, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: execution.TIFMOC, Qty: q(10), ReduceOnly: true}}, nil
			default:
				return nil, nil
			}
		},
	}
	resMOC, err := Run(stream, mocStrat, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs, FillDelayBars: 1})
	if err != nil || resMOC.ConservationErr != nil {
		t.Fatalf("MOC run err=%v cons=%v", err, resMOC.ConservationErr)
	}
	if len(resMOC.Fills) != 2 || resMOC.Fills[0].Price != p(35_250) || resMOC.Fills[1].Price != p(35_350) || resMOC.Fills[1].Tax.Ticks() != 0 {
		t.Fatalf("unexpected MOC/ETF fills: %+v", resMOC.Fills)
	}

	stopStrat := &funcStrat{
		name: "stop_strat",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() != d1 {
				return nil, nil
			}
			return []execution.OrderRequest{
				{ClientOrderID: "stop-buy", Symbol: "069500", Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderStop, TIF: execution.TIFDay, Qty: q(10), StopPrice: p(35_200)},
				{ClientOrderID: "sl-skip", Symbol: "069500", Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderStopLimit, TIF: execution.TIFDay, Qty: q(5), StopPrice: p(35_200), LimitPrice: p(35_150)},
			}, nil
		},
	}
	resStop, err := Run(stream, stopStrat, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs, FillDelayBars: 1})
	if err != nil || resStop.ConservationErr != nil {
		t.Fatalf("stop run err=%v cons=%v", err, resStop.ConservationErr)
	}
	if len(resStop.Fills) != 1 || resStop.Fills[0].Price != p(35_200) {
		t.Fatalf("expected stop buy fill at 35200, got %+v", resStop.Fills)
	}
	if len(resStop.RejectedOrders) != 1 || resStop.RejectedOrders[0].Reason != "stop_limit_not_filled" {
		t.Fatalf("expected stop-limit unfilled rejection, got %+v", resStop.RejectedOrders)
	}

	capStrat := &funcStrat{
		name: "cap_strat",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() != d1 {
				return nil, nil
			}
			return []execution.OrderRequest{{ClientOrderID: "gtc-cap", Symbol: "069500", Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFGTC, Qty: q(18), LimitPrice: p(35_300)}}, nil
		},
	}
	resCap, err := Run(stream, capStrat, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs,
		FillDelayBars: 1, MaxParticipationBps: fixed.NewBps(1000),
	})
	if err != nil || resCap.ConservationErr != nil {
		t.Fatalf("participation cap run err=%v cons=%v", err, resCap.ConservationErr)
	}
	if len(resCap.Fills) != 2 || resCap.Fills[0].Qty != q(10) || resCap.Fills[1].Qty != q(8) {
		t.Fatalf("expected 10 + 8 multi-bar GTC partial fills, got %+v", resCap.Fills)
	}

	if _, err := Run(stream, mocStrat, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs,
		FillDelayBars: 1, MaxParticipationBps: fixed.NewBps(10001),
	}); !errors.Is(err, ErrInvalidParticipationCap) {
		t.Fatalf("expected ErrInvalidParticipationCap, got %v", err)
	}
}

func TestWave2FundamentalAndSeriesCausalContextAndHoldoutBoundary(t *testing.T) {
	d2025 := timeline.MakeDate(2025, time.December, 31)
	d1 := timeline.MakeDate(2026, time.January, 2)
	d2 := timeline.MakeDate(2026, time.January, 5)
	holdout := timeline.MakeDate(2026, time.January, 1)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }

	av1 := timeline.NewAvailableTs(d1.KSTMarketCloseMicros())
	av2 := timeline.NewAvailableTs(d2.KSTMarketCloseMicros())
	evLag := timeline.NewEventTs(d2025.KSTMarketCloseMicros())

	lagFund := timeline.Fact{
		TS:     timeline.Timestamps{Event: evLag, Available: av1},
		Seq:    1,
		Symbol: "005930",
		Kind:   timeline.FactFundamental,
		Payload: pit.FundamentalRecord{
			Symbol: "005930", Metric: "REVENUE",
			PeriodStart: timeline.MakeDate(2025, time.January, 1), PeriodEnd: d2025,
			ReportCode: "PRELIM", FilingID: "20260102000001",
			Unit: pit.UnitKRW, Value: 300_000_000_000_000, ScaleExp: 0, AvailableTs: av1,
		},
	}
	amendFund := timeline.Fact{
		TS:     timeline.Timestamps{Event: evLag, Available: av2},
		Seq:    2,
		Symbol: "005930",
		Kind:   timeline.FactFundamental,
		Payload: pit.FundamentalRecord{
			Symbol: "005930", Metric: "REVENUE",
			PeriodStart: timeline.MakeDate(2025, time.January, 1), PeriodEnd: d2025,
			ReportCode: "11011", FilingID: "20260105000002",
			Unit: pit.UnitKRW, Value: 301_000_000_000_000, ScaleExp: 0, AvailableTs: av2,
		},
	}
	lagMacro := timeline.Fact{
		TS:     timeline.Timestamps{Event: evLag, Available: av1},
		Seq:    3,
		Symbol: "",
		Kind:   timeline.FactSeries,
		Payload: pit.SeriesRecord{
			Date: d2025, Series: "USDKRW", Symbol: "", Unit: pit.UnitIndex,
			Value: 145000, ScaleExp: -2, RevisionID: "r1", AvailableTs: av1,
		},
	}
	flowRec := timeline.Fact{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketCloseMicros()), Available: av2},
		Seq:    4,
		Symbol: "005930",
		Kind:   timeline.FactSeries,
		Payload: pit.SeriesRecord{
			Date: d2, Series: "FLOW_FOREIGN_NET_KRW", Symbol: "005930", Unit: pit.UnitKRW,
			Value: -200_000_000_000, ScaleExp: 0, RevisionID: "eod", AvailableTs: av2,
		},
	}
	bar1 := timeline.Fact{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(d1.KSTMarketCloseMicros()), Available: av1},
		Seq:    5,
		Symbol: "005930",
		Kind:   timeline.FactBar,
		Payload: pit.MarketBar{
			Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
			RawOpen: p(70_000), RawHigh: p(70_500), RawLow: p(69_500), RawClose: p(70_000), PrevClose: p(69_500),
			Volume: q(1000), VerifiedRaw: true,
		},
	}
	bar2 := timeline.Fact{
		TS:     timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketCloseMicros()), Available: av2},
		Seq:    6,
		Symbol: "005930",
		Kind:   timeline.FactBar,
		Payload: pit.MarketBar{
			Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
			RawOpen: p(70_500), RawHigh: p(71_000), RawLow: p(70_000), RawClose: p(70_800), PrevClose: p(70_000),
			Volume: q(1000), VerifiedRaw: true,
		},
	}

	if IsDevFact(lagFund, holdout) {
		t.Fatalf("lagging FY2025 fundamental filed in holdout must be excluded from dev")
	}
	if ok, reason := IsValidHoldoutFact(lagFund, holdout); !ok {
		t.Fatalf("lagging FY2025 fundamental filed in holdout must pass holdout validation: %s", reason)
	}
	if IsDevFact(lagMacro, holdout) {
		t.Fatalf("lagging macro series published in holdout must be excluded from dev")
	}
	if ok, reason := IsValidHoldoutFact(lagMacro, holdout); !ok {
		t.Fatalf("lagging macro series published in holdout must pass holdout validation: %s", reason)
	}

	stream, err := timeline.NewStream([]timeline.Fact{lagFund, amendFund, lagMacro, flowRec, bar1, bar2})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	var seenRev1, seenRev2 int64
	var seenFlow int64
	var seenMacro int64
	var seenDates []timeline.Date
	strat := &funcStrat{
		name: "pit_observer",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			seenDates = append(seenDates, ctx.Date())
			if r, ok := ctx.LatestFundamental("005930", "REVENUE"); ok {
				if ctx.Date() == d1 {
					seenRev1 = r.Value
				} else if ctx.Date() == d2 {
					seenRev2 = r.Value
				}
			}
			if s, ok := ctx.LatestSeries("USDKRW", ""); ok {
				seenMacro = s.Value
			}
			if s, ok := ctx.LatestSeries("FLOW_FOREIGN_NET_KRW", "005930"); ok {
				seenFlow = s.Value
			}
			return nil, nil
		},
	}
	res, err := Run(stream, strat, RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash,
		Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seenDates) != 2 || seenDates[0] != d1 || seenDates[1] != d2 {
		t.Fatalf("unexpected ctx dates (explicitDate must ignore fundamental/series): %+v", seenDates)
	}
	if seenRev1 != 300_000_000_000_000 || seenRev2 != 301_000_000_000_000 || seenMacro != 1450 || seenFlow != -200_000_000_000 {
		t.Fatalf("unexpected PIT values: rev1=%d rev2=%d macro=%d flow=%d", seenRev1, seenRev2, seenMacro, seenFlow)
	}
	if res.FinalLedger.Cash != initCash {
		t.Fatalf("unexpected cash change with idle bars: got %d want %d", res.FinalLedger.Cash.Ticks(), initCash.Ticks())
	}

	ptrBad, err := timeline.NewStream([]timeline.Fact{{
		TS: timeline.Timestamps{Event: evLag, Available: av1}, Seq: 1, Symbol: "005930", Kind: timeline.FactFundamental,
		Payload: &pit.FundamentalRecord{Symbol: "005930"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(ptrBad, strat, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1}); !errors.Is(err, ErrInvalidFactPayload) {
		t.Fatalf("pointer payload expected ErrInvalidFactPayload, got %v", err)
	}
	symBad, err := timeline.NewStream([]timeline.Fact{{
		TS: timeline.Timestamps{Event: evLag, Available: av1}, Seq: 1, Symbol: "000660", Kind: timeline.FactSeries,
		Payload: pit.SeriesRecord{Date: d2025, Series: "FLOW", Symbol: "005930", Unit: pit.UnitKRW, Value: 1, AvailableTs: av1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(symBad, strat, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1}); !errors.Is(err, ErrInvalidFactPayload) {
		t.Fatalf("mismatched symbol expected ErrInvalidFactPayload, got %v", err)
	}
	avBad, err := timeline.NewStream([]timeline.Fact{{
		TS: timeline.Timestamps{Event: evLag, Available: av2}, Seq: 1, Symbol: "005930", Kind: timeline.FactSeries,
		Payload: pit.SeriesRecord{Date: d2025, Series: "FLOW", Symbol: "005930", Unit: pit.UnitKRW, Value: 1, AvailableTs: av1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(avBad, strat, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1}); !errors.Is(err, ErrInvalidFactPayload) {
		t.Fatalf("mismatched AvailableTs expected ErrInvalidFactPayload, got %v", err)
	}
}

func TestWave8IntradayNXTSessionVIHaltAndSlippage(t *testing.T) {
	d := timeline.MakeDate(2026, time.April, 1)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }

	pre1 := instrument.NXTPreOpenMicros(d)
	pre2 := pre1 + 60_000_000
	after1 := instrument.NXTAfterOpenMicros(d)
	after2 := after1 + 60_000_000

	mkBar := func(seq uint64, startUs, avUs timeline.UtcMicros, sess instrument.Session, o, h, l, c int64, vi bool) timeline.Fact {
		return timeline.Fact{
			TS:  timeline.Timestamps{Event: timeline.NewEventTs(avUs), Available: timeline.NewAvailableTs(avUs)},
			Seq: seq, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				Interval: instrument.Interval1M, Session: sess, BarStartUs: startUs,
				RawOpen: p(o), RawHigh: p(h), RawLow: p(l), RawClose: p(c), PrevClose: p(70_000),
				Volume: q(10_000), IsVITriggered: vi, VerifiedRaw: true,
			},
		}
	}
	stream, err := timeline.NewStream([]timeline.Fact{
		mkBar(1, pre1, pre1+30_000_000, instrument.SessionNXTPre, 70_000, 70_200, 69_900, 70_100, false),
		mkBar(2, pre2, pre2+30_000_000, instrument.SessionNXTPre, 70_100, 70_300, 70_000, 70_200, true),
		mkBar(3, after1, after1+30_000_000, instrument.SessionNXTAfter, 70_200, 70_400, 70_100, 70_300, false),
		mkBar(4, after2, after2+30_000_000, instrument.SessionNXTAfter, 70_300, 70_500, 70_200, 70_400, false),
	})
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	costs := instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI)
	costs.SlippageBps = fixed.NewBps(10)
	costs.NXTSlippageExtraBps = fixed.NewBps(40)
	scaled, err := costs.Scaled(2)
	if err != nil || scaled.NXTSlippageExtraBps.Int64() != 80 {
		t.Fatalf("expected scaled NXTSlippageExtraBps=80, got %+v err=%v", scaled, err)
	}

	step := 0
	strat := &funcStrat{
		name: "nxt_vi_test",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			step++
			if step == 1 {
				return []execution.OrderRequest{
					{ClientOrderID: "gtc-vi", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderLimit, TIF: execution.TIFGTC, Qty: q(5), LimitPrice: p(72_000)},
					{ClientOrderID: "moc-skip", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, TIF: execution.TIFMOC, Qty: q(5)},
				}, nil
			}
			return nil, nil
		},
	}
	res, err := Run(stream, strat, RunConfig{Mode: execution.ModeBacktest, InitialCash: initCash, Costs: costs, FillDelayBars: 1})
	if err != nil || res.ConservationErr != nil {
		t.Fatalf("wave8 run err=%v cons=%v", err, res.ConservationErr)
	}
	if len(res.Fills) != 1 || res.Fills[0].Qty != q(5) {
		t.Fatalf("expected 1 GTC fill surviving VI halt onto NXT_AFTER (MOC skipped), got %+v", res.Fills)
	}
	wantSlip, _ := fixed.ApplySlippage(p(70_200), fixed.NewBps(50), true)
	if res.Fills[0].Price != wantSlip {
		t.Fatalf("expected NXT extra slippage fill %d, got %d", wantSlip.Ticks(), res.Fills[0].Price.Ticks())
	}
	if !instrument.CheckKRXVITrigger(p(70_000), p(71_500), fixed.NewBps(200)) {
		t.Fatalf("expected VI trigger at +2.14%% move")
	}
}

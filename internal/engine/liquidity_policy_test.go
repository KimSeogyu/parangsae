package engine

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func makeLiquidityTestBar(sym string, mkt instrument.Market, d timeline.Date, pxWon, vol int64, halted, limitUp bool) pit.MarketBar {
	p, _ := fixed.PriceFromInt(pxWon)
	prev := p
	if limitUp {
		prevWon := pxWon * 100 / 130
		prevWon = (prevWon / 5) * 5
		if prevWon <= 0 {
			prevWon = 5
		}
		prev, _ = fixed.PriceFromInt(prevWon)
	}
	v, _ := fixed.QtyFromInt(vol)
	return pit.MarketBar{
		Date:        d,
		Symbol:      sym,
		Market:      mkt,
		RawOpen:     p,
		RawHigh:     p,
		RawLow:      p,
		RawClose:    p,
		PrevClose:   prev,
		Volume:      v,
		IsHalted:    halted,
		VerifiedRaw: true,
	}
}

func makeLiquidityTestStream(t *testing.T, bars []pit.MarketBar) *timeline.Stream {
	t.Helper()
	facts := make([]timeline.Fact, len(bars))
	for i, b := range bars {
		closeUs := b.Date.KSTMarketCloseMicros()
		facts[i] = timeline.Fact{
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(closeUs),
				Available: timeline.NewAvailableTs(closeUs),
				Received:  timeline.NewReceivedTs(closeUs),
			},
			Seq:     uint64(i + 1),
			Symbol:  b.Symbol,
			Kind:    timeline.FactBar,
			Payload: b,
		}
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type liquidityOneShotStrat struct {
	buyDay timeline.Date
	orders []execution.OrderRequest
}

func (s *liquidityOneShotStrat) Name() string { return "liquidity_one_shot" }

func (s *liquidityOneShotStrat) OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error) {
	if ctx.Date() == s.buyDay {
		return s.orders, nil
	}
	return nil, nil
}

func TestLiquidityETFLPExemptsKRXETFVolumeCapAndProtectsMixedEquities(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.December, 2)
	d2 := timeline.MakeDate(2024, time.December, 3)
	bars := []pit.MarketBar{
		makeLiquidityTestBar("069500", instrument.MarketKRXETF, d1, 10_000, 10, false, false),
		makeLiquidityTestBar("005930", instrument.MarketKRXKOSPI, d1, 10_000, 10, false, false),
		makeLiquidityTestBar("069500", instrument.MarketKRXETF, d2, 10_000, 10, false, false),
		makeLiquidityTestBar("005930", instrument.MarketKRXKOSPI, d2, 10_000, 10, false, false),
	}
	stream := makeLiquidityTestStream(t, bars)
	qty100, _ := fixed.QtyFromInt(100)
	orders := []execution.OrderRequest{
		{
			ClientOrderID: "buy-etf",
			Symbol:        "069500",
			Market:        instrument.MarketKRXETF,
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty100,
			Date:          d1,
		},
		{
			ClientOrderID: "buy-kospi",
			Symbol:        "005930",
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           qty100,
			Date:          d1,
		},
	}
	initCash, _ := fixed.CashFromInt(100_000_000)

	capRes, err := Run(stream, &liquidityOneShotStrat{buyDay: d1, orders: orders}, RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		LiquidityPolicy:     instrument.LiquidityVolumeCap,
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1000),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := capRes.FinalLedger.Positions["069500"].Qty.WholeInt(); got != 1 {
		t.Fatalf("VolumeCap ETF qty = %d, want 1", got)
	}
	if got := capRes.FinalLedger.Positions["005930"].Qty.WholeInt(); got != 1 {
		t.Fatalf("VolumeCap KOSPI qty = %d, want 1", got)
	}
	if len(capRes.RejectedOrders) != 2 {
		t.Fatalf("VolumeCap rejected = %+v, want 2 partial rejections", capRes.RejectedOrders)
	}

	lpRes, err := Run(stream, &liquidityOneShotStrat{buyDay: d1, orders: orders}, RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		LiquidityPolicy:     instrument.LiquidityETFLP,
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1000),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := lpRes.FinalLedger.Positions["069500"].Qty.WholeInt(); got != 100 {
		t.Fatalf("ETFLP ETF qty = %d, want 100", got)
	}
	if got := lpRes.FinalLedger.Positions["005930"].Qty.WholeInt(); got != 1 {
		t.Fatalf("ETFLP mixed KOSPI qty = %d, want 1 (protected by VolumeCap)", got)
	}
	if len(lpRes.RejectedOrders) != 1 || lpRes.RejectedOrders[0].Symbol != "005930" || lpRes.RejectedOrders[0].Reason != "partial_fill_participation_cap" {
		t.Fatalf("ETFLP mixed rejected = %+v, want only 005930 partial_fill_participation_cap", lpRes.RejectedOrders)
	}
}

func TestLiquidityETFLPEnforcesHygieneAndCashBounds(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.December, 2)
	d2 := timeline.MakeDate(2024, time.December, 3)
	bars := []pit.MarketBar{
		makeLiquidityTestBar("069500", instrument.MarketKRXETF, d1, 10_000, 1_000, false, false),
		makeLiquidityTestBar("101280", instrument.MarketKRXETF, d1, 10_000, 1_000, false, false),
		makeLiquidityTestBar("114260", instrument.MarketKRXETF, d1, 10_000, 1_000, false, false),
		makeLiquidityTestBar("069500", instrument.MarketKRXETF, d2, 10_000, 0, true, false),
		makeLiquidityTestBar("101280", instrument.MarketKRXETF, d2, 13_000, 10, false, true),
		makeLiquidityTestBar("114260", instrument.MarketKRXETF, d2, 10_000, 10, false, false),
	}
	stream := makeLiquidityTestStream(t, bars)
	q100, _ := fixed.QtyFromInt(100)
	qHuge, _ := fixed.QtyFromInt(50_000)
	orders := []execution.OrderRequest{
		{ClientOrderID: "halted-etf", Symbol: "069500", Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q100, Date: d1},
		{ClientOrderID: "limitup-etf", Symbol: "101280", Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q100, Date: d1},
		{ClientOrderID: "cash-exceed-etf", Symbol: "114260", Market: instrument.MarketKRXETF, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qHuge, Date: d1},
	}
	initCash, _ := fixed.CashFromInt(10_000_000)
	res, err := Run(stream, &liquidityOneShotStrat{buyDay: d1, orders: orders}, RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		LiquidityPolicy:     instrument.LiquidityETFLP,
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1000),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fills) != 0 {
		t.Fatalf("expected 0 fills when hygiene/cash fail, got %d", len(res.Fills))
	}
	gotReasons := map[string]string{}
	for _, r := range res.RejectedOrders {
		gotReasons[r.Symbol] = r.Reason
	}
	if gotReasons["069500"] != "halted" {
		t.Fatalf("069500 reason = %q, want halted", gotReasons["069500"])
	}
	if gotReasons["101280"] != "limit_up_lock" {
		t.Fatalf("101280 reason = %q, want limit_up_lock", gotReasons["101280"])
	}
	if gotReasons["114260"] != ledger.ErrInsufficientCash.Error() {
		t.Fatalf("114260 reason = %q, want %q", gotReasons["114260"], ledger.ErrInsufficientCash.Error())
	}
}

func TestLiquidityETFLPExemptsAutoCover(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.December, 2)
	d2 := timeline.MakeDate(2024, time.December, 3)
	d3 := timeline.MakeDate(2024, time.December, 5)
	bars := []pit.MarketBar{
		makeLiquidityTestBar("069500", instrument.MarketKRXETF, d1, 10_000, 1_000, false, false),
		makeLiquidityTestBar("069500", instrument.MarketKRXETF, d2, 10_000, 1_000, false, false),
		makeLiquidityTestBar("069500", instrument.MarketKRXETF, d3, 10_000, 10, false, false),
	}
	stream := makeLiquidityTestStream(t, bars)
	q50, _ := fixed.QtyFromInt(50)
	orders := []execution.OrderRequest{
		{
			ClientOrderID: "short-etf",
			Symbol:        "069500",
			Market:        instrument.MarketKRXETF,
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			Qty:           q50,
			Date:          d1,
			LocateID:      "LOC-ETF-1",
		},
	}
	initCash, _ := fixed.CashFromInt(100_000_000)

	capRes, err := Run(stream, &liquidityOneShotStrat{buyDay: d1, orders: orders}, RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		LiquidityPolicy:     instrument.LiquidityVolumeCap,
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1000),
		AllowShort:          true,
		ShortMaturityDays:   1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sp := capRes.FinalLedger.ShortPositions["069500"]; sp == nil || sp.Qty.WholeInt() != 49 {
		t.Fatalf("VolumeCap remaining short = %+v, want 49 after 1-share capped autocover", sp)
	}

	lpRes, err := Run(stream, &liquidityOneShotStrat{buyDay: d1, orders: orders}, RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		LiquidityPolicy:     instrument.LiquidityETFLP,
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1000),
		AllowShort:          true,
		ShortMaturityDays:   1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sp := lpRes.FinalLedger.ShortPositions["069500"]; sp != nil && !sp.Qty.IsZero() {
		t.Fatalf("ETFLP remaining short = %+v, want 0 (full autocover)", sp)
	}
}

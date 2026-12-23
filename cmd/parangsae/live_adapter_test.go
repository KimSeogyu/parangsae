package main

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWave7LiveAdapterPreDispatchGuardAndParity(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2026, time.April, 1)
	av1 := timeline.NewAvailableTs(d1.KSTMarketCloseMicros())
	p70, _ := fixed.PriceFromInt(70_000)
	q100, _ := fixed.QtyFromInt(100_000)
	bar := pit.MarketBar{
		Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
		RawOpen: p70, RawHigh: p70, RawLow: p70, RawClose: p70, PrevClose: p70,
		Volume: q100, VerifiedRaw: true,
	}

	if _, err := prepareLiveOrder(execution.OrderRequest{Symbol: "005930", Type: execution.OrderStop, TIF: execution.TIFDay, Qty: q100}, liveOrderParams{approvalEpoch: 1, latestBar: bar, nowUs: av1.Micros(), seq: 1}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("expected pre-dispatch rejection for OrderStop, got %v", err)
	}
	if _, err := prepareLiveOrder(execution.OrderRequest{Symbol: "005930", Type: execution.OrderMarket, TIF: execution.TIFMOC, Qty: q100}, liveOrderParams{approvalEpoch: 1, latestBar: bar, nowUs: av1.Micros(), seq: 1}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("expected pre-dispatch rejection for TIFMOC, got %v", err)
	}
	prepared, err := prepareLiveOrder(execution.OrderRequest{ClientOrderID: "bb-buy:005930", Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q100}, liveOrderParams{approvalEpoch: 7, latestBar: bar, nowUs: av1.Micros(), seq: 42})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.ApprovalEpoch != 7 || prepared.ExpectedPrice != p70 || prepared.TIF != execution.TIFDay || prepared.IntentID == "" || prepared.ClientOrderID != "intent:bb-buy:005930:42" {
		t.Fatalf("unexpected prepared live order: %+v", prepared)
	}

	initCash, _ := fixed.CashFromInt(50_000_000)
	pd, err := (buyback.Parser{}).Parse(event.DisclosureInput{RceptNo: "20260401000001", RceptDt: "20260401", StockCode: "005930", CorpName: "삼성전자", ReportName: "주식소각결정(자기주식)", PlainText: "소각할 주식수 100,000주 소각예정금액 70억원"})
	if err != nil {
		t.Fatal(err)
	}
	facts := []timeline.Fact{
		{TS: timeline.Timestamps{Event: timeline.NewEventTs(av1.Micros()), Available: av1}, Seq: 1, Symbol: "005930", Kind: timeline.FactBar, Payload: bar},
		event.ToDisclosureFact(pd, 2),
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	btFactory, _ := resolveStrategyFactory("buyback_cliff")
	btRes, err := engine.Run(stream, btFactory(), engine.RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash,
		Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	liveFactory, _ := resolveStrategyFactory("buyback_cliff")
	adapter := newLiveStrategyAdapter(liveFactory())
	liveOrders, err := adapter.EvaluateCycle(liveEvalRequest{led: ledger.New(initCash, ledger.AccountingFIFO), availableCashTicks: initCash.Ticks(), decision: timeline.NewDecisionTime(av1.Micros()), date: d1, facts: facts})
	if err != nil {
		t.Fatal(err)
	}
	if len(btRes.Decisions) != 1 || len(liveOrders) != 1 || liveOrders[0].ClientOrderID != btRes.Decisions[0].Orders[0].ClientOrderID || liveOrders[0].Qty != btRes.Decisions[0].Orders[0].Qty {
		t.Fatalf("buyback_cliff backtest/live parity mismatch: bt=%+v live=%+v", btRes.Decisions, liveOrders)
	}
	clamped := clampedLiveLedger(ledger.New(initCash, ledger.AccountingFIFO), 1_000_000*fixed.Scale)
	if clamped.Cash.Ticks() != 1_000_000*fixed.Scale {
		t.Fatalf("expected cash clamp, got %d", clamped.Cash.Ticks())
	}
}

func TestHardening_LiveAdapterAtomicityIdempotencyAndOrderValidation(t *testing.T) {
	t.Parallel()
	d1 := timeline.MakeDate(2026, time.April, 1)
	av1 := timeline.NewAvailableTs(d1.KSTMarketCloseMicros())
	p70, _ := fixed.PriceFromInt(70_000)
	q10, _ := fixed.QtyFromInt(10)
	q0, _ := fixed.NewQty(0)
	goodBar := pit.MarketBar{
		Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
		RawOpen: p70, RawHigh: p70, RawLow: p70, RawClose: p70, PrevClose: p70,
		Volume: q10, VerifiedRaw: true,
	}
	haltedBar := pit.MarketBar{
		Date: d1, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
		RawOpen: p70, RawHigh: p70, RawLow: p70, RawClose: p70, PrevClose: p70,
		Volume: q0, IsHalted: true, VerifiedRaw: false,
	}

	if _, err := prepareLiveOrder(execution.OrderRequest{Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10}, liveOrderParams{approvalEpoch: 1, latestBar: haltedBar, nowUs: av1.Micros(), seq: 1}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("prepareLiveOrder must reject halted/unverified bar, got %v", err)
	}
	if _, err := prepareLiveOrder(execution.OrderRequest{Symbol: "005930", Side: ledger.Side(99), Type: execution.OrderMarket, Qty: q10}, liveOrderParams{approvalEpoch: 1, latestBar: goodBar, nowUs: av1.Micros(), seq: 1}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("prepareLiveOrder must reject invalid side, got %v", err)
	}
	if _, err := prepareLiveOrder(execution.OrderRequest{Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q0}, liveOrderParams{approvalEpoch: 1, latestBar: goodBar, nowUs: av1.Micros(), seq: 1}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("prepareLiveOrder must reject zero qty, got %v", err)
	}
	if _, err := prepareLiveOrder(execution.OrderRequest{IntentID: " int:1 ", Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10}, liveOrderParams{approvalEpoch: 1, latestBar: goodBar, nowUs: av1.Micros(), seq: 5}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("prepareLiveOrder must reject untrimmed IntentID, got %v", err)
	}
	if _, err := prepareLiveOrder(execution.OrderRequest{IntentID: "   ", Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10}, liveOrderParams{approvalEpoch: 1, latestBar: goodBar, nowUs: av1.Micros(), seq: 5}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("prepareLiveOrder must reject whitespace-only IntentID, got %v", err)
	}
	if _, err := prepareLiveOrder(execution.OrderRequest{ClientOrderID: " cid:1 ", Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10}, liveOrderParams{approvalEpoch: 1, latestBar: goodBar, nowUs: av1.Micros(), seq: 5}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("prepareLiveOrder must reject untrimmed ClientOrderID, got %v", err)
	}
	if _, err := prepareLiveOrder(execution.OrderRequest{Symbol: " 005930 ", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10}, liveOrderParams{approvalEpoch: 1, latestBar: goodBar, nowUs: av1.Micros(), seq: 5}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("prepareLiveOrder must reject untrimmed Symbol, got %v", err)
	}
	if _, err := prepareLiveOrder(execution.OrderRequest{Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10, ReduceOnly: true}, liveOrderParams{approvalEpoch: 1, latestBar: goodBar, nowUs: av1.Micros(), seq: 5}); !errors.Is(err, execution.ErrInvalidOrder) {
		t.Fatalf("prepareLiveOrder must reject ReduceOnly SideBuy for KIS, got %v", err)
	}

	initCash, _ := fixed.CashFromInt(50_000_000)
	liveFactory, _ := resolveStrategyFactory("buyback_cliff")
	adapter := newLiveStrategyAdapter(liveFactory())

	barFact := timeline.Fact{TS: timeline.Timestamps{Event: timeline.NewEventTs(av1.Micros()), Available: av1}, Seq: 1, Symbol: "005930", Kind: timeline.FactBar, Payload: goodBar}
	badFact := timeline.Fact{TS: timeline.Timestamps{Event: timeline.NewEventTs(av1.Micros()), Available: av1}, Seq: 2, Symbol: "005930", Kind: timeline.FactFundamental, Payload: "wrong_type"}
	if _, err := adapter.EvaluateCycle(liveEvalRequest{led: ledger.New(initCash, ledger.AccountingFIFO), availableCashTicks: initCash.Ticks(), decision: timeline.NewDecisionTime(av1.Micros()), date: d1, facts: []timeline.Fact{barFact, badFact}}); err == nil {
		t.Fatalf("expected error on bad second fact")
	}
	if _, ok := adapter.feed.LatestBar("005930"); ok {
		t.Fatalf("EvaluateCycle must be atomic and not commit first fact when second fact fails")
	}

	acausalFact := timeline.Fact{TS: timeline.Timestamps{Event: timeline.NewEventTs(av1.Micros() + 100), Available: av1}, Seq: 3, Symbol: "005930", Kind: timeline.FactBar, Payload: goodBar}
	if _, err := adapter.EvaluateCycle(liveEvalRequest{led: ledger.New(initCash, ledger.AccountingFIFO), availableCashTicks: initCash.Ticks(), decision: timeline.NewDecisionTime(av1.Micros()), date: d1, facts: []timeline.Fact{acausalFact}}); !errors.Is(err, timeline.ErrAcausalTimestamp) {
		t.Fatalf("expected ErrAcausalTimestamp, got %v", err)
	}

	pd, err := (buyback.Parser{}).Parse(event.DisclosureInput{RceptNo: "20260401000001", RceptDt: "20260401", StockCode: "005930", CorpName: "삼성전자", ReportName: "주식소각결정(자기주식)", PlainText: "소각할 주식수 100,000주 소각예정금액 70억원"})
	if err != nil {
		t.Fatal(err)
	}
	goodSnapshot := []timeline.Fact{barFact, event.ToDisclosureFact(pd, 2)}
	if _, err := adapter.EvaluateCycle(liveEvalRequest{led: ledger.New(initCash, ledger.AccountingFIFO), availableCashTicks: initCash.Ticks(), decision: timeline.NewDecisionTime(av1.Micros()), date: d1, facts: goodSnapshot}); err != nil {
		t.Fatalf("cycle after rejected acausal fact must succeed (no permanent poisoning): %v", err)
	}
	if _, err := adapter.EvaluateCycle(liveEvalRequest{led: ledger.New(initCash, ledger.AccountingFIFO), availableCashTicks: initCash.Ticks(), decision: timeline.NewDecisionTime(av1.Micros()), date: d1, facts: goodSnapshot}); err != nil {
		t.Fatalf("re-ingesting identical snapshot facts across consecutive cycles must be idempotent: %v", err)
	}
}

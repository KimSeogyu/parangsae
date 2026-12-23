package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type liveAdapterReplay struct {
	strat   engine.Strategy
	ad      *liveStrategyAdapter
	prev    *liveAdapterState
	anchor  timeline.Date
	session timeline.Date
	byDay   map[timeline.Date]liveAdapterDay
	days    []timeline.Date
	spec    liveReplaySpec
}

func (rp liveAdapterReplay) steps() [][]timeline.Date {
	warmup := 0
	for rp.spec.singleStepWarmup && warmup < len(rp.days) && !rp.days[warmup].After(rp.anchor) {
		warmup++
	}
	out := make([][]timeline.Date, 0, len(rp.days)-warmup+1)
	if warmup > 0 {
		out = append(out, rp.days[:warmup])
	}
	for i := warmup; i < len(rp.days); i++ {
		out = append(out, rp.days[i:i+1])
	}
	return out
}

func (rp liveAdapterReplay) stepBars(step []timeline.Date) []pit.MarketBar {
	var bars []pit.MarketBar
	for _, day := range step {
		bars = append(bars, rp.byDay[day].bars...)
	}
	return bars
}

func (rp liveAdapterReplay) stepFacts(step []timeline.Date, seq *uint64) []timeline.Fact {
	var facts []timeline.Fact
	for _, day := range step {
		facts = append(facts, liveAdapterDayFacts(day, rp.byDay[day], seq)...)
	}
	return facts
}

func (r *liveRunner) pendingOrdersBySymbol() map[string]int {
	out := make(map[string]int)
	for _, e := range r.uniqueWALOrderEntries() {
		if e.Symbol != "" && isLiveOrderActiveAtVenue(e) {
			out[e.Symbol]++
		}
	}
	return out
}

func (r *liveRunner) adapterSymbolHistory(ctx context.Context, m liveUniverseMember) (liveSymbolHistory, bool, error) {
	if hist, fetched := r.adapterFetch.history[m.symbol]; fetched {
		return hist, true, nil
	}
	window := r.adapterFetch.window
	from, to := window.from, window.to
	dual, err := r.adapter.bars.FetchDailyDualOHLCV(ctx, kis.DualOHLCVRequest{Symbol: m.symbol, Market: m.market, FromDate: from, ToDate: to})
	if err != nil {
		return liveSymbolHistory{}, false, fmt.Errorf("fetch daily bars for %s (%d of %d symbols fetched for this session): %w", m.symbol, len(r.adapterFetch.history), len(r.adapter.universe), err)
	}
	symBars := make([]pit.MarketBar, 0, len(dual))
	hasLast := false
	for _, db := range dual {
		b := db.Bar
		if b.Symbol != m.symbol || b.Market != m.market || b.Date.Before(from) || b.Date.After(to) {
			return liveSymbolHistory{}, false, fmt.Errorf("daily bar provider returned %s/%d on %s outside the requested %s %s..%s", b.Symbol, b.Market, b.Date.ISO(), m.symbol, from.ISO(), to.ISO())
		}
		if b.Date == to {
			hasLast = true
		}
		symBars = append(symBars, b)
	}
	if !hasLast {
		return liveSymbolHistory{}, false, nil
	}
	hist := liveSymbolHistory{bars: symBars}
	if window.totalReturn {
		if hist, err = totalReturnSymbolHistory(m, window, dual); err != nil {
			return liveSymbolHistory{}, false, err
		}
	}
	r.adapterFetch.history[m.symbol] = hist
	return hist, true, nil
}

func (r *liveRunner) fetchAdapterSessions(ctx context.Context, window liveAdapterWindow) (map[timeline.Date]liveAdapterDay, []timeline.Date, error) {
	if r.adapterFetch == nil || r.adapterFetch.window != window {
		r.adapterFetch = &liveAdapterFetch{window: window, history: make(map[string]liveSymbolHistory)}
	}
	byDay := make(map[timeline.Date]liveAdapterDay)
	var unpublished []string
	for _, m := range r.adapter.universe {
		hist, published, err := r.adapterSymbolHistory(ctx, m)
		if err != nil {
			return nil, nil, err
		}
		if !published {
			unpublished = append(unpublished, m.symbol)
			continue
		}
		for _, b := range hist.bars {
			day := byDay[b.Date]
			byDay[b.Date] = liveAdapterDay{bars: append(day.bars, b), actions: append(day.actions, hist.actions[b.Date]...)}
		}
	}
	if len(unpublished) > 0 {
		return nil, nil, fmt.Errorf("live adapter: session %s daily bar not published yet for %s (%d of %d universe symbols); a halted session still has a row, so the decision waits", window.to.ISO(), strings.Join(unpublished, ","), len(unpublished), len(r.adapter.universe))
	}
	days := make([]timeline.Date, 0, len(byDay))
	for d := range byDay {
		days = append(days, d)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Before(days[j]) })
	return byDay, days, nil
}

func (r *liveRunner) replayAdapterSessions(rp liveAdapterReplay) ([]execution.OrderRequest, error) {
	led := r.led.Clone()
	if err := led.SettlePending(rp.session); err != nil {
		return nil, err
	}
	cashTicks := r.availableCashAfterActiveBuys(led.Cash.Ticks())
	warmup := newWarmupHoldings(led, rp.spec)
	restored := rp.prev == nil
	var seq uint64
	var orders []execution.OrderRequest
	for _, step := range rp.steps() {
		day := step[len(step)-1]
		warmup.observe(rp.stepBars(step))
		if !restored && day.After(rp.anchor) {
			if err := importLiveAdapterPathState(rp.strat, rp.prev.path); err != nil {
				return nil, err
			}
			restored = true
		}
		held := led
		var pending map[string]int
		if day == rp.session {
			pending = r.pendingOrdersBySymbol()
		} else {
			held = warmup.heldOn(day)
		}
		out, err := rp.ad.EvaluateCycle(liveEvalRequest{
			led: held, availableCashTicks: cashTicks, decision: timeline.NewDecisionTime(day.KSTMarketCloseMicros()),
			date: day, facts: rp.stepFacts(step, &seq), pendingBySym: pending,
		})
		if err != nil {
			return nil, fmt.Errorf("live adapter decision %s: %w", day.ISO(), err)
		}
		if day == rp.session {
			orders = out
		}
	}
	return orders, nil
}

func (r *liveRunner) intentSubmitted(intentID string) bool {
	for _, e := range r.uniqueWALOrderEntries() {
		if e.IntentID == intentID {
			return true
		}
	}
	return false
}

func (r *liveRunner) warnExpiredAdapterBook(prev *liveAdapterState) {
	if prev == nil {
		return
	}
	for _, o := range prev.book {
		intent := liveAdapterIntentID(prev.strategy, prev.decidedThrough, o)
		if !r.intentSubmitted(intent) {
			r.logger.Warn("live adapter order expired unsent: its auction window passed without a dispatch", "intent_id", intent, "target_session", instrument.AddKRXTradingDays(prev.decidedThrough, 1).ISO())
		}
	}
}

func (r *liveRunner) decideAdapterSession(ctx context.Context, session timeline.Date) error {
	if err := requireHoldingsInUniverse(r.led, r.adapter.universe); err != nil {
		return err
	}
	prev := r.state.adapter
	anchor := instrument.AddKRXTradingDays(session, -1)
	if prev != nil {
		if prev.strategy != r.strategyName {
			return fmt.Errorf("live adapter: ledger-state belongs to %s, runner is %s", prev.strategy, r.strategyName)
		}
		if !prev.decidedThrough.Before(session) {
			return nil
		}
		anchor = prev.decidedThrough
	}
	strat := r.adapter.factory()
	spec := liveReplaySpecOf(strat)
	byDay, days, err := r.fetchAdapterSessions(ctx, liveAdapterWindow{
		from: instrument.AddKRXTradingDays(anchor, -(spec.warmupSessions - 1)), to: session, totalReturn: spec.totalReturn,
	})
	if err != nil {
		return err
	}
	ad := newLiveStrategyAdapter(strat)
	orders, err := r.replayAdapterSessions(liveAdapterReplay{strat: strat, ad: ad, prev: prev, anchor: anchor, session: session, byDay: byDay, days: days, spec: spec})
	if err != nil {
		return err
	}
	path, err := exportLiveAdapterPathState(strat)
	if err != nil {
		return err
	}
	book, err := r.buildAdapterBook(ad, session, orders)
	if err != nil {
		return err
	}
	r.warnExpiredAdapterBook(prev)
	r.warnRestartedTrailingStops(prev, path)
	r.state.adapter = &liveAdapterState{strategy: strat.Name(), decidedThrough: session, path: path, book: book}
	return nil
}

func validateAdapterRoute(o execution.OrderRequest) error {
	if o.Type != execution.OrderMarket || (o.TIF != execution.TIFDay && o.TIF != execution.TIFMOC) || o.LocateID != "" || !o.LimitPrice.IsZero() || !o.StopPrice.IsZero() {
		return fmt.Errorf("%w: live adapter cannot route %s order type=%d tif=%d", execution.ErrInvalidOrder, o.Symbol, o.Type, o.TIF)
	}
	if o.Qty.Ticks() <= 0 || o.Qty.Ticks()%fixed.Scale != 0 {
		return fmt.Errorf("%w: live adapter order for %s has non-whole qty %d", execution.ErrInvalidOrder, o.Symbol, o.Qty.Ticks())
	}
	return nil
}

func (r *liveRunner) capAdapterBuy(o liveAdapterOrder, session timeline.Date) (liveAdapterOrder, bool, error) {
	if o.side != ledger.SideBuy || o.reduceOnly || r.maxOrderKRW.Ticks() <= 0 {
		return o, true, nil
	}
	maxShares := r.maxOrderKRW.Ticks() / o.expected.Ticks()
	if o.qty.WholeInt() <= maxShares {
		return o, true, nil
	}
	if maxShares <= 0 {
		r.logger.Warn("live adapter buy dropped: one share exceeds --max-order-krw", "symbol", o.symbol, "session", session.ISO(), "expected_price_ticks", o.expected.Ticks(), "max_order_ticks", r.maxOrderKRW.Ticks())
		return o, false, nil
	}
	capped, err := fixed.QtyFromInt(maxShares)
	if err != nil {
		return o, false, err
	}
	r.logger.Warn("capped live adapter buy at --max-order-krw; live size now differs from the court decision", "symbol", o.symbol, "session", session.ISO(), "court_qty_whole", o.qty.WholeInt(), "live_qty_whole", maxShares)
	o.qty = capped
	return o, true, nil
}

func (r *liveRunner) buildAdapterBook(ad *liveStrategyAdapter, session timeline.Date, orders []execution.OrderRequest) ([]liveAdapterOrder, error) {
	var book []liveAdapterOrder
	for _, o := range orders {
		if err := validateAdapterRoute(o); err != nil {
			return nil, err
		}
		bar, ok := ad.feed.LatestBar(o.Symbol)
		if !ok || !isValidLiveReferenceBar(bar, o.Symbol) {
			r.logger.Warn("live adapter order dropped: latest bar is halted, delisted or unverified", "symbol", o.Symbol, "session", session.ISO())
			continue
		}
		entry := liveAdapterOrder{symbol: o.Symbol, market: o.Market, side: o.Side, tif: o.TIF, qty: o.Qty, expected: o.ExpectedPrice, reduceOnly: o.ReduceOnly}
		if entry.market == 0 {
			entry.market = bar.Market
		}
		if entry.expected.IsZero() {
			entry.expected = bar.RawClose
		}
		entry, keep, err := r.capAdapterBuy(entry, session)
		if err != nil {
			return nil, err
		}
		if keep {
			book = append(book, entry)
		}
	}
	return book, nil
}

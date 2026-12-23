package main

import (
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type longShortPairStrat struct {
	lookback int
	holdDays int
	locateID string
	hist     *barHistory
	exitDate map[string]timeline.Date
}

func (*longShortPairStrat) Name() string { return "kr_long_short_pair_v1" }

func (s *longShortPairStrat) buildPairExits(ctx *engine.CausalContext) []execution.OrderRequest {
	today := ctx.Date()
	var orders []execution.OrderRequest
	for _, sym := range ctx.HeldSymbols() {
		exp, ok := s.exitDate[sym]
		qty := ctx.PositionQty(sym)
		if !ok || today.Before(exp) || ctx.HasPendingOrder(sym) || qty.IsZero() {
			continue
		}
		mkt := instrument.MarketKRXKOSPI
		if bar, has := ctx.LatestBar(sym); has {
			mkt = resolveBarMarket(bar)
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("lsp-exit-long:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym, Market: mkt, Side: ledger.SideSell, Type: execution.OrderMarket,
			Qty: qty, Date: today, ReduceOnly: true,
		})
	}
	for _, sym := range ctx.ShortHeldSymbols() {
		exp, ok := s.exitDate[sym]
		qty := ctx.ShortPositionQty(sym)
		if !ok || today.Before(exp) || ctx.HasPendingOrder(sym) || qty.IsZero() {
			continue
		}
		mkt := instrument.MarketKRXKOSPI
		if bar, has := ctx.LatestBar(sym); has {
			mkt = resolveBarMarket(bar)
		}
		orders = append(orders, execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("lsp-cover-short:%s:%d", sym, ctx.DecisionTime().Micros()),
			Symbol:        sym, Market: mkt, Side: ledger.SideBuy, Type: execution.OrderMarket,
			Qty: qty, Date: today, ReduceOnly: true,
		})
	}
	return orders
}

func (s *longShortPairStrat) pickPairSymbols() (string, string, bool) {
	type ranked struct {
		sym string
		ret int64
	}
	var cands []ranked
	for _, sym := range s.hist.symbols() {
		if ret, ok := s.hist.windowReturnBps(sym, s.lookback, 0); ok {
			cands = append(cands, ranked{sym: sym, ret: ret})
		}
	}
	if len(cands) < 2 {
		return "", "", false
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].ret != cands[j].ret {
			return cands[i].ret > cands[j].ret
		}
		return cands[i].sym < cands[j].sym
	})
	if cands[0].ret <= cands[len(cands)-1].ret {
		return "", "", false
	}
	return cands[0].sym, cands[len(cands)-1].sym, true
}

func (s *longShortPairStrat) tryPairLeg(ctx *engine.CausalContext, sym string, remCash int64, isShort bool) (execution.OrderRequest, int64, bool) {
	bar, ok := ctx.LatestBar(sym)
	if !ok || !bar.VerifiedRaw || bar.RawClose.Ticks() <= 0 {
		return execution.OrderRequest{}, 0, false
	}
	qty, reserved, ok := sizeFiveSlotEntry(remCash, bar.RawClose)
	if !ok {
		return execution.OrderRequest{}, 0, false
	}
	s.exitDate[sym] = instrument.AddKRXTradingDays(ctx.Date(), s.holdDays)
	side, prefix, locate := ledger.SideBuy, "lsp-long", ""
	if isShort {
		side, prefix, locate = ledger.SideSell, "lsp-short", s.locateID
	}
	return execution.OrderRequest{
		ClientOrderID: fmt.Sprintf("%s:%s:%d", prefix, sym, ctx.DecisionTime().Micros()),
		Symbol:        sym, Market: resolveBarMarket(bar), Side: side, Type: execution.OrderMarket,
		Qty: qty, ExpectedPrice: bar.RawClose, Date: ctx.Date(), LocateID: locate,
	}, reserved, true
}

func (s *longShortPairStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if s.hist == nil {
		s.hist = newBarHistory(s.lookback + 2)
		s.exitDate = make(map[string]timeline.Date)
	}
	s.hist.ingest(ctx, false)
	for sym := range s.exitDate {
		if ctx.PositionQty(sym).IsZero() && ctx.ShortPositionQty(sym).IsZero() && !ctx.HasPendingOrder(sym) {
			delete(s.exitDate, sym)
		}
	}
	orders := s.buildPairExits(ctx)
	if len(ctx.HeldSymbols()) > 0 || len(ctx.ShortHeldSymbols()) > 0 {
		return orders, nil
	}
	longSym, shortSym, ok := s.pickPairSymbols()
	if !ok || longSym == shortSym || ctx.HasPendingOrder(longSym) || ctx.HasPendingOrder(shortSym) {
		return orders, nil
	}
	remCash := ctx.Cash().Ticks()
	if ord, reserved, ok := s.tryPairLeg(ctx, longSym, remCash, false); ok {
		remCash -= reserved
		orders = append(orders, ord)
	}
	if ord, _, ok := s.tryPairLeg(ctx, shortSym, remCash, true); ok {
		orders = append(orders, ord)
	}
	return orders, nil
}

package main

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"parangsae/internal/broker/kis"
	"parangsae/internal/event"
	"parangsae/internal/event/rights"
	"parangsae/internal/event/tender"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
)

func resolveLiveStrategy(raw string) (string, event.Parser, error) {
	switch strings.TrimSpace(raw) {
	case "tender":
		return (&tenderExchangeStrat{minDiscountBps: 100}).Name(), tender.Parser{}, nil
	case "rights":
		return (&rightsExchangeStrat{}).Name(), rights.Parser{}, nil
	default:
		return "", nil, fmt.Errorf("unknown or unsupported live --strategy %q", raw)
	}
}

type liveQuoteProvider interface {
	FetchSymbolMeta(ctx context.Context, symbol string) (kis.SymbolMeta, error)
	FetchCurrentPrice(ctx context.Context, symbol string) (fixed.Price, error)
}

type bootstrapPosReq struct {
	sym   string
	qty   fixed.Qty
	today timeline.Date
}

func fetchBootstrapPosition(ctx context.Context, quotes liveQuoteProvider, req bootstrapPosReq) (*ledger.Position, int64, error) {
	var px fixed.Price
	var basisTicks int64
	if quotes != nil {
		fetched, err := quotes.FetchCurrentPrice(ctx, req.sym)
		if err != nil {
			return nil, 0, fmt.Errorf("fetch bootstrap price for %s: %w", req.sym, err)
		}
		if fetched.Ticks() > 0 {
			notional, err := fixed.CalcNotional(fetched, req.qty)
			if err != nil {
				return nil, 0, err
			}
			px, basisTicks = fetched, notional.Ticks()
		}
	}
	return &ledger.Position{
		Symbol: req.sym, Qty: req.qty, CostBasisTicks: basisTicks,
		Lots: []ledger.TaxLot{{Qty: req.qty, CostPrice: px, CostBasisTicks: basisTicks, AcquiredDate: req.today}},
	}, basisTicks, nil
}

func bootstrapLedgerFromBroker(ctx context.Context, port execution.ExecutionPort, quotes liveQuoteProvider, todayDate timeline.Date) (*ledger.Ledger, error) {
	acct, err := port.FetchAccountState(ctx)
	if err != nil {
		return nil, err
	}
	if len(acct.OpenOrders) > 0 {
		return nil, fmt.Errorf("broker has %d open order(s); cancel open orders before --bootstrap-from-broker", len(acct.OpenOrders))
	}
	bootCash := acct.Cash
	if acct.HasSettledT2Cash {
		bootCash = acct.SettledT2Cash
	}
	led := ledger.New(bootCash, ledger.AccountingFIFO)
	if len(acct.Positions) == 0 {
		return led, nil
	}
	syms := make([]string, 0, len(acct.Positions))
	for sym, q := range acct.Positions {
		if q.Ticks() > 0 {
			syms = append(syms, sym)
		}
	}
	sort.Strings(syms)
	initTicks := bootCash.Ticks()
	for _, sym := range syms {
		pos, basisTicks, err := fetchBootstrapPosition(ctx, quotes, bootstrapPosReq{sym: sym, qty: acct.Positions[sym], today: todayDate})
		if err != nil {
			return nil, err
		}
		initTicks, err = fixed.CheckedAdd(initTicks, basisTicks)
		if err != nil {
			return nil, err
		}
		led.Positions[sym] = pos
	}
	led.InitialCash = fixed.NewCash(initTicks)
	return led, nil
}

func livePosQty(led *ledger.Ledger, sym string) fixed.Qty {
	if led == nil {
		return fixed.Qty{}
	}
	if pos := led.Positions[sym]; pos != nil {
		return pos.Qty
	}
	return fixed.Qty{}
}

func liveHeldSymbols(led *ledger.Ledger) []string {
	if led == nil || len(led.Positions) == 0 {
		return nil
	}
	out := make([]string, 0, len(led.Positions))
	for sym, pos := range led.Positions {
		if pos != nil && !pos.Qty.IsZero() {
			out = append(out, sym)
		}
	}
	sort.Strings(out)
	return out
}

func sizeLiveEntry(remCashTicks int64, spot fixed.Price, maxOrderKRW fixed.Notional) (fixed.Qty, int64, bool) {
	qty, reservedTicks, ok := sizeFiveSlotEntry(remCashTicks, spot)
	if !ok || maxOrderKRW.Ticks() <= 0 {
		return qty, reservedTicks, ok
	}
	notional, err := fixed.CalcNotional(spot, qty)
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	if notional.Ticks() <= maxOrderKRW.Ticks() {
		return qty, reservedTicks, true
	}
	maxShares := maxOrderKRW.Ticks() / spot.Ticks()
	if maxShares <= 0 {
		return fixed.Qty{}, 0, false
	}
	unitCostTicks, err := fixed.MulDivCeil(spot.Ticks(), fixed.BpsDenom+buyReserveHeadroomBps, fixed.BpsDenom)
	if err != nil || unitCostTicks <= 0 {
		return fixed.Qty{}, 0, false
	}
	clampedQty, err := fixed.QtyFromInt(maxShares)
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	clampedReserved, err := fixed.CheckedMul(maxShares, unitCostTicks)
	if err != nil || clampedReserved <= 0 || clampedReserved > remCashTicks {
		return fixed.Qty{}, 0, false
	}
	return clampedQty, clampedReserved, true
}

type liveRunner struct {
	guard           *execution.GuardedExecutor
	wal             *execution.WAL
	dart            *opendart.Client
	quotes          liveQuoteProvider
	parser          event.Parser
	strategyName    string
	maxOrderKRW     fixed.Notional
	detailTypes     []string
	cacheDir        string
	ledgerStatePath string
	led             *ledger.Ledger
	state           *liveRuntimeState
	logger          *slog.Logger
}

func (r *liveRunner) nextOrderSeq(nowUs int64) int64 {
	if nowUs <= r.state.lastOrderUs {
		nowUs = r.state.lastOrderUs + 1
	}
	r.state.lastOrderUs = nowUs
	return nowUs
}

func (r *liveRunner) uniqueWALOrderEntries() []execution.OrderEntry {
	if r.wal == nil || r.guard == nil {
		return nil
	}
	recs := r.wal.Records()
	seen := make(map[string]bool, len(recs))
	var out []execution.OrderEntry
	for _, rec := range recs {
		if rec.ClientOrderID == "" || seen[rec.ClientOrderID] {
			continue
		}
		seen[rec.ClientOrderID] = true
		if e, ok := r.guard.Order(rec.ClientOrderID); ok {
			out = append(out, e)
		}
	}
	return out
}

func isLiveOrderActiveAtVenue(e execution.OrderEntry) bool {
	if e.State == execution.StateUnknown {
		return true
	}
	if e.State == execution.StatePendingNew {
		return e.Sent
	}
	return e.State.IsWorking()
}

func isLiveOrderOpenWorking(e execution.OrderEntry) bool {
	if e.State == execution.StatePendingNew {
		return e.Sent
	}
	return e.State == execution.StateAcked ||
		e.State == execution.StatePartiallyFilled ||
		e.State == execution.StatePendingCancel
}

func (r *liveRunner) hasActiveSymbolOrder(sym string) bool {
	for _, e := range r.uniqueWALOrderEntries() {
		if e.Symbol == sym && isLiveOrderActiveAtVenue(e) {
			return true
		}
	}
	return false
}

func (r *liveRunner) hasClosedExitIntent(intentID string) bool {
	for _, e := range r.uniqueWALOrderEntries() {
		if e.IntentID == intentID && e.State.IsTerminal() {
			return true
		}
	}
	return false
}

func (r *liveRunner) openWorkingBuyOrderIDs(sym string) []string {
	var cids []string
	for _, e := range r.uniqueWALOrderEntries() {
		if e.Symbol == sym && e.Side == ledger.SideBuy && isLiveOrderOpenWorking(e) {
			cids = append(cids, e.ClientOrderID)
		}
	}
	sort.Strings(cids)
	return cids
}

func orderEntryReserveTicks(e execution.OrderEntry) int64 {
	remQtyTicks := e.OrderQty.Ticks() - e.FilledQty.Ticks()
	if remQtyTicks <= 0 {
		return 0
	}
	px := e.RefPrice
	if px.IsZero() {
		px = e.ExpectedPrice
	}
	if px.IsZero() {
		return 0
	}
	remQty, err := fixed.NewQty(remQtyTicks)
	if err != nil {
		return 0
	}
	notional, err := fixed.CalcNotionalCeil(px, remQty)
	if err != nil {
		return 0
	}
	reserve, err := fixed.MulDivCeil(notional.Ticks(), fixed.BpsDenom+buyReserveHeadroomBps, fixed.BpsDenom)
	if err != nil {
		return 0
	}
	return reserve
}

func (r *liveRunner) availableEntryCashTicks() int64 {
	rem := r.led.Cash.Ticks()
	for _, e := range r.uniqueWALOrderEntries() {
		if e.Side == ledger.SideBuy && isLiveOrderActiveAtVenue(e) {
			rem -= orderEntryReserveTicks(e)
		}
	}
	if rem < 0 {
		return 0
	}
	return rem
}

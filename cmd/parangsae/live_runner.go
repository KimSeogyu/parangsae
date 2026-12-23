package main

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/ledger"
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
	FetchSessionQuote(ctx context.Context, symbol string) (kis.SessionQuote, error)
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
	holdings        liveHoldingsVerifier
	parser          event.Parser
	strategyName    string
	maxOrderKRW     fixed.Notional
	detailTypes     []string
	cacheDir        string
	ledgerStatePath string
	pollTimeout     time.Duration
	led             *ledger.Ledger
	state           *liveRuntimeState
	logger          *slog.Logger
	windows         func(time.Time) liveSessionWindows
	unknownRequery  map[string]time.Time
	haltBlocked     map[string]uint64
	adapter         *liveAdapterConfig
	adapterSpent    map[string]bool
	adapterFetch    *liveAdapterFetch
}

func (r *liveRunner) nextOrderSeq(nowUs int64) int64 {
	if nowUs <= r.state.lastOrderUs {
		nowUs = r.state.lastOrderUs + 1
	}
	r.state.lastOrderUs = nowUs
	return nowUs
}

func (r *liveRunner) uniqueWALOrderEntries() []execution.OrderEntry {
	return walOrderEntries(r.wal, r.guard)
}

func walOrderEntries(wal *execution.WAL, guard *execution.GuardedExecutor) []execution.OrderEntry {
	if wal == nil || guard == nil {
		return nil
	}
	recs := wal.Records()
	seen := make(map[string]bool, len(recs))
	var out []execution.OrderEntry
	for _, rec := range recs {
		if rec.ClientOrderID == "" || seen[rec.ClientOrderID] {
			continue
		}
		seen[rec.ClientOrderID] = true
		if e, ok := guard.Order(rec.ClientOrderID); ok {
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
	return r.availableCashAfterActiveBuys(r.led.Cash.Ticks())
}

func (r *liveRunner) availableCashAfterActiveBuys(cashTicks int64) int64 {
	rem := cashTicks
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

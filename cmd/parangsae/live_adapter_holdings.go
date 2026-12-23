package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var errHoldingOutsideUniverse = errors.New("ledger holds symbols outside --universe")

func requireHoldingsInUniverse(led *ledger.Ledger, universe []liveUniverseMember) error {
	member := make(map[string]bool, len(universe))
	for _, m := range universe {
		member[m.symbol] = true
	}
	var outside []string
	for _, sym := range liveHeldSymbols(led) {
		if !member[sym] {
			outside = append(outside, sym)
		}
	}
	if len(outside) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s; the strategy cannot value or trade them, so move them out of this account or list them if the strategy may sell them", errHoldingOutsideUniverse, strings.Join(outside, ","))
}

type warmupHoldings struct {
	led          *ledger.Ledger
	priced       map[string]bool
	wholeAccount bool
}

func newWarmupHoldings(led *ledger.Ledger, spec liveReplaySpec) *warmupHoldings {
	return &warmupHoldings{led: led, priced: make(map[string]bool), wholeAccount: spec.singleStepWarmup}
}

func (w *warmupHoldings) observe(bars []pit.MarketBar) {
	for _, b := range bars {
		if b.RawClose.Ticks() > 0 && !b.IsHalted && !b.IsDelisted && !b.IsVITriggered {
			w.priced[b.Symbol] = true
		}
	}
}

func acquiredBy(pos *ledger.Position, day timeline.Date) bool {
	for _, lot := range pos.Lots {
		if !lot.AcquiredDate.After(day) {
			return true
		}
	}
	return len(pos.Lots) == 0
}

func (w *warmupHoldings) heldOn(day timeline.Date) *ledger.Ledger {
	if w.wholeAccount {
		return w.led
	}
	view := w.led.Clone()
	for sym, pos := range view.Positions {
		if !w.priced[sym] || !acquiredBy(pos, day) {
			delete(view.Positions, sym)
		}
	}
	return view
}

func (r *liveRunner) warnRestartedTrailingStops(prev *liveAdapterState, path liveAdapterPathState) {
	if prev != nil || len(path.peaks) == 0 {
		return
	}
	r.logger.Warn("live adapter has no saved trailing-stop state; trailing-stop peaks restart at each lot's acquisition date", "peaks_ticks", encodeLivePriceMap(path.peaks))
}

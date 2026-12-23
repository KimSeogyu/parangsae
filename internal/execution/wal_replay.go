package execution

import (
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (g *GuardedExecutor) replayWALStartup(wal *WAL) error {
	records := wal.Records()
	capTicks := g.flags.MaxDailyLossKRW.Ticks()
	for _, rec := range records {
		if rec.HaltEpoch > g.haltEpoch {
			g.haltEpoch = rec.HaltEpoch
		}
		if err := g.replaySingleWALRecord(rec, capTicks); err != nil {
			return err
		}
	}
	g.finalizeWALReplay(wal, capTicks)
	return nil
}

func (g *GuardedExecutor) replaySingleWALRecord(rec WALRecord, capTicks int64) error {
	switch {
	case isOrderWALKind(rec.Kind):
		return g.replayOrderWALRecord(rec)
	case rec.Kind == "DAILY_LOSS":
		return g.replayDailyLossRecord(rec, capTicks)
	case rec.Kind == "HALT":
		g.halted = true
		g.alert = true
		if g.haltEpoch == 0 {
			g.haltEpoch = 1
		}
		return nil
	case rec.Kind == "OPERATOR_RESET":
		return g.replayOperatorResetRecord(rec, capTicks)
	default:
		return nil
	}
}

func (g *GuardedExecutor) replayOrderWALRecord(rec WALRecord) error {
	e := g.orders[rec.ClientOrderID]
	isNew := e == nil
	if isNew {
		e = &OrderEntry{ClientOrderID: rec.ClientOrderID}
		g.orders[rec.ClientOrderID] = e
	}
	if err := validateOrderReplayTransition(e, isNew, rec); err != nil {
		return err
	}
	neverSentPending := wasNeverSentPending(e)
	applyOrderReplayMeta(e, rec)
	if err := g.applyOrderReplayQtys(e, rec); err != nil {
		return err
	}
	if err := applyOrderReplayPrices(e, rec); err != nil {
		return err
	}
	if err := applyOrderReplayFlags(e, rec); err != nil {
		return err
	}
	e.State = rec.State
	if rec.State == StatePendingNew && !rec.Sent {
		resetEntryOnReplayRetry(e)
	} else if e.State == StateRejected {
		e.Sent = false
		e.CancelReq = false
	} else if isNotSentCancelReplay(rec, e, neverSentPending) {
		e.Sent = false
	}
	return nil
}

func validateOrderReplayTransition(e *OrderEntry, isNew bool, rec WALRecord) error {
	prevState := e.State
	if !isNew && prevState.IsTerminal() {
		if prevState != StateCanceled || rec.Kind != "RACE_FILL" || rec.State != StateCanceled {
			return fmt.Errorf("%w: record %s after terminal state %s on %s", ErrCorruptWAL, rec.Kind, prevState, rec.ClientOrderID)
		}
	}
	if rec.State == StatePendingNew {
		if err := validatePendingNewReplay(e, rec); err != nil {
			return err
		}
	}
	if err := validateRejectedOrAckedReplay(e, rec); err != nil {
		return err
	}
	if rec.OrderQtyTicks > 0 && e.OrderQty.Ticks() > 0 && rec.OrderQtyTicks != e.OrderQty.Ticks() {
		return fmt.Errorf("%w: conflicting order_qty_ticks on %s", ErrCorruptWAL, rec.ClientOrderID)
	}
	return nil
}

func validatePendingNewReplay(e *OrderEntry, rec WALRecord) error {
	hasPrior := e.FilledQty.Ticks() > 0 || e.Acked || trimNotEmpty(e.BrokerOrderID)
	if !rec.Sent {
		resolvable := e.State == StateUnknown || e.State == StatePendingNew
		illegalUnsent := e.Sent && (rec.Kind != "QUERY" || !resolvable)
		if hasPrior || illegalUnsent {
			return fmt.Errorf("%w: illegal reset to unsent PendingNew on %s", ErrCorruptWAL, rec.ClientOrderID)
		}
		return nil
	}
	if hasPrior || rec.FillQtyTicks > 0 {
		return fmt.Errorf("%w: illegal regression to PendingNew on %s", ErrCorruptWAL, rec.ClientOrderID)
	}
	return nil
}

func validateRejectedOrAckedReplay(e *OrderEntry, rec WALRecord) error {
	if rec.State == StateRejected {
		if e.FilledQty.Ticks() > 0 || rec.FillQtyTicks > 0 || e.Acked || trimNotEmpty(e.BrokerOrderID) || rec.Acked || trimNotEmpty(rec.BrokerOrderID) {
			return fmt.Errorf("%w: illegal transition to Rejected on %s", ErrCorruptWAL, rec.ClientOrderID)
		}
	}
	if rec.State == StateAcked && (e.FilledQty.Ticks() > 0 || rec.FillQtyTicks > 0) {
		return fmt.Errorf("%w: illegal regression to Acked with fills on %s", ErrCorruptWAL, rec.ClientOrderID)
	}
	return nil
}

func applyOrderReplayMeta(e *OrderEntry, rec WALRecord) {
	if rec.IntentID != "" {
		e.IntentID = rec.IntentID
	}
	if rec.Attempt > e.Attempt {
		e.Attempt = rec.Attempt
	}
	if rec.Symbol != "" {
		e.Symbol = rec.Symbol
	}
	if rec.Market != 0 {
		e.Market = rec.Market
	}
	if rec.Side != 0 {
		e.Side = rec.Side
	}
	if rec.OrderType != 0 {
		e.Type = rec.OrderType
	}
	if rec.TIF != 0 {
		e.TIF = rec.TIF
	}
	if rec.ReduceOnly {
		e.ReduceOnly = true
	}
	if rec.LocateID != "" {
		e.LocateID = rec.LocateID
	}
	if rec.ApprovalEpoch != 0 {
		e.ApprovalEpoch = rec.ApprovalEpoch
	}
}

func (g *GuardedExecutor) replayDailyLossRecord(rec WALRecord, capTicks int64) error {
	sum, err := fixed.CheckedAdd(g.dailyLossByDate[rec.Date], rec.LossTicks)
	if err != nil {
		return err
	}
	g.dailyLossByDate[rec.Date] = sum
	if capTicks > 0 && sum >= capTicks {
		g.halted = true
		if g.haltEpoch == 0 {
			g.haltEpoch = 1
		}
	}
	return nil
}

func (g *GuardedExecutor) replayOperatorResetRecord(rec WALRecord, capTicks int64) error {
	resetDate, pErr := timeline.ParseDate(rec.Date)
	if pErr != nil {
		return fmt.Errorf("%w: invalid OPERATOR_RESET date %q", ErrCorruptWAL, rec.Date)
	}
	clockOK := rec.TimestampUs <= 0 || !resetDate.After(timeline.DateFromKSTMicros(rec.TimestampUs))
	if clockOK && !g.isDailyLossBreachedOnOrAfter(resetDate, capTicks) {
		g.halted = false
		g.alert = false
	}
	return nil
}

func (g *GuardedExecutor) isDailyLossBreachedOnOrAfter(resetDate timeline.Date, capTicks int64) bool {
	if capTicks <= 0 {
		return false
	}
	for dStr, lossTicks := range g.dailyLossByDate {
		if lossTicks < capTicks {
			continue
		}
		breachedDate, err := timeline.ParseDate(dStr)
		if err != nil || !resetDate.After(breachedDate) {
			return true
		}
	}
	return false
}

func (g *GuardedExecutor) finalizeWALReplay(wal *WAL, capTicks int64) {
	if capTicks > 0 {
		todayKST := timeline.DateFromKSTMicros(g.nowMicrosLocked())
		if g.dailyLossByDate[todayKST.ISO()] >= capTicks {
			g.halted = true
			g.alert = true
		}
	}
	cids := make([]string, 0, len(g.orders))
	for cid := range g.orders {
		cids = append(cids, cid)
	}
	sort.Strings(cids)
	needStartupHalt := wal.HadTornTail()
	for _, cid := range cids {
		e := g.orders[cid]
		if (e.State == StatePendingNew && e.Sent) || e.State == StateUnknown {
			e.State = StateUnknown
			needStartupHalt = true
		}
	}
	if needStartupHalt {
		g.halted = true
		g.alert = true
		g.haltEpoch++
	} else if g.halted && g.haltEpoch == 0 {
		g.haltEpoch = 1
	}
	if g.halted {
		g.reconciled = false
	}
}

package execution

import (
	"context"
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (g *GuardedExecutor) Reconcile(ctx context.Context, local *ledger.Ledger, cashToleranceTicks int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()

	if local == nil {
		return fmt.Errorf("%w: nil local ledger", ErrReconcileMismatch)
	}
	if cashToleranceTicks < 0 {
		return fmt.Errorf("%w: negative cash tolerance %d", ErrReconcileMismatch, cashToleranceTicks)
	}
	remote, err := g.port.FetchAccountState(ctx)
	if err != nil {
		return err
	}

	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	if hasForeign, reason := g.reconcileOpenOrdersLocked(remote.OpenOrders); reason != "" {
		return g.failReconcileMismatchLocked(hasForeign, reason)
	}
	if reason, err := reconcileCashDiff(local, remote, cashToleranceTicks); err != nil {
		return err
	} else if reason != "" {
		return g.failReconcileMismatchLocked(false, reason)
	}
	if reason := reconcilePositions(local, remote); reason != "" {
		return g.failReconcileMismatchLocked(false, reason)
	}

	g.foreignOpen = false
	g.reconciled = true
	g.liveBootReconciled = true
	return nil
}

func (g *GuardedExecutor) failReconcileMismatchLocked(hasForeign bool, reason string) error {
	g.foreignOpen = hasForeign
	g.reconciled = false
	_ = g.latchHaltLocked("reconcile_mismatch:" + reason)
	return fmt.Errorf("%w: %s", ErrReconcileMismatch, reason)
}

type localReconcileIndex struct {
	cids                []string
	localOpenByBrokerID map[string]*OrderEntry
	firstUnknownCID     string
	missingBrokerIDCID  string
}

func (g *GuardedExecutor) indexLocalOrdersForReconcileLocked() localReconcileIndex {
	idx := localReconcileIndex{
		cids:                make([]string, 0, len(g.orders)),
		localOpenByBrokerID: make(map[string]*OrderEntry),
	}
	for cid := range g.orders {
		idx.cids = append(idx.cids, cid)
	}
	sort.Strings(idx.cids)
	for _, cid := range idx.cids {
		e := g.orders[cid]
		if e.State == StateUnknown && idx.firstUnknownCID == "" {
			idx.firstUnknownCID = cid
		}
		if !isOpenAtVenueLocal(e) {
			continue
		}
		if e.BrokerOrderID == "" {
			if idx.missingBrokerIDCID == "" {
				idx.missingBrokerIDCID = cid
			}
			continue
		}
		idx.localOpenByBrokerID[e.BrokerOrderID] = e
	}
	return idx
}

func (g *GuardedExecutor) reconcileOpenOrdersLocked(remoteOpen []OpenBrokerOrder) (bool, string) {
	idx := g.indexLocalOrdersForReconcileLocked()
	matchedLocal := make(map[string]bool, len(idx.localOpenByBrokerID))
	hasForeign := false
	var errReason string
	for _, ro := range remoteOpen {
		foreign, reason := matchRemoteOpenOrder(ro, idx.localOpenByBrokerID, matchedLocal)
		if foreign {
			hasForeign = true
		}
		if errReason == "" && reason != "" {
			errReason = reason
		}
	}
	if idx.firstUnknownCID != "" {
		return hasForeign, fmt.Sprintf("unresolved Unknown order %s", idx.firstUnknownCID)
	}
	if hasForeign || errReason != "" {
		return hasForeign, errReason
	}
	if idx.missingBrokerIDCID != "" {
		return false, fmt.Sprintf("working local order %s missing broker id", idx.missingBrokerIDCID)
	}
	for _, cid := range idx.cids {
		e := g.orders[cid]
		if isOpenAtVenueLocal(e) && !matchedLocal[e.BrokerOrderID] {
			return false, fmt.Sprintf("missing working order %s (broker=%s) at venue", cid, e.BrokerOrderID)
		}
	}
	return false, ""
}

func matchRemoteOpenOrder(ro OpenBrokerOrder, localOpen map[string]*OrderEntry, matched map[string]bool) (bool, string) {
	if ro.BrokerOrderID == "" {
		return true, "foreign broker open order with empty id"
	}
	le, ok := localOpen[ro.BrokerOrderID]
	if !ok || matched[ro.BrokerOrderID] {
		return true, fmt.Sprintf("foreign broker open order %s", ro.BrokerOrderID)
	}
	if ro.BrokerOrgNo != "" && le.BrokerOrgNo != "" && ro.BrokerOrgNo != le.BrokerOrgNo {
		return true, fmt.Sprintf("broker org mismatch on %s", ro.BrokerOrderID)
	}
	matched[ro.BrokerOrderID] = true
	return false, compareMatchedOpenOrder(ro, le)
}

func compareMatchedOpenOrder(ro OpenBrokerOrder, le *OrderEntry) string {
	if ro.Symbol != "" && le.Symbol != "" && ro.Symbol != le.Symbol {
		return fmt.Sprintf("open order %s symbol local=%s remote=%s", ro.BrokerOrderID, le.Symbol, ro.Symbol)
	}
	if ro.Side != 0 && le.Side != 0 && ro.Side != le.Side {
		return fmt.Sprintf("open order %s side mismatch", ro.BrokerOrderID)
	}
	if ro.OrderQty.Ticks() > 0 && ro.OrderQty.Ticks() != le.OrderQty.Ticks() {
		return fmt.Sprintf("open order %s qty local=%d remote=%d", ro.BrokerOrderID, le.OrderQty.Ticks(), ro.OrderQty.Ticks())
	}
	if ro.FilledQty.Ticks() != le.FilledQty.Ticks() {
		return fmt.Sprintf("open order %s filled qty local=%d remote=%d", ro.BrokerOrderID, le.FilledQty.Ticks(), ro.FilledQty.Ticks())
	}
	return ""
}

func reconcileCashDiff(local *ledger.Ledger, remote AccountState, tolerance int64) (string, error) {
	if hasMultiCurrencyCash(local, remote) {
		return reconcileMultiCashDiff(local, remote, tolerance)
	}
	pendingCash, err := local.PendingCash()
	if err != nil {
		return "", err
	}
	localTotalCash, err := fixed.CheckedAdd(local.Cash.Ticks(), pendingCash.Ticks())
	if err != nil {
		return "", err
	}
	remoteCashTicks := remote.Cash.Ticks()
	if remote.HasSettledT2Cash {
		remoteCashTicks = remote.SettledT2Cash.Ticks()
	}
	cashDiff, err := fixed.CheckedSub(localTotalCash, remoteCashTicks)
	if err != nil {
		return "", err
	}
	if cashDiff < 0 {
		cashDiff = -cashDiff
	}
	if cashDiff > tolerance {
		return fmt.Sprintf("cash local=%d remote=%d", localTotalCash, remoteCashTicks), nil
	}
	return "", nil
}

func reconcilePositions(local *ledger.Ledger, remote AccountState) string {
	if hasSignedOrMultiPositions(local, remote) {
		return reconcileSignedPositions(local, remote)
	}
	symSet := make(map[string]bool, len(local.Positions)+len(remote.Positions))
	for sym := range local.Positions {
		symSet[sym] = true
	}
	for sym := range remote.Positions {
		symSet[sym] = true
	}
	syms := make([]string, 0, len(symSet))
	for sym := range symSet {
		syms = append(syms, sym)
	}
	sort.Strings(syms)
	for _, sym := range syms {
		var localQty int64
		if pos := local.Positions[sym]; pos != nil {
			localQty = pos.Qty.Ticks()
		}
		remoteQty := remote.Positions[sym].Ticks()
		if localQty != remoteQty {
			return fmt.Sprintf("%s qty local=%d remote=%d", sym, localQty, remoteQty)
		}
	}
	return ""
}

func (g *GuardedExecutor) OperatorReset(date timeline.Date) error {
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	if date.IsZero() {
		return fmt.Errorf("%w: valid trading date required", ErrOperatorResetBlocked)
	}
	nowDate := timeline.DateFromKSTMicros(g.nowMicrosLocked())
	if date.After(nowDate) {
		return fmt.Errorf("%w: reset date %s exceeds current date %s", ErrOperatorResetBlocked, date.ISO(), nowDate.ISO())
	}
	if err := g.checkResetDailyLossLocked(date, nowDate); err != nil {
		return err
	}
	if !g.reconciled {
		return fmt.Errorf("%w: %w", ErrOperatorResetBlocked, ErrNotReconciled)
	}
	if g.hasUnknownOrderLocked() {
		return fmt.Errorf("%w: unresolved Unknown order present", ErrOperatorResetBlocked)
	}
	if g.foreignOpen {
		return fmt.Errorf("%w: foreign open order present", ErrOperatorResetBlocked)
	}
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:        "OPERATOR_RESET",
			TimestampUs: g.nowMicrosLocked(),
			Date:        date.ISO(),
			HaltEpoch:   g.haltEpoch,
		}); err != nil {
			return err
		}
	}
	g.halted = false
	g.alert = false
	return nil
}

func (g *GuardedExecutor) checkResetDailyLossLocked(date, nowDate timeline.Date) error {
	capTicks := g.flags.MaxDailyLossKRW.Ticks()
	if capTicks <= 0 {
		return nil
	}
	if g.dailyLossByDate[date.ISO()] >= capTicks || g.dailyLossByDate[nowDate.ISO()] >= capTicks {
		return fmt.Errorf("%w: %w", ErrOperatorResetBlocked, ErrDailyLossKillSwitch)
	}
	if g.isDailyLossBreachedOnOrAfter(date, capTicks) {
		return fmt.Errorf("%w: %w", ErrOperatorResetBlocked, ErrDailyLossKillSwitch)
	}
	return nil
}

func (g *GuardedExecutor) AddDailyLoss(date timeline.Date, lossDelta fixed.Cash) error {
	if date.IsZero() {
		return fmt.Errorf("%w: zero date", ErrInvalidOrder)
	}
	if lossDelta.Ticks() < 0 {
		return fixed.ErrNegative
	}
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.stateMu.Lock()
	defer g.stateMu.Unlock()

	dateKey := date.ISO()
	nextLoss, err := fixed.CheckedAdd(g.dailyLossByDate[dateKey], lossDelta.Ticks())
	if err != nil {
		return err
	}
	if g.wal != nil {
		if err := g.wal.Append(WALRecord{
			Kind:        "DAILY_LOSS",
			TimestampUs: g.nowMicrosLocked(),
			Date:        dateKey,
			LossTicks:   lossDelta.Ticks(),
			HaltEpoch:   g.haltEpoch,
		}); err != nil {
			return err
		}
	}
	g.dailyLossByDate[dateKey] = nextLoss
	capTicks := g.flags.MaxDailyLossKRW.Ticks()
	if capTicks > 0 && nextLoss >= capTicks {
		return g.latchHaltLocked("daily_loss_cap:" + dateKey)
	}
	return nil
}

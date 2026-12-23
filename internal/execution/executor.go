package execution

import (
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func cloneSafetyFlags(f LiveSafetyFlags) LiveSafetyFlags {
	if f.MaxOrderNotionalByCurrency != nil {
		f.MaxOrderNotionalByCurrency = maps.Clone(f.MaxOrderNotionalByCurrency)
	}
	if f.FXRatesToBase != nil {
		f.FXRatesToBase = maps.Clone(f.FXRatesToBase)
	}
	return f
}

func nowUtcMicros() timeline.UtcMicros {
	return timeline.UtcMicros(time.Now().UTC().UnixMicro())
}

type GuardedExecutor struct {
	opMu                sync.Mutex
	stateMu             sync.Mutex
	port                ExecutionPort
	flags               LiveSafetyFlags
	wal                 *WAL
	maxAttempts         int
	notFoundBoundMicros int64
	clockFn             func() timeline.UtcMicros
	liveBootReconciled  bool
	reconciled          bool
	halted              bool
	alert               bool
	foreignOpen         bool
	haltEpoch           uint64
	dailyLossByDate     map[string]int64
	orders              map[string]*OrderEntry
	intentApproved      map[string]int64
	residuals           []ResidualRecord
	statusMisses        map[string]int
	statusUnconfirmed   bool
}

func NewGuardedExecutor(port ExecutionPort, flags LiveSafetyFlags, wal *WAL) (*GuardedExecutor, error) {
	if port == nil {
		return nil, fmt.Errorf("%w: nil execution port", ErrUnsafeLiveFlags)
	}
	if err := flags.Validate(); err != nil {
		return nil, err
	}
	if port.Mode() != flags.Mode {
		return nil, fmt.Errorf("%w: port mode %s != flags mode %s", ErrUnsafeLiveFlags, port.Mode(), flags.Mode)
	}
	g := &GuardedExecutor{
		port:                port,
		flags:               cloneSafetyFlags(flags),
		wal:                 wal,
		maxAttempts:         DefaultMaxAttempts,
		notFoundBoundMicros: DefaultNotFoundAuthorityBound.Microseconds(),
		liveBootReconciled:  flags.Mode != ModeLive,
		reconciled:          flags.Mode != ModeLive,
		dailyLossByDate:     make(map[string]int64),
		orders:              make(map[string]*OrderEntry),
		intentApproved:      make(map[string]int64),
		statusMisses:        make(map[string]int),
	}
	if wal != nil {
		if err := g.replayWALStartup(wal); err != nil {
			return nil, err
		}
	}
	if g.halted {
		g.reconciled = false
	}
	return g, nil
}

func (g *GuardedExecutor) nowMicrosLocked() timeline.UtcMicros {
	if g.clockFn != nil {
		return g.clockFn()
	}
	return nowUtcMicros()
}

func (g *GuardedExecutor) SetClock(fn func() timeline.UtcMicros) {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.clockFn = fn
}

func (g *GuardedExecutor) SetNotFoundAuthorityBound(d time.Duration) {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.notFoundBoundMicros = max(d, 0).Microseconds()
}

func (g *GuardedExecutor) latchHaltLocked(reason string) error {
	g.halted = true
	g.reconciled = false
	g.alert = true
	g.haltEpoch++
	if g.wal == nil {
		return nil
	}
	return g.wal.Append(WALRecord{
		Kind:        "HALT",
		TimestampUs: g.nowMicrosLocked(),
		HaltEpoch:   g.haltEpoch,
		Reason:      reason,
	})
}

func (g *GuardedExecutor) hasUnknownOrderLocked() bool {
	for _, e := range g.orders {
		if e.State == StateUnknown {
			return true
		}
	}
	return false
}

func (g *GuardedExecutor) IsHalted() bool {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return g.halted
}

func (g *GuardedExecutor) IsAlerted() bool {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return g.alert
}

func (g *GuardedExecutor) IsReconciled() bool {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return g.reconciled
}

func (g *GuardedExecutor) CurrentHaltEpoch() uint64 {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return g.haltEpoch
}

func (g *GuardedExecutor) DailyLoss(date timeline.Date) fixed.Cash {
	if date.IsZero() {
		return fixed.Cash{}
	}
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	return fixed.NewCash(g.dailyLossByDate[date.ISO()])
}

func (g *GuardedExecutor) Order(clientOrderID string) (OrderEntry, bool) {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	e, ok := g.orders[clientOrderID]
	if !ok || e == nil {
		return OrderEntry{}, false
	}
	return *e, true
}

func (g *GuardedExecutor) Residuals() []ResidualRecord {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	out := make([]ResidualRecord, len(g.residuals))
	copy(out, g.residuals)
	return out
}

func isOpenAtVenueLocal(e *OrderEntry) bool {
	if e == nil {
		return false
	}
	return e.State == StateAcked ||
		e.State == StatePartiallyFilled ||
		e.State == StatePendingCancel ||
		(e.State == StatePendingNew && e.Sent)
}

func (g *GuardedExecutor) appendOrderWALLocked(kind string, e *OrderEntry, priceTicks int64, reason string) error {
	if g.wal == nil {
		return nil
	}
	return g.wal.Append(WALRecord{
		Kind:              kind,
		TimestampUs:       g.nowMicrosLocked(),
		ClientOrderID:     e.ClientOrderID,
		IntentID:          e.IntentID,
		Attempt:           e.Attempt,
		Symbol:            e.Symbol,
		Market:            e.Market,
		Side:              e.Side,
		OrderType:         e.Type,
		TIF:               e.TIF,
		ReduceOnly:        e.ReduceOnly,
		ApprovalEpoch:     e.ApprovalEpoch,
		State:             e.State,
		Sent:              e.Sent,
		Acked:             e.Acked,
		OrderQtyTicks:     e.OrderQty.Ticks(),
		FillQtyTicks:      e.FilledQty.Ticks(),
		FillNotionalTicks: e.FilledNotional.Ticks(),
		AvgFillPriceTicks: e.AvgFillPrice.Ticks(),
		PriceTicks:        priceTicks,
		BrokerOrgNo:       e.BrokerOrgNo,
		BrokerOrderID:     e.BrokerOrderID,
		Reason:            reason,
		HaltEpoch:         g.haltEpoch,
	})
}

func (g *GuardedExecutor) appendOrderReportWALLocked(kind string, e *OrderEntry, reason string) error {
	if g.wal == nil {
		return nil
	}
	return g.wal.Append(WALRecord{
		Kind:              kind,
		TimestampUs:       g.nowMicrosLocked(),
		ClientOrderID:     e.ClientOrderID,
		IntentID:          e.IntentID,
		Attempt:           e.Attempt,
		Symbol:            e.Symbol,
		State:             e.State,
		Sent:              e.Sent,
		Acked:             e.Acked,
		OrderQtyTicks:     e.OrderQty.Ticks(),
		FillQtyTicks:      e.FilledQty.Ticks(),
		FillNotionalTicks: e.FilledNotional.Ticks(),
		AvgFillPriceTicks: e.AvgFillPrice.Ticks(),
		PriceTicks:        e.AvgFillPrice.Ticks(),
		BrokerOrgNo:       e.BrokerOrgNo,
		BrokerOrderID:     e.BrokerOrderID,
		Reason:            reason,
		HaltEpoch:         g.haltEpoch,
	})
}

func (g *GuardedExecutor) recordFillResidualIfFirst(e *OrderEntry, prevFilledTicks int64, rep OrderReport) {
	if prevFilledTicks != 0 || e.FilledQty.Ticks() <= 0 || e.AvgFillPrice.Ticks() <= 0 || e.ExpectedPrice.Ticks() <= 0 {
		return
	}
	g.recordResidualLocked(residualInput{
		clientOrderID: e.ClientOrderID,
		symbol:        e.Symbol,
		side:          e.Side,
		expectedPrice: e.ExpectedPrice,
		actualPrice:   e.AvgFillPrice,
		expectedCost:  e.ExpectedCost,
		fee:           rep.Fee,
		tax:           rep.Tax,
	})
}

func trimNotEmpty(s string) bool {
	return strings.TrimSpace(s) != ""
}

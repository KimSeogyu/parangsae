package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type Quotes interface {
	FetchSessionQuote(ctx context.Context, symbol string) (kis.SessionQuote, error)
	FetchDailyDualOHLCV(ctx context.Context, req kis.DualOHLCVRequest) ([]kis.DualDailyBar, error)
}

type Config struct {
	Path             string
	Quotes           Quotes
	CorporateActions CorporateActions
	Now              func() time.Time
	Logger           *slog.Logger
}

type Broker struct {
	cfg             Config
	lock            *forward.FileLock
	mu              sync.Mutex
	state           accountState
	stale           bool
	verifiedThrough timeline.Date
}

func LockPath(accountPath string) string { return accountPath + ".lock" }

func Create(cfg Config, initialCash fixed.Cash) (*Broker, error) {
	if initialCash.Ticks() <= 0 {
		return nil, fmt.Errorf("%w: initial cash must be positive", ErrAccountCorrupt)
	}
	b, err := lockAccount(cfg)
	if err != nil {
		return nil, err
	}
	if err := b.create(initialCash); err != nil {
		return nil, errors.Join(err, b.Close())
	}
	return b, nil
}

func (b *Broker) create(initialCash fixed.Cash) error {
	_, statErr := os.Stat(b.cfg.Path)
	if statErr == nil {
		return fmt.Errorf("%w: %s", ErrAccountExists, b.cfg.Path)
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	return b.commit(accountState{
		Schema: accountSchema, InitialCashTicks: initialCash.Ticks(), CashTicks: initialCash.Ticks(),
		Holdings: map[string]holding{}, Orders: []order{}, ReleasedSales: []heldSpan{}, Distributions: []bookedDistribution{},
	})
}

func Open(cfg Config) (*Broker, error) {
	b, err := lockAccount(cfg)
	if err != nil {
		return nil, err
	}
	if err := b.load(); err != nil {
		return nil, errors.Join(err, b.Close())
	}
	return b, nil
}

func lockAccount(cfg Config) (*Broker, error) {
	lock, err := forward.AcquireFileLock(LockPath(cfg.Path))
	if err != nil {
		return nil, err
	}
	return &Broker{cfg: cfg, lock: lock}, nil
}

func (b *Broker) Close() error { return b.lock.Release() }

func (*Broker) Mode() execution.Mode { return execution.ModePaper }

func (b *Broker) nowMicros() timeline.UtcMicros {
	return timeline.UtcMicros(b.cfg.Now().UTC().UnixMicro())
}

func (b *Broker) commit(next accountState) error {
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := next.verify(); err != nil {
		return fmt.Errorf("%w: refusing to write it: %w", ErrAccountCorrupt, err)
	}
	if err := forward.WriteFileAtomic(b.cfg.Path, append(raw, '\n'), 0o600); err != nil {
		b.stale = true
		return fmt.Errorf("sim: persist simulated account: %w", err)
	}
	b.state = next
	return nil
}

func (b *Broker) reloadIfStale() error {
	if !b.stale {
		return nil
	}
	return b.load()
}

func (b *Broker) load() error {
	fresh, err := readAccount(b.cfg.Path)
	if err != nil {
		return err
	}
	if err := fresh.verifyAsOf(b.nowMicros()); err != nil {
		return fmt.Errorf("%w: %w", ErrAccountCorrupt, err)
	}
	b.state, b.stale = fresh, false
	return nil
}

func (b *Broker) FetchAccountState(ctx context.Context) (execution.AccountState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.reloadIfStale(); err != nil {
		return execution.AccountState{}, err
	}
	if err := b.requireVerifiedHoldings(ctx, b.nowMicros()); err != nil {
		return execution.AccountState{}, err
	}
	out := execution.AccountState{
		Cash: fixed.NewCash(b.state.CashTicks), SettledT2Cash: fixed.NewCash(b.state.CashTicks), HasSettledT2Cash: true,
		Positions: make(map[string]fixed.Qty, len(b.state.Holdings)),
	}
	for symbol, h := range b.state.Holdings {
		qty, err := fixed.NewQty(h.QtyTicks)
		if err != nil {
			return execution.AccountState{}, err
		}
		out.Positions[symbol] = qty
	}
	for _, o := range b.state.Orders {
		if !o.isOpen() {
			continue
		}
		open, err := o.openOrder()
		if err != nil {
			return execution.AccountState{}, err
		}
		out.OpenOrders = append(out.OpenOrders, open)
	}
	return out, nil
}

func (o order) openOrder() (execution.OpenBrokerOrder, error) {
	qty, err := fixed.NewQty(o.QtyTicks)
	if err != nil {
		return execution.OpenBrokerOrder{}, err
	}
	filled, err := fixed.NewQty(o.Fill.QtyTicks)
	if err != nil {
		return execution.OpenBrokerOrder{}, err
	}
	return execution.OpenBrokerOrder{BrokerOrderID: o.BrokerOrderID, Symbol: o.Symbol, Side: o.Side, OrderQty: qty, FilledQty: filled}, nil
}

func (o order) report() (execution.OrderReport, error) {
	filled, err := fixed.NewQty(o.Fill.QtyTicks)
	if err != nil {
		return execution.OrderReport{}, err
	}
	price, err := fixed.NewPrice(o.Fill.PriceTicks)
	if err != nil {
		return execution.OrderReport{}, err
	}
	notional, err := fixed.NewNotional(o.Fill.NotionalTicks)
	if err != nil {
		return execution.OrderReport{}, err
	}
	return execution.OrderReport{
		ClientOrderID: o.ClientOrderID, BrokerOrderID: o.BrokerOrderID, State: o.State,
		FilledQty: filled, AvgFillPrice: price, CumFillNotional: notional, RejectReason: o.EndReason,
		Timestamp: max(o.AcceptedAtUs, o.Fill.BookedAtUs),
	}, nil
}

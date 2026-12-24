package broker

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/broker/sim"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

// Port is the execution adapter interface implemented by all trading brokers.
type Port = execution.ExecutionPort

// UnattributedOrderPort queries orders whose submit response was lost before attribution.
type UnattributedOrderPort = execution.UnattributedOrderPort

// OrderValidator validates an OrderRequest against venue rules before network dispatch.
type OrderValidator = execution.OrderValidator

// Mode selects backtest, paper, live, or quote-only simulation execution.
type Mode = execution.Mode

// GuardedExecutor wraps a Port with WAL idempotency, safety caps, and reconciliation.
type GuardedExecutor = execution.GuardedExecutor

// LiveSafetyFlags configures mode gating, notional caps, daily loss limits, and proven receipts.
// MaxOrderKRW converts an order in another currency only with FXRatesToBase. The executor does not compare
// the receipt with the parameters, symbols, costs, or idle rate of the run.
type LiveSafetyFlags = execution.LiveSafetyFlags

// AccountState holds reconciled cash balances, positions, and working orders from a broker.
type AccountState = execution.AccountState

// OrderRequest specifies a single broker order submission.
// Alpaca, IBKR, and Binance clients refuse an order without a Market.
type OrderRequest = execution.OrderRequest

// OrderReport describes the acknowledged, filled, canceled, or rejected state of an order.
type OrderReport = execution.OrderReport

// CancelRequest identifies a working order to cancel.
type CancelRequest = execution.CancelRequest

// QueryOrderRequest identifies an order to query by client or broker ID.
type QueryOrderRequest = execution.QueryOrderRequest

// OpenBrokerOrder describes a working order reported by the broker during reconciliation.
type OpenBrokerOrder = execution.OpenBrokerOrder

// OrderType selects market, limit, stop, or stop-limit order semantics.
type OrderType = execution.OrderType

// TimeInForce selects order duration and auction participation rules.
type TimeInForce = execution.TimeInForce

// OrderState represents a state in the OrderLifecycle state machine.
type OrderState = execution.OrderState

// WAL is the append-only write-ahead log backing GuardedExecutor crash recovery.
type WAL = execution.WAL

// SecretsStore resolves credentials from environment variables or 0600 secret files.
type SecretsStore = secrets.Store

// KISConfig configures the Korea Investment & Securities trading client.
type KISConfig = kis.Config

// KISQuoteConfig configures the quote-only KIS market data client.
type KISQuoteConfig = kis.QuoteConfig

// KISClient executes equities orders and queries against KIS OpenAPI.
type KISClient = kis.Client

// KISQuoteClient fetches KIS market quotes with order endpoints blocked at the transport.
type KISQuoteClient = kis.QuoteClient

// SimConfig configures the local file-backed simulated KRX broker account.
type SimConfig = sim.Config

// SimBroker executes simulated orders against real quotes on a local account file.
type SimBroker = sim.Broker

const (
	// ModeBacktest runs offline historical backtests.
	ModeBacktest Mode = execution.ModeBacktest

	// ModePaper dispatches orders to a broker paper/sandbox environment.
	ModePaper Mode = execution.ModePaper

	// ModeLive dispatches orders to a live production broker account.
	ModeLive Mode = execution.ModeLive

	// ModeSim selects quote-only market data without order submission privileges.
	ModeSim Mode = execution.ModeLive + 1

	// OrderMarket submits a market order.
	OrderMarket OrderType = execution.OrderMarket

	// OrderLimit submits a limit order.
	OrderLimit OrderType = execution.OrderLimit

	// OrderStop submits a stop order.
	OrderStop OrderType = execution.OrderStop

	// OrderStopLimit submits a stop-limit order.
	OrderStopLimit OrderType = execution.OrderStopLimit

	// TIFDay keeps an order active for the regular trading day.
	TIFDay TimeInForce = execution.TIFDay

	// TIFGTC keeps an order active until explicitly canceled.
	TIFGTC TimeInForce = execution.TIFGTC

	// TIFMOO participates in the market-on-open auction.
	TIFMOO TimeInForce = execution.TIFMOO

	// TIFMOC participates in the market-on-close auction.
	TIFMOC TimeInForce = execution.TIFMOC

	// TIFIOC fills immediately or cancels any unfilled remainder.
	TIFIOC TimeInForce = execution.TIFIOC

	// TIFFOK fills the full quantity immediately or cancels the entire order.
	TIFFOK TimeInForce = execution.TIFFOK

	// StatePendingNew marks an order awaiting initial broker acknowledgement.
	StatePendingNew OrderState = execution.StatePendingNew

	// StateAcked marks a working order acknowledged by the broker.
	StateAcked OrderState = execution.StateAcked

	// StatePartiallyFilled marks a working order with partial executions.
	StatePartiallyFilled OrderState = execution.StatePartiallyFilled

	// StateFilled marks a completely filled terminal order.
	StateFilled OrderState = execution.StateFilled

	// StatePendingCancel marks an order with a pending cancel request.
	StatePendingCancel OrderState = execution.StatePendingCancel

	// StateCanceled marks a canceled terminal order.
	StateCanceled OrderState = execution.StateCanceled

	// StateRejected marks a rejected terminal order.
	StateRejected OrderState = execution.StateRejected

	// StateExpired marks an expired terminal order.
	StateExpired OrderState = execution.StateExpired

	// StateUnknown marks an order whose broker status must be reconciled before continuing.
	StateUnknown OrderState = execution.StateUnknown
)

// NewGuardedExecutor constructs a GuardedExecutor enforcing WAL idempotency and safety gates.
func NewGuardedExecutor(port Port, flags LiveSafetyFlags, wal *WAL) (*GuardedExecutor, error) {
	return execution.NewGuardedExecutor(port, flags, wal)
}

// OpenWAL opens or creates a write-ahead log file at path.
func OpenWAL(path string) (*WAL, error) {
	return execution.OpenWAL(path)
}

// OpenVenueWAL opens or creates a venue-pinned write-ahead log file at path.
func OpenVenueWAL(path, venue string) (*WAL, error) {
	return execution.OpenVenueWAL(path, venue)
}

// LoadSecrets loads credentials from default environment variables and 0600 secret files.
func LoadSecrets() *SecretsStore {
	return secrets.Load()
}

// LoadSecretsFrom loads credentials from explicit file paths and a lookup callback.
func LoadSecretsFrom(paths []string, getenv func(string) string) *SecretsStore {
	return secrets.LoadFrom(paths, getenv)
}

// NewKISClient constructs a KIS trading client from cfg.
// ModePaper refuses the KIS production server and ModeLive refuses the paper server.
func NewKISClient(cfg KISConfig) (*KISClient, error) {
	if cfg.Mode == ModeSim {
		return nil, fmt.Errorf("%w: ModeSim requires NewKISQuoteClient", kis.ErrAPIRejected)
	}
	return kis.NewClient(cfg)
}

// LoadKISConfigFromStore resolves KIS trading credentials for mode from store.
func LoadKISConfigFromStore(store *SecretsStore, mode Mode) (KISConfig, error) {
	return kis.LoadConfigFromStore(store, mode)
}

// NewKISQuoteClient constructs a quote-only KIS client that forbids order endpoints.
func NewKISQuoteClient(cfg KISQuoteConfig) (*KISQuoteClient, error) {
	return kis.NewQuoteClient(cfg)
}

// NewSimBroker creates a new local simulated KRX account at cfg.Path.
func NewSimBroker(cfg SimConfig, initialCash fixed.Cash) (*SimBroker, error) {
	return sim.Create(cfg, initialCash)
}

// OpenSimBroker opens an existing local simulated KRX account at cfg.Path.
func OpenSimBroker(cfg SimConfig) (*SimBroker, error) {
	return sim.Open(cfg)
}

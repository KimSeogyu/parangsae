use std::fmt;

use parangsae_core::{AssetCluster, Price, Qty, Side, Symbol, Timestamps, UtcDate};
use parangsae_pit::{AssetLifetime, PitError};
use parangsae_sim::{Cash, SimError};

/// Locked TradFi Holdout start: `2026-11-01T00:00:00Z` in UTC microseconds.
pub const TRADFI_HOLDOUT_START_US: i64 = 1_793_491_200_000_000;

/// Signed base-asset quantity at `10^8` ticks per whole share/contract. Negative is short.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, Default)]
pub struct SignedQty(pub i64);

impl SignedQty {
    pub const ZERO: Self = Self(0);

    pub const fn ticks(self) -> i64 {
        self.0
    }

    pub const fn is_zero(self) -> bool {
        self.0 == 0
    }

    pub const fn is_long(self) -> bool {
        self.0 > 0
    }

    pub const fn is_short(self) -> bool {
        self.0 < 0
    }

    pub fn from_side_qty(side: Side, qty: Qty) -> Result<Self, BacktestError> {
        let q = qty.ticks();
        match side {
            Side::Buy => Ok(Self(q)),
            Side::Sell => q
                .checked_neg()
                .map(Self)
                .ok_or(BacktestError::ArithmeticOverflow),
        }
    }

    pub fn abs_qty(self) -> Result<Qty, BacktestError> {
        let mag = self
            .0
            .checked_abs()
            .ok_or(BacktestError::ArithmeticOverflow)?;
        Qty::from_ticks(mag).map_err(|_| BacktestError::ArithmeticOverflow)
    }

    pub fn checked_add(self, rhs: Self) -> Result<Self, BacktestError> {
        self.0
            .checked_add(rhs.0)
            .map(Self)
            .ok_or(BacktestError::ArithmeticOverflow)
    }
}

/// Errors returned by `parangsae-backtestkit` (fail-closed everywhere).
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum BacktestError {
    Pit(PitError),
    Sim(SimError),
    HoldoutTimestampRefused {
        ts_us: i64,
        fence_us: i64,
    },
    UnknownInstrument(Symbol),
    DuplicateInstrument(Symbol),
    InvalidConfig(&'static str),
    InvalidOrder(&'static str),
    InvalidTransition {
        from: OrderStatus,
        to: OrderStatus,
    },
    ArithmeticOverflow,
    DivisionByZero,
    InsufficientSettledCash,
    InsufficientMargin,
    HtbLocateExceeded,
    OutsideAssetLifetime,
    AssetDelisted(Symbol),
    SelfTradeRejected,
    ConservationViolation {
        expected_ticks: i128,
        actual_ticks: i128,
    },
    LookaheadViolation,
    DuplicateOrderId(OrderId),
    OrderNotFound(OrderId),
}

impl fmt::Display for BacktestError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{self:?}")
    }
}

impl std::error::Error for BacktestError {}

impl From<PitError> for BacktestError {
    fn from(err: PitError) -> Self {
        Self::Pit(err)
    }
}

impl From<SimError> for BacktestError {
    fn from(err: SimError) -> Self {
        Self::Sim(err)
    }
}

/// Static instrument configuration registered in the backtest engine.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct InstrumentConfig {
    pub symbol: Symbol,
    pub cluster: AssetCluster,
    pub lifetime: AssetLifetime,
    pub tick_size_ticks: i64,
    pub lot_size_ticks: i64,
    pub min_notional_ticks: i64,
    pub is_htb: bool,
    pub available_short_locate: Qty,
    pub borrow_rate_bps_annual: u32,
}

impl InstrumentConfig {
    pub fn equity_default(symbol: Symbol, cluster: AssetCluster, ipo_date: UtcDate) -> Self {
        Self {
            symbol,
            cluster,
            lifetime: AssetLifetime {
                ipo_date,
                delist_date: None,
            },
            tick_size_ticks: 1_000_000,  // 0.01
            lot_size_ticks: 100_000_000, // 1 share
            min_notional_ticks: 0,
            is_htb: false,
            available_short_locate: Qty::ZERO,
            borrow_rate_bps_annual: 0,
        }
    }
}

/// One OHLCV daily/intraday bar with explicit event/available/received timestamps.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct MarketBar {
    pub symbol: Symbol,
    pub date: UtcDate,
    pub timestamps: Timestamps,
    pub open: Price,
    pub high: Price,
    pub low: Price,
    pub close: Price,
    pub volume: Qty,
    pub is_halted: bool,
}

/// L1 quote snapshot for spread-crossing slippage tests.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct QuoteTick {
    pub symbol: Symbol,
    pub timestamps: Timestamps,
    pub bid: Price,
    pub ask: Price,
    pub bid_size: Qty,
    pub ask_size: Qty,
}

/// Unique deterministic order identifier.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct OrderId(pub u64);

/// Supported order types.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum OrderType {
    Market,
    Limit(Price),
    Stop(Price),
    StopLimit { stop: Price, limit: Price },
    MarketOnOpen,
    MarketOnClose,
}

/// Supported time-in-force policies.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum TimeInForce {
    Day,
    Gtc,
    Gtd(UtcDate),
    Ioc,
    Fok,
}

/// Full order lifecycle state machine (NautilusTrader-parity).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum OrderStatus {
    PendingNew,
    Accepted,
    PartiallyFilled,
    Filled,
    PendingCancel,
    Canceled,
    Replaced,
    Expired,
    Rejected,
}

impl OrderStatus {
    pub const fn is_terminal(self) -> bool {
        matches!(
            self,
            Self::Filled | Self::Canceled | Self::Expired | Self::Rejected
        )
    }

    pub const fn is_working(self) -> bool {
        matches!(self, Self::Accepted | Self::PartiallyFilled)
    }
}

/// Working or terminal order state tracked by the engine.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Order {
    pub id: OrderId,
    pub symbol: Symbol,
    pub side: Side,
    pub order_type: OrderType,
    pub tif: TimeInForce,
    pub qty: Qty,
    pub filled_qty: Qty,
    pub status: OrderStatus,
    pub stop_triggered: bool,
    pub submitted_date: UtcDate,
    pub submitted_bar_idx: usize,
    pub release_bar_idx: usize,
    pub reject_reason: Option<&'static str>,
}

impl Order {
    pub fn remaining_qty(&self) -> Result<Qty, BacktestError> {
        let rem = self
            .qty
            .ticks()
            .checked_sub(self.filled_qty.ticks())
            .ok_or(BacktestError::ArithmeticOverflow)?;
        Qty::from_ticks(rem).map_err(|_| BacktestError::ArithmeticOverflow)
    }
}

/// Strategy-emitted order management command.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum OrderCommand {
    Submit {
        id: OrderId,
        symbol: Symbol,
        side: Side,
        order_type: OrderType,
        tif: TimeInForce,
        qty: Qty,
    },
    Cancel {
        id: OrderId,
    },
    Amend {
        id: OrderId,
        new_price: Option<Price>,
        new_qty: Option<Qty>,
    },
}

/// Executed fill emitted by the matching engine.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct FillRecord {
    pub order_id: OrderId,
    pub symbol: Symbol,
    pub date: UtcDate,
    pub bar_idx: usize,
    pub side: Side,
    pub qty: Qty,
    pub raw_price: Price,
    pub fill_price: Price,
    pub slippage_cost: Cash,
    pub fee: Cash,
    pub is_maker: bool,
}

/// Margin call / forced liquidation audit record.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct MarginCallEvent {
    pub date: UtcDate,
    pub bar_idx: usize,
    pub equity_before: Cash,
    pub maintenance_required: Cash,
    pub liquidated_symbol: Option<Symbol>,
    pub liquidated_qty: Qty,
}

/// Corporate action audit record.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CorpActionRecord {
    pub date: UtcDate,
    pub symbol: Symbol,
    pub kind: &'static str,
    pub cash_delta: Cash,
}

/// Daily financing / borrow accrual audit record.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct FinancingRecord {
    pub date: UtcDate,
    pub days_accrued: u32,
    pub borrow_fee: Cash,
    pub margin_interest: Cash,
    pub cash_credit: Cash,
    pub short_rebate: Cash,
}

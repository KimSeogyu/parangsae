//! Domain types shared by the collector, signals, execution, sim, pit,
//! backtest, backtestkit, and forward-ledger crates.
//!
//! This crate does no I/O. Signal code reads a [`Causal`] view, which exists
//! only for rows whose `available_ts` is at or before the decision time.

#![forbid(unsafe_code)]

pub mod bar;
pub mod causal;
pub mod cluster;
pub mod date;
pub mod fixed;
pub mod instrument_spec;
pub mod resample;
pub mod side;
pub mod symbol;
pub mod time;
pub mod timestamps;

pub use bar::{BarError, BarInterval, MarketBar, ResampledBar};
pub use causal::{Causal, DecisionTime, Observation};
pub use cluster::{AssetCluster, CapGroup};
pub use date::{days_from_civil, days_in_month, is_leap_year, UtcDate, MICROS_PER_DAY};
pub use fixed::{notional, Amount, FixedError, Notional, Price, Qty, Ratio, SCALE};
pub use resample::{resample_series, Bar, ResampleError};
pub use side::Side;
pub use symbol::{Symbol, SymbolError};
pub use time::{
    expected_close, require_declared_unit, require_regular_grid, source_tick_us,
    validate_close_time, Interval, KlineSpan, TimeError, TimeUnit, UnitError, UtcMicros,
    MICROS_PER_MILLIS,
};
pub use timestamps::{AvailableTs, EventTs, ReceivedTs, Timestamps};

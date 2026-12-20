//! Paper replay, tape utilities, and integer-only backtest metrics/stats.
//!
//! `clippy::float_arithmetic` is denied. Money and Sharpe stay in integer ticks.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

mod bar;
mod canon;
mod metrics;
pub mod offline_replay;
mod stats;
mod tape;
mod trial_log;

pub use bar::{Bar, FundingStamp, MarkAbsence, PremiumMinute, Tape, HOLDOUT_START_US};
pub use canon::sha256_file;
pub use metrics::{
    daily_return_tick, daily_returns_i64, div_half_even, max_drawdown, sharpe_of_return_ticks,
    sharpe_of_return_ticks_with_factor, sharpe_ticks,
};
pub use parangsae_core::UtcDate;
pub use stats::{deflated_sharpe, dsr_hurdle_sr_ann, skew_kurt, sr_var_ann_ticks, StatsError};
pub use tape::{funding_available, AppliedOverlay, Overlay, TapeConfig, TapeError};
pub use trial_log::{
    distinct_run_and_legacy_count, finish_trial, trial_id, StartRecord, TrialError, TrialLog,
    TrialRoleKind, TrialRoleMetadata,
};

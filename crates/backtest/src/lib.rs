//! Portfolio Margin funding-carry backtest, paper replay, and tape utilities.
//!
//! `clippy::float_arithmetic` is denied. Money and Sharpe stay in integer ticks.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

mod bar;
mod canon;
pub mod cli_args;
pub mod cm_delivery;
mod metrics;
pub mod offline_replay;
pub mod pm_carry;
mod stats;
mod tape;
pub mod tradfi200;
mod trial_log;
pub mod xsec_funding;

pub use bar::{Bar, FundingStamp, MarkAbsence, PremiumMinute, Tape, HOLDOUT_START_US};
pub use metrics::{max_drawdown, sharpe_of_return_ticks_with_factor, sharpe_ticks};
pub use parangsae_core::UtcDate;
pub use tape::{funding_available, AppliedOverlay, Overlay, TapeConfig, TapeError};
pub use trial_log::{finish_trial, trial_id, TrialError};

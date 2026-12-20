#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]
#![cfg_attr(not(test), deny(clippy::unwrap_used))]
#![cfg_attr(not(test), deny(clippy::expect_used))]

use std::fmt;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PitError {
    InvalidForm(String),
    InvalidPeriod,
    ConflictingSameDayFiling {
        start: parangsae_core::UtcDate,
        end: parangsae_core::UtcDate,
        filed: parangsae_core::UtcDate,
    },
    PredecessorCikGap {
        symbol: String,
    },
    InvalidSplitRatio {
        numerator: i64,
        denominator: i64,
    },
    ArithmeticOverflow,
    DoubleSplitAdjustment,
    YieldOutOfBounds {
        symbol: String,
        yield_ticks: i64,
        max_abs_ticks: i64,
    },
    NonMonotonicTimestamp,
    InvalidOhlc,
    NegativeVolume,
    NonPositivePrice,
    OutsideAssetLifetime,
}

impl fmt::Display for PitError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{self:?}")
    }
}

impl std::error::Error for PitError {}

pub mod filing;
pub mod sanity;
pub mod split;

pub use filing::{
    check_cik_continuity, select_latest_pit, CikLineage, FilingFact, PeriodKey, PeriodicForm,
    RawFact,
};
pub use sanity::{check_yield_sanity, validate_bar_series, AssetLifetime, OhlcBarRecord};
pub use split::{
    adjust_shares_for_splits, check_not_double_adjusted, SplitEvent, SplitFactor, SplitRatio,
};

//! Bars, funding stamps, certified mark absences, and the in-memory tape.

use parangsae_core::{Ratio, UtcMicros};

pub use parangsae_core::Bar;

/// Crypto Dev/Holdout fence: `2025-10-01 00:00:00 UTC`.
pub const HOLDOUT_START_US: i64 = 1_759_276_800_000_000;

/// Certified window where mark-price bars are absent from the source tape.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct MarkAbsence {
    pub first_open: UtcMicros,
    pub last_open: UtcMicros,
    pub known_source_absence: bool,
}

impl MarkAbsence {
    /// Inclusive minute count if `first_open..=last_open` is a valid non-negative 1m grid span.
    pub(crate) fn validated_minutes(&self) -> Result<i64, ()> {
        let span = self
            .last_open
            .micros()
            .checked_sub(self.first_open.micros())
            .ok_or(())?;
        if span < 0 || span % ONE_MINUTE_US != 0 {
            return Err(());
        }
        (span / ONE_MINUTE_US).checked_add(1).ok_or(())
    }
}

/// A funding settlement timestamp. `interval_hours` is the declared grid, 8 for USD-M BTCUSDT.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct FundingStamp {
    pub funding_time: UtcMicros,
    pub available: UtcMicros,
    pub rate: Ratio,
    pub interval_hours: i64,
}

/// One premium-index minute. `close_ticks` is a ratio at `10^8` and may be negative.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PremiumMinute {
    pub open_time: UtcMicros,
    pub close_ticks: i64,
    pub count: i64,
    pub available: UtcMicros,
}

/// Um bars, mark bars, funding stamps, and premium minutes.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Tape {
    pub bars: Vec<Bar>,
    pub marks: Vec<Bar>,
    pub funding: Vec<FundingStamp>,
    pub premium: Vec<PremiumMinute>,
    pub overlays: Vec<crate::tape::AppliedOverlay>,
}

pub(crate) const ONE_MINUTE_US: i64 = 60_000_000;

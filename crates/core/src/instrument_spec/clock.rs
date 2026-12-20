//! Validity instants and retrieval dates.
//!
//! `UtcDateTime` is the domain clock ([`UtcMicros`]). `UtcDate` has no
//! time-of-day, so a retrieval date cannot be used as a validity bound.
//! This module does not depend on the `time` crate: `parangsae-core` has no
//! crates.io dependencies.

pub use crate::date::UtcDate;
use crate::date::{days_from_civil, days_in_month};
use crate::time::UtcMicros;
use std::fmt;

/// UTC instant. Validity bounds use this, never [`UtcDate`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct UtcDateTime(UtcMicros);

impl UtcDateTime {
    pub const fn from_micros(ts: UtcMicros) -> Self {
        Self(ts)
    }

    pub const fn micros(self) -> UtcMicros {
        self.0
    }

    pub fn checked_add_micros(self, delta: i64) -> Option<Self> {
        self.0.checked_add_micros(delta).map(Self)
    }

    /// Calendar fields are interpreted as UTC. Years outside 1970..=2100,
    /// and impossible civil times, are `None`. There are no leap seconds.
    pub fn from_ymd_hms(
        year: i32,
        month: u8,
        day: u8,
        hour: u8,
        minute: u8,
        second: u8,
    ) -> Option<Self> {
        if !(1970..=2100).contains(&year) || hour > 23 || minute > 59 || second > 59 {
            return None;
        }
        let year_i = i64::from(year);
        let month_i = i64::from(month);
        let day_i = i64::from(day);
        if month == 0 || day == 0 || day > days_in_month(year, month) {
            return None;
        }
        let days = days_from_civil(year_i, month_i, day_i);
        let secs = days.checked_mul(86_400)?;
        let secs = secs.checked_add(i64::from(hour).checked_mul(3_600)?)?;
        let secs = secs.checked_add(i64::from(minute).checked_mul(60)?)?;
        let secs = secs.checked_add(i64::from(second))?;
        let micros = secs.checked_mul(1_000_000)?;
        Some(Self(UtcMicros::from_micros(micros)))
    }

    pub fn from_epoch_millis(millis: i64) -> Option<Self> {
        if millis < 0 {
            return None;
        }
        let micros = millis.checked_mul(1_000)?;
        Some(Self(UtcMicros::from_micros(micros)))
    }
}

impl fmt::Display for UtcDateTime {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}", self.0)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn unix_epoch_and_listing_match_known_instants() -> Result<(), String> {
        let epoch = UtcDateTime::from_ymd_hms(1970, 1, 1, 0, 0, 0).ok_or("epoch")?;
        if epoch.micros().micros() != 0 {
            return Err(format!("epoch {}", epoch.micros()));
        }
        let listing = UtcDateTime::from_ymd_hms(2019, 9, 25, 8, 0, 0).ok_or("listing")?;
        if listing.micros().micros() != 1_569_398_400_000_000 {
            return Err(format!("listing {}", listing.micros()));
        }
        let server = UtcDateTime::from_epoch_millis(1_609_789_862_039).ok_or("server")?;
        if server.micros().micros() != 1_609_789_862_039_000 {
            return Err(format!("server {}", server.micros()));
        }
        Ok(())
    }

    #[test]
    fn impossible_days_are_rejected() -> Result<(), String> {
        if UtcDateTime::from_ymd_hms(2021, 2, 29, 0, 0, 0).is_some() {
            return Err("2021-02-29 was accepted".to_string());
        }
        if UtcDate::from_ymd(2019, 9, 31).is_some() {
            return Err("2019-09-31 was accepted".to_string());
        }
        if UtcDateTime::from_ymd_hms(1969, 12, 31, 0, 0, 0).is_some() {
            return Err("1969-12-31 was accepted".to_string());
        }
        Ok(())
    }
}

//! Canonical UTC civil calendar date (`YYYY-MM-DD`).
//!
//! Uses Howard Hinnant's public-domain civil-from-days / days-from-civil algorithm.
//! Single source of truth across `parangsae-core`, `parangsae-collector`,
//! `parangsae-pit`, `parangsae-backtest`, `parangsae-backtestkit`, and
//! `parangsae-forward-ledger`.

use std::fmt;

use crate::time::UtcMicros;

/// Microseconds in one UTC civil day (no leap seconds).
pub const MICROS_PER_DAY: i64 = 86_400_000_000;

/// UTC calendar date with no time-of-day component.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct UtcDate {
    year: i32,
    month: u8,
    day: u8,
}

impl UtcDate {
    /// Validates `(year, month, day)` against the proleptic Gregorian calendar.
    pub const fn from_ymd(year: i32, month: u8, day: u8) -> Option<Self> {
        if month < 1 || month > 12 || day < 1 || day > days_in_month(year, month) {
            return None;
        }
        Some(Self { year, month, day })
    }

    /// Constructor for compile-time constants already verified against the calendar.
    pub const fn known(year: i32, month: u8, day: u8) -> Self {
        Self { year, month, day }
    }

    /// Strictly parses `YYYY-MM-DD` (exact 4-2-2 ASCII digits).
    pub fn parse(text: &str) -> Option<Self> {
        let mut parts = text.split('-');
        let year = parts.next()?;
        let month = parts.next()?;
        let day = parts.next()?;
        if parts.next().is_some()
            || year.len() != 4
            || month.len() != 2
            || day.len() != 2
            || !year.bytes().all(|b| b.is_ascii_digit())
            || !month.bytes().all(|b| b.is_ascii_digit())
            || !day.bytes().all(|b| b.is_ascii_digit())
        {
            return None;
        }
        let year = year.parse::<i32>().ok()?;
        let month = month.parse::<u8>().ok()?;
        let day = day.parse::<u8>().ok()?;
        Self::from_ymd(year, month, day)
    }

    pub const fn year(self) -> i32 {
        self.year
    }

    pub const fn month(self) -> u8 {
        self.month
    }

    pub const fn day(self) -> u8 {
        self.day
    }

    /// Next UTC civil day.
    pub const fn next(self) -> Self {
        if self.day < days_in_month(self.year, self.month) {
            Self {
                year: self.year,
                month: self.month,
                day: self.day + 1,
            }
        } else if self.month < 12 {
            Self {
                year: self.year,
                month: self.month + 1,
                day: 1,
            }
        } else {
            Self {
                year: self.year + 1,
                month: 1,
                day: 1,
            }
        }
    }

    /// Previous UTC civil day.
    pub const fn prev(self) -> Self {
        if self.day > 1 {
            Self {
                year: self.year,
                month: self.month,
                day: self.day - 1,
            }
        } else if self.month > 1 {
            let month = self.month - 1;
            Self {
                year: self.year,
                month,
                day: days_in_month(self.year, month),
            }
        } else {
            Self {
                year: self.year - 1,
                month: 12,
                day: 31,
            }
        }
    }

    /// Shifts this date by `delta` calendar days (positive or negative).
    pub fn add_days(self, delta: i64) -> Option<Self> {
        let days = self.epoch_days().checked_add(delta)?;
        Self::from_epoch_days(days)
    }

    /// Signed days since `1970-01-01` (Unix epoch = `0`).
    pub const fn epoch_days(self) -> i64 {
        days_from_civil(self.year as i64, self.month as i64, self.day as i64)
    }

    /// Converts signed days since `1970-01-01` back to a civil date.
    pub fn from_epoch_days(days: i64) -> Option<Self> {
        let z = days.checked_add(719_468)?;
        let era = if z >= 0 { z } else { z.checked_sub(146_096)? } / 146_097;
        let doe = u64::try_from(z - era * 146_097).ok()?;
        let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
        let y = i64::try_from(yoe).ok()?.checked_add(era * 400)?;
        let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
        let mp = (5 * doy + 2) / 153;
        let d = doy - (153 * mp + 2) / 5 + 1;
        let m = if mp < 10 { mp + 3 } else { mp - 9 };
        let year = y.checked_add(i64::from(m <= 2))?;
        let year = i32::try_from(year).ok()?;
        let month = u8::try_from(m).ok()?;
        let day = u8::try_from(d).ok()?;
        Self::from_ymd(year, month, day)
    }

    /// Fallible inclusive UTC midnight start timestamp of this date.
    pub fn try_start_us(self) -> Option<UtcMicros> {
        self.epoch_days()
            .checked_mul(MICROS_PER_DAY)
            .map(UtcMicros::from_micros)
    }

    /// Inclusive UTC midnight start timestamp of this date.
    pub fn start_us(self) -> UtcMicros {
        self.try_start_us().expect("UTC date fits in microseconds")
    }

    /// Fallible exclusive UTC midnight end timestamp (`self.next().try_start_us()`).
    pub fn try_end_us(self) -> Option<UtcMicros> {
        self.next().try_start_us()
    }

    /// Exclusive UTC midnight end timestamp (equal to `self.next().start_us()`).
    pub fn end_us(self) -> UtcMicros {
        self.next().start_us()
    }

    /// Fallible UTC civil date containing `ts`.
    pub fn try_from_micros(ts: UtcMicros) -> Option<Self> {
        let days = ts.micros().div_euclid(MICROS_PER_DAY);
        Self::from_epoch_days(days)
    }

    /// UTC civil date containing `ts`. Midnight belongs to the new day.
    pub fn from_micros(ts: UtcMicros) -> Self {
        Self::try_from_micros(ts).expect("UtcMicros maps to a valid UtcDate")
    }
}

impl fmt::Display for UtcDate {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{:04}-{:02}-{:02}", self.year, self.month, self.day)
    }
}

/// True iff `year` is a leap year in the proleptic Gregorian calendar.
pub const fn is_leap_year(year: i32) -> bool {
    year % 4 == 0 && (year % 100 != 0 || year % 400 == 0)
}

/// Number of days in `(year, month)` or `0` for invalid months.
pub const fn days_in_month(year: i32, month: u8) -> u8 {
    match month {
        1 | 3 | 5 | 7 | 8 | 10 | 12 => 31,
        4 | 6 | 9 | 11 => 30,
        2 if is_leap_year(year) => 29,
        2 => 28,
        _ => 0,
    }
}

/// Howard Hinnant's civil-to-days function: signed days since `1970-01-01`.
pub const fn days_from_civil(mut year: i64, month: i64, day: i64) -> i64 {
    if month <= 2 {
        year -= 1;
    }
    let era = if year >= 0 { year } else { year - 399 } / 400;
    let yoe = year - era * 400;
    let mp = if month > 2 { month - 3 } else { month + 9 };
    let doy = (153 * mp + 2) / 5 + day - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    era * 146_097 + doe - 719_468
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn unix_epoch_and_round_trip() {
        let epoch = UtcDate::parse("1970-01-01").unwrap();
        assert_eq!(epoch.epoch_days(), 0);
        assert_eq!(epoch.start_us().micros(), 0);
        assert_eq!(epoch.end_us().micros(), MICROS_PER_DAY);
        assert_eq!(
            UtcDate::from_micros(UtcMicros::from_micros(0)).to_string(),
            "1970-01-01"
        );
        assert_eq!(
            UtcDate::from_micros(UtcMicros::from_micros(MICROS_PER_DAY - 1)).to_string(),
            "1970-01-01"
        );
        assert_eq!(
            UtcDate::from_micros(UtcMicros::from_micros(MICROS_PER_DAY)).to_string(),
            "1970-01-02"
        );
        assert_eq!(
            UtcDate::from_micros(UtcMicros::from_micros(-1)).to_string(),
            "1969-12-31"
        );
        let start = UtcDate::parse("2024-01-01").unwrap();
        assert_eq!(start.start_us().micros(), 1_704_067_200_000_000);
        assert_eq!(UtcDate::from_micros(start.start_us()), start);
        assert_eq!(UtcDate::from_epoch_days(start.epoch_days()), Some(start));
    }

    #[test]
    fn leap_years_and_navigation() {
        assert!(is_leap_year(2000));
        assert!(is_leap_year(2024));
        assert!(!is_leap_year(1900));
        assert!(!is_leap_year(2023));
        assert!(UtcDate::from_ymd(2024, 2, 29).is_some());
        assert!(UtcDate::from_ymd(2000, 2, 29).is_some());
        assert!(UtcDate::from_ymd(1900, 2, 29).is_none());
        assert!(UtcDate::from_ymd(2023, 2, 29).is_none());
        assert!(UtcDate::parse("2024-02-30").is_none());
        assert!(UtcDate::parse("2023-02-29").is_none());
        assert!(UtcDate::parse("2024-2-01").is_none());
        assert!(UtcDate::parse("+024-01-01").is_none());

        let leap = UtcDate::parse("2024-02-29").unwrap();
        assert_eq!(leap.next().to_string(), "2024-03-01");
        assert_eq!(leap.next().prev(), leap);
        assert_eq!(leap.prev().to_string(), "2024-02-28");
        assert_eq!(leap.add_days(365).unwrap().to_string(), "2025-02-28");
        assert_eq!(leap.add_days(-365).unwrap().to_string(), "2023-03-01");

        let dec31 = UtcDate::parse("2024-12-31").unwrap();
        let jan01 = UtcDate::parse("2025-01-01").unwrap();
        assert_eq!(dec31.next(), jan01);
        assert_eq!(jan01.prev(), dec31);
        assert_eq!(dec31.try_start_us(), Some(dec31.start_us()));
        assert_eq!(dec31.try_end_us(), Some(jan01.start_us()));
        assert_eq!(UtcDate::try_from_micros(dec31.start_us()), Some(dec31));
        assert!(UtcDate::known(i32::MAX, 1, 1).try_start_us().is_none());
    }
}

//! DST-aware TradFi session classification and funding cadence types.
//!
//! All calendar and `America/New_York` DST transitions are computed purely from
//! UTC microseconds via integer Gregorian arithmetic (Energy Policy Act of 2005
//! rules: DST starts 2nd Sunday of March at 07:00 UTC and ends 1st Sunday of
//! November at 06:00 UTC). No external timezone database, runtime clock, or
//! floating-point arithmetic is used.

use std::fmt;

use crate::time::UtcMicros;

const MICROS_PER_SEC: i64 = 1_000_000;
const SECS_PER_MINUTE: i64 = 60;
const SECS_PER_HOUR: i64 = 3_600;
const SECS_PER_DAY: i64 = 86_400;
const EST_OFFSET_SECS: i64 = -5 * SECS_PER_HOUR;
const EDT_OFFSET_SECS: i64 = -4 * SECS_PER_HOUR;

/// Trading session state for a Binance TradFi perpetual underlying.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum TradFiSession {
    /// Regular trading hours with primary underlying liquidity.
    RthLiquid,
    /// Pre-market, post-market, or off-peak 24/5 Globex session.
    ExtendedHours,
    /// Underlying primary exchange is closed (weekend, overnight, or daily break).
    UnderlyingClosed,
    /// Pre-open / reopen auction window immediately before primary liquidity opens.
    PreReopenAuction,
    /// Explicit corporate-action / special-dividend adjustment window.
    SpecialDividendWindow,
}

impl TradFiSession {
    pub const fn is_tradeable(self) -> bool {
        matches!(self, Self::RthLiquid | Self::ExtendedHours)
    }

    pub const fn is_liquid(self) -> bool {
        matches!(self, Self::RthLiquid)
    }
}

impl fmt::Display for TradFiSession {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::RthLiquid => write!(f, "rth_liquid"),
            Self::ExtendedHours => write!(f, "extended_hours"),
            Self::UnderlyingClosed => write!(f, "underlying_closed"),
            Self::PreReopenAuction => write!(f, "pre_reopen_auction"),
            Self::SpecialDividendWindow => write!(f, "special_dividend_window"),
        }
    }
}

/// Underlying market calendar schedule for a Binance TradFi contract.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum TradFiSchedule {
    /// US equities and ETFs (`America/New_York` DST-aware).
    ///
    /// Mon-Fri ET:
    /// - `04:00..09:15` ExtendedHours (pre-market)
    /// - `09:15..09:30` PreReopenAuction (opening auction imbalance window)
    /// - `09:30..16:00` RthLiquid (NYSE/Nasdaq RTH)
    /// - `16:00..20:00` ExtendedHours (after-hours)
    /// - `20:00..04:00` and Sat/Sun: UnderlyingClosed
    UsEquityEtf,
    /// 24/5 metals and commodities (`CME` COMEX/NYMEX & `LBMA` schedule in `America/New_York`).
    ///
    /// - Sat all day, Fri `>= 17:00 ET`, Sun `< 17:30 ET`: UnderlyingClosed
    /// - Sun `17:30..18:00 ET`, Mon-Thu `17:45..18:00 ET`: PreReopenAuction
    /// - Mon-Thu `17:00..17:45 ET`: UnderlyingClosed (CME maintenance break)
    /// - Mon-Fri `08:00..17:00 ET`: RthLiquid (London/NY overlap & COMEX core hours)
    /// - Remaining open hours (Sun `>= 18:00 ET`, Mon-Fri `00:00..08:00 ET`, Mon-Thu `18:00..24:00 ET`): ExtendedHours
    MetalsCommodities24x5,
}

/// Half-open `[start, end)` UTC window marking a special dividend adjustment period.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct SpecialDividendWindowSpan {
    start: UtcMicros,
    end: UtcMicros,
}

impl SpecialDividendWindowSpan {
    pub fn new(start: UtcMicros, end: UtcMicros) -> Result<Self, TradFiSessionError> {
        if start >= end {
            return Err(TradFiSessionError::InvalidDividendWindow { start, end });
        }
        Ok(Self { start, end })
    }

    pub const fn start(self) -> UtcMicros {
        self.start
    }

    pub const fn end(self) -> UtcMicros {
        self.end
    }

    pub const fn contains(self, ts: UtcMicros) -> bool {
        ts.micros() >= self.start.micros() && ts.micros() < self.end.micros()
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum TradFiSessionError {
    InvalidDividendWindow { start: UtcMicros, end: UtcMicros },
}

impl fmt::Display for TradFiSessionError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidDividendWindow { start, end } => {
                write!(
                    f,
                    "special dividend window start {start} must be before end {end}"
                )
            }
        }
    }
}

impl std::error::Error for TradFiSessionError {}

/// Perpetual funding settlement cadence across Binance TradFi contracts.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum FundingCadence {
    /// 1-hour funding cadence activated during special dividend / corporate-action events.
    Hours1SpecialDividend,
    /// 4-hour funding cadence (standard for commodities / metals perpetuals).
    Hours4,
    /// 8-hour funding cadence (standard for equity / ETF perpetuals).
    Hours8,
}

impl FundingCadence {
    pub const fn hours(self) -> u8 {
        match self {
            Self::Hours1SpecialDividend => 1,
            Self::Hours4 => 4,
            Self::Hours8 => 8,
        }
    }

    pub const fn micros(self) -> i64 {
        match self {
            Self::Hours1SpecialDividend => 3_600_000_000,
            Self::Hours4 => 14_400_000_000,
            Self::Hours8 => 28_800_000_000,
        }
    }

    pub const fn periods_per_day(self) -> u8 {
        match self {
            Self::Hours1SpecialDividend => 24,
            Self::Hours4 => 6,
            Self::Hours8 => 3,
        }
    }

    pub const fn from_hours(hours: u8) -> Option<Self> {
        match hours {
            1 => Some(Self::Hours1SpecialDividend),
            4 => Some(Self::Hours4),
            8 => Some(Self::Hours8),
            _ => None,
        }
    }

    pub const fn is_aligned(self, ts: UtcMicros) -> bool {
        ts.micros().rem_euclid(self.micros()) == 0
    }
}

impl fmt::Display for FundingCadence {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Hours1SpecialDividend => write!(f, "1h-special-dividend"),
            Self::Hours4 => write!(f, "4h"),
            Self::Hours8 => write!(f, "8h"),
        }
    }
}

/// Returns `true` when `ts` falls in `America/New_York` Daylight Saving Time (EDT, UTC-4).
pub fn is_us_eastern_dst(ts: UtcMicros) -> bool {
    let utc_secs = ts.micros().div_euclid(MICROS_PER_SEC);
    let utc_days = utc_secs.div_euclid(SECS_PER_DAY);
    let (year, _, _) = civil_from_days(utc_days);
    let dst_start = us_eastern_dst_start_utc_secs(year);
    let dst_end = us_eastern_dst_end_utc_secs(year);
    utc_secs >= dst_start && utc_secs < dst_end
}

/// UTC offset in seconds for `America/New_York` at `ts` (`-14_400` in EDT, `-18_000` in EST).
pub fn us_eastern_offset_secs(ts: UtcMicros) -> i64 {
    if is_us_eastern_dst(ts) {
        EDT_OFFSET_SECS
    } else {
        EST_OFFSET_SECS
    }
}

/// Classify `ts` under `schedule` with no corporate-action overrides.
pub fn classify_tradfi_session(ts: UtcMicros, schedule: TradFiSchedule) -> TradFiSession {
    classify_tradfi_session_with_events(ts, schedule, &[])
}

/// Classify `ts` under `schedule`, giving precedence to any matching [`SpecialDividendWindowSpan`].
pub fn classify_tradfi_session_with_events(
    ts: UtcMicros,
    schedule: TradFiSchedule,
    dividend_windows: &[SpecialDividendWindowSpan],
) -> TradFiSession {
    if dividend_windows.iter().any(|window| window.contains(ts)) {
        return TradFiSession::SpecialDividendWindow;
    }
    let utc_secs = ts.micros().div_euclid(MICROS_PER_SEC);
    let et_secs = utc_secs + us_eastern_offset_secs(ts);
    let et_days = et_secs.div_euclid(SECS_PER_DAY);
    let et_sec_of_day = et_secs.rem_euclid(SECS_PER_DAY);
    let et_minute = et_sec_of_day / SECS_PER_MINUTE;
    let et_dow = weekday_from_days(et_days); // 0=Sun, 1=Mon, ..., 5=Fri, 6=Sat

    match schedule {
        TradFiSchedule::UsEquityEtf => classify_us_equity(et_dow, et_minute),
        TradFiSchedule::MetalsCommodities24x5 => classify_metals_24x5(et_dow, et_minute),
    }
}

fn classify_us_equity(et_dow: i64, et_minute: i64) -> TradFiSession {
    if et_dow == 0 || et_dow == 6 {
        return TradFiSession::UnderlyingClosed;
    }
    if !(240..1_200).contains(&et_minute) {
        return TradFiSession::UnderlyingClosed;
    }
    if (570..960).contains(&et_minute) {
        return TradFiSession::RthLiquid;
    }
    if (555..570).contains(&et_minute) {
        return TradFiSession::PreReopenAuction;
    }
    TradFiSession::ExtendedHours
}

fn classify_metals_24x5(et_dow: i64, et_minute: i64) -> TradFiSession {
    match et_dow {
        6 => TradFiSession::UnderlyingClosed,
        0 => {
            if et_minute < 1_050 {
                TradFiSession::UnderlyingClosed
            } else if et_minute < 1_080 {
                TradFiSession::PreReopenAuction
            } else {
                TradFiSession::ExtendedHours
            }
        }
        5 => {
            if et_minute >= 1_020 {
                TradFiSession::UnderlyingClosed
            } else if et_minute >= 480 {
                TradFiSession::RthLiquid
            } else {
                TradFiSession::ExtendedHours
            }
        }
        // Mon..=Thu
        _ => {
            if (480..1_020).contains(&et_minute) {
                TradFiSession::RthLiquid
            } else if (1_020..1_065).contains(&et_minute) {
                TradFiSession::UnderlyingClosed
            } else if (1_065..1_080).contains(&et_minute) {
                TradFiSession::PreReopenAuction
            } else {
                TradFiSession::ExtendedHours
            }
        }
    }
}

/// 2nd Sunday of March at 02:00 EST (= 07:00 UTC).
fn us_eastern_dst_start_utc_secs(year: i64) -> i64 {
    let mar1_days = days_from_civil(year, 3, 1);
    let mar1_dow = weekday_from_days(mar1_days);
    let offset_to_first_sun = (7 - mar1_dow) % 7;
    let second_sun_days = mar1_days + offset_to_first_sun + 7;
    second_sun_days * SECS_PER_DAY + 7 * SECS_PER_HOUR
}

/// 1st Sunday of November at 02:00 EDT (= 06:00 UTC).
fn us_eastern_dst_end_utc_secs(year: i64) -> i64 {
    let nov1_days = days_from_civil(year, 11, 1);
    let nov1_dow = weekday_from_days(nov1_days);
    let offset_to_first_sun = (7 - nov1_dow) % 7;
    let first_sun_days = nov1_days + offset_to_first_sun;
    first_sun_days * SECS_PER_DAY + 6 * SECS_PER_HOUR
}

/// Day of week from Unix epoch days (`0 = Sunday`, ..., `6 = Saturday`).
/// 1970-01-01 was Thursday (`4`).
fn weekday_from_days(days_since_epoch: i64) -> i64 {
    (days_since_epoch + 4).rem_euclid(7)
}

/// Howard Hinnant's proleptic Gregorian days-since-1970-01-01 formula.
fn days_from_civil(year: i64, month: u8, day: u8) -> i64 {
    let y = year - i64::from(month <= 2);
    let era = y.div_euclid(400);
    let yoe = y - era * 400;
    let m = i64::from(month);
    let doy = (153 * (m + if m > 2 { -3 } else { 9 }) + 2) / 5 + i64::from(day) - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    era * 146_097 + doe - 719_468
}

/// Inverse of [`days_from_civil`]: Unix epoch days to `(year, month, day)`.
fn civil_from_days(days_since_epoch: i64) -> (i64, u8, u8) {
    let z = days_since_epoch + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z - era * 146_097;
    let yoe = (doe - doe / 1_460 + doe / 36_524 - doe / 146_096) / 365;
    let y = yoe + era * 400;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = mp + if mp < 10 { 3 } else { -9 };
    let year = y + i64::from(m <= 2);
    (year, m as u8, d as u8)
}

#[cfg(test)]
mod tests {
    use super::*;
    use proptest::prelude::*;

    fn utc(year: i64, month: u8, day: u8, hour: i64, minute: i64, sec: i64) -> UtcMicros {
        let days = days_from_civil(year, month, day);
        let secs = days * SECS_PER_DAY + hour * SECS_PER_HOUR + minute * SECS_PER_MINUTE + sec;
        UtcMicros::from_micros(secs * MICROS_PER_SEC)
    }

    #[test]
    fn civil_calendar_roundtrips_key_dates_and_leap_day() {
        for (y, m, d, expected_dow) in [
            (1970, 1, 1, 4),  // Thursday
            (2024, 2, 29, 4), // Leap day Thursday
            (2024, 3, 10, 0), // 2nd Sun March 2024
            (2024, 11, 3, 0), // 1st Sun Nov 2024
            (2025, 3, 9, 0),  // 2nd Sun March 2025
            (2025, 11, 2, 0), // 1st Sun Nov 2025
            (2026, 3, 8, 0),  // 2nd Sun March 2026
            (2026, 11, 1, 0), // 1st Sun Nov 2026
        ] {
            let days = days_from_civil(y, m, d);
            assert_eq!(civil_from_days(days), (y, m, d));
            assert_eq!(weekday_from_days(days), expected_dow);
        }
    }

    #[test]
    fn us_eastern_dst_transitions_match_exact_microsecond_boundaries() {
        let transitions = [
            // (year, spring_month, spring_day, fall_month, fall_day)
            (2024, 3, 10, 11, 3),
            (2025, 3, 9, 11, 2),
            (2026, 3, 8, 11, 1),
        ];
        for (y, sm, sd, fm, fd) in transitions {
            let spring = utc(y, sm, sd, 7, 0, 0);
            let before_spring = UtcMicros::from_micros(spring.micros() - 1);
            assert!(!is_us_eastern_dst(before_spring));
            assert_eq!(us_eastern_offset_secs(before_spring), EST_OFFSET_SECS);
            assert!(is_us_eastern_dst(spring));
            assert_eq!(us_eastern_offset_secs(spring), EDT_OFFSET_SECS);

            let fall = utc(y, fm, fd, 6, 0, 0);
            let before_fall = UtcMicros::from_micros(fall.micros() - 1);
            assert!(is_us_eastern_dst(before_fall));
            assert_eq!(us_eastern_offset_secs(before_fall), EDT_OFFSET_SECS);
            assert!(!is_us_eastern_dst(fall));
            assert_eq!(us_eastern_offset_secs(fall), EST_OFFSET_SECS);
        }
    }

    #[test]
    fn us_equity_sessions_shift_with_dst_between_winter_and_summer() {
        // Winter EST (UTC-5): 2026-01-15 (Thursday)
        // 09:30 EST = 14:30 UTC, 16:00 EST = 21:00 UTC
        assert_eq!(
            classify_tradfi_session(utc(2026, 1, 15, 8, 59, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::UnderlyingClosed
        );
        assert_eq!(
            classify_tradfi_session(utc(2026, 1, 15, 9, 0, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::ExtendedHours
        );
        assert_eq!(
            classify_tradfi_session(utc(2026, 1, 15, 14, 15, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::PreReopenAuction
        );
        assert_eq!(
            classify_tradfi_session(utc(2026, 1, 15, 14, 30, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::RthLiquid
        );
        assert_eq!(
            classify_tradfi_session(utc(2026, 1, 15, 20, 59, 59), TradFiSchedule::UsEquityEtf),
            TradFiSession::RthLiquid
        );
        assert_eq!(
            classify_tradfi_session(utc(2026, 1, 15, 21, 0, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::ExtendedHours
        );
        assert_eq!(
            classify_tradfi_session(utc(2026, 1, 16, 1, 0, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::UnderlyingClosed
        );

        // Summer EDT (UTC-4): 2026-07-15 (Wednesday)
        // 09:15 EDT = 13:15 UTC, 09:30 EDT = 13:30 UTC, 16:00 EDT = 20:00 UTC
        assert_eq!(
            classify_tradfi_session(utc(2026, 7, 15, 13, 15, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::PreReopenAuction
        );
        assert_eq!(
            classify_tradfi_session(utc(2026, 7, 15, 13, 30, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::RthLiquid
        );
        assert_eq!(
            classify_tradfi_session(utc(2026, 7, 15, 20, 0, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::ExtendedHours
        );
        assert_eq!(
            classify_tradfi_session(utc(2026, 7, 16, 0, 0, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::UnderlyingClosed
        );

        // Weekend closed
        assert_eq!(
            classify_tradfi_session(utc(2026, 7, 18, 15, 0, 0), TradFiSchedule::UsEquityEtf),
            TradFiSession::UnderlyingClosed
        );
    }

    #[test]
    fn metals_24x5_tracks_weekend_close_and_daily_maintenance_break() {
        // Summer EDT (UTC-4): 2026-07-17 is Friday, 2026-07-18 Saturday, 2026-07-19 Sunday
        // Friday 16:59 EDT (20:59 UTC) -> RthLiquid; 17:00 EDT (21:00 UTC) -> UnderlyingClosed
        assert_eq!(
            classify_tradfi_session(
                utc(2026, 7, 17, 20, 59, 0),
                TradFiSchedule::MetalsCommodities24x5
            ),
            TradFiSession::RthLiquid
        );
        assert_eq!(
            classify_tradfi_session(
                utc(2026, 7, 17, 21, 0, 0),
                TradFiSchedule::MetalsCommodities24x5
            ),
            TradFiSession::UnderlyingClosed
        );
        // Saturday -> UnderlyingClosed
        assert_eq!(
            classify_tradfi_session(
                utc(2026, 7, 18, 16, 0, 0),
                TradFiSchedule::MetalsCommodities24x5
            ),
            TradFiSession::UnderlyingClosed
        );
        // Sunday 17:29 EDT (21:29 UTC) -> UnderlyingClosed
        // Sunday 17:30 EDT (21:30 UTC) -> PreReopenAuction
        // Sunday 18:00 EDT (22:00 UTC) -> ExtendedHours
        assert_eq!(
            classify_tradfi_session(
                utc(2026, 7, 19, 21, 29, 0),
                TradFiSchedule::MetalsCommodities24x5
            ),
            TradFiSession::UnderlyingClosed
        );
        assert_eq!(
            classify_tradfi_session(
                utc(2026, 7, 19, 21, 30, 0),
                TradFiSchedule::MetalsCommodities24x5
            ),
            TradFiSession::PreReopenAuction
        );
        assert_eq!(
            classify_tradfi_session(
                utc(2026, 7, 19, 22, 0, 0),
                TradFiSchedule::MetalsCommodities24x5
            ),
            TradFiSession::ExtendedHours
        );
        // Monday 17:00..17:45 EDT (21:00..21:45 UTC) maintenance break -> UnderlyingClosed
        // Monday 17:45..18:00 EDT (21:45..22:00 UTC) -> PreReopenAuction
        assert_eq!(
            classify_tradfi_session(
                utc(2026, 7, 20, 21, 0, 0),
                TradFiSchedule::MetalsCommodities24x5
            ),
            TradFiSession::UnderlyingClosed
        );
        assert_eq!(
            classify_tradfi_session(
                utc(2026, 7, 20, 21, 45, 0),
                TradFiSchedule::MetalsCommodities24x5
            ),
            TradFiSession::PreReopenAuction
        );
    }

    #[test]
    fn special_dividend_window_takes_precedence_and_validates_bounds() {
        let start = utc(2026, 7, 15, 14, 0, 0);
        let end = utc(2026, 7, 15, 16, 0, 0);
        assert_eq!(
            SpecialDividendWindowSpan::new(start, start),
            Err(TradFiSessionError::InvalidDividendWindow { start, end: start })
        );
        assert_eq!(
            SpecialDividendWindowSpan::new(end, start),
            Err(TradFiSessionError::InvalidDividendWindow {
                start: end,
                end: start
            })
        );
        let span = SpecialDividendWindowSpan::new(start, end).unwrap();
        assert_eq!(
            classify_tradfi_session_with_events(start, TradFiSchedule::UsEquityEtf, &[span]),
            TradFiSession::SpecialDividendWindow
        );
        assert_eq!(
            classify_tradfi_session_with_events(end, TradFiSchedule::UsEquityEtf, &[span]),
            TradFiSession::RthLiquid
        );
    }

    #[test]
    fn funding_cadence_constants_and_alignment() {
        assert_eq!(
            FundingCadence::from_hours(1),
            Some(FundingCadence::Hours1SpecialDividend)
        );
        assert_eq!(FundingCadence::from_hours(4), Some(FundingCadence::Hours4));
        assert_eq!(FundingCadence::from_hours(8), Some(FundingCadence::Hours8));
        assert_eq!(FundingCadence::from_hours(2), None);

        assert_eq!(FundingCadence::Hours1SpecialDividend.periods_per_day(), 24);
        assert_eq!(FundingCadence::Hours4.periods_per_day(), 6);
        assert_eq!(FundingCadence::Hours8.periods_per_day(), 3);

        let h4 = utc(2026, 7, 15, 4, 0, 0);
        assert!(FundingCadence::Hours1SpecialDividend.is_aligned(h4));
        assert!(FundingCadence::Hours4.is_aligned(h4));
        assert!(!FundingCadence::Hours8.is_aligned(h4));
    }

    proptest! {
        #![proptest_config(ProptestConfig::with_cases(128))]

        #[test]
        fn civil_days_roundtrip_arbitrary_epoch_days(days in -100_000i64..100_000i64) {
            let (y, m, d) = civil_from_days(days);
            prop_assert!((1..=12).contains(&m));
            prop_assert!((1..=31).contains(&d));
            prop_assert_eq!(days_from_civil(y, m, d), days);
        }
    }
}

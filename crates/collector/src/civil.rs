//! UTC civil dates. The collector partitions by these days. No timezone database.

pub use parangsae_core::days_in_month;
use parangsae_core::{UtcDate, UtcMicros, MICROS_PER_DAY};

#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct CivilDay(UtcDate);

impl CivilDay {
    pub const fn new(year: i32, month: u8, day: u8) -> Option<Self> {
        match UtcDate::from_ymd(year, month, day) {
            Some(date) => Some(Self(date)),
            None => None,
        }
    }

    pub const fn year(self) -> i32 {
        self.0.year()
    }

    pub const fn month(self) -> u8 {
        self.0.month()
    }

    pub const fn day(self) -> u8 {
        self.0.day()
    }

    pub const fn as_utc_date(self) -> UtcDate {
        self.0
    }

    pub const fn next(self) -> Self {
        Self(self.0.next())
    }

    pub const fn epoch_days(self) -> i64 {
        self.0.epoch_days()
    }

    pub fn start_us(self) -> UtcMicros {
        UtcMicros::from_micros(self.epoch_days().saturating_mul(MICROS_PER_DAY))
    }

    pub fn end_us(self) -> UtcMicros {
        self.next().start_us()
    }
}

impl From<UtcDate> for CivilDay {
    fn from(date: UtcDate) -> Self {
        Self(date)
    }
}

impl From<CivilDay> for UtcDate {
    fn from(day: CivilDay) -> Self {
        day.0
    }
}

impl std::fmt::Display for CivilDay {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}", self.0)
    }
}

pub fn day_of(ts: UtcMicros) -> Result<CivilDay, super::Error> {
    if ts.micros() < 0 {
        return Err(super::Error::check(
            "date",
            "timestamp is before the unix epoch",
        ));
    }
    let days = ts.micros() / MICROS_PER_DAY;
    UtcDate::from_epoch_days(days)
        .map(CivilDay)
        .ok_or_else(|| super::Error::check("date", "day is out of range"))
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct DayRange {
    pub from: CivilDay,
    pub to: CivilDay,
}

impl DayRange {
    pub fn new(from: CivilDay, to: CivilDay) -> Result<Self, super::Error> {
        if from > to {
            return Err(super::Error::Usage(
                "date range is reversed; --from must be on or before --to".into(),
            ));
        }
        Ok(Self { from, to })
    }

    pub fn days(self) -> Vec<CivilDay> {
        let mut out = Vec::new();
        let mut cursor = self.from;
        loop {
            out.push(cursor);
            if cursor == self.to {
                break;
            }
            cursor = cursor.next();
        }
        out
    }

    pub fn contains(self, day: CivilDay) -> bool {
        self.from <= day && day <= self.to
    }

    pub fn start_us(self) -> UtcMicros {
        self.from.start_us()
    }

    pub fn end_us(self) -> UtcMicros {
        self.to.end_us()
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct YearMonth {
    pub year: i32,
    pub month: u8,
}

impl YearMonth {
    pub fn new(year: i32, month: u8) -> Option<Self> {
        if (1..=12).contains(&month) {
            Some(Self { year, month })
        } else {
            None
        }
    }

    pub fn first(self) -> CivilDay {
        CivilDay::new(self.year, self.month, 1).expect("month 1..=12 has a first day")
    }

    pub fn last(self) -> CivilDay {
        let day = days_in_month(self.year, self.month);
        CivilDay::new(self.year, self.month, day).expect("days_in_month matches CivilDay::new")
    }

    pub fn overlaps(self, range: DayRange) -> bool {
        self.first() <= range.to && self.last() >= range.from
    }
}

pub fn parse_day(text: &str) -> Result<CivilDay, super::Error> {
    let mut parts = text.split('-');
    let year = parts
        .next()
        .ok_or_else(|| super::Error::Usage(format!("bad date {text}")))?;
    let month = parts
        .next()
        .ok_or_else(|| super::Error::Usage(format!("bad date {text}")))?;
    let day = parts
        .next()
        .ok_or_else(|| super::Error::Usage(format!("bad date {text}")))?;
    if parts.next().is_some() || year.len() != 4 || month.len() != 2 || day.len() != 2 {
        return Err(super::Error::Usage(format!("bad date {text}")));
    }
    let year: i32 = year
        .parse()
        .map_err(|_| super::Error::Usage(format!("bad date {text}")))?;
    let month: u8 = month
        .parse()
        .map_err(|_| super::Error::Usage(format!("bad date {text}")))?;
    let day: u8 = day
        .parse()
        .map_err(|_| super::Error::Usage(format!("bad date {text}")))?;
    CivilDay::new(year, month, day).ok_or_else(|| super::Error::Usage(format!("bad date {text}")))
}

pub fn parse_utc_datetime(text: &str) -> Result<UtcMicros, super::Error> {
    let (date, time) = text.split_once(' ').ok_or_else(|| {
        super::Error::check(
            "datetime",
            format!("expected YYYY-MM-DD HH:MM:SS, got {text}"),
        )
    })?;
    if time.len() != 8 || date.len() != 10 {
        return Err(super::Error::check(
            "datetime",
            format!("expected YYYY-MM-DD HH:MM:SS, got {text}"),
        ));
    }
    let day = parse_day(date)?;
    let hour: i64 = parse_hms(&time[0..2], 23, text)?;
    let minute: i64 = parse_hms(&time[3..5], 59, text)?;
    let second: i64 = parse_hms(&time[6..8], 59, text)?;
    if time.as_bytes().get(2) != Some(&b':') || time.as_bytes().get(5) != Some(&b':') {
        return Err(super::Error::check("datetime", format!("bad time {text}")));
    }
    let micros = hour * 3_600_000_000 + minute * 60_000_000 + second * 1_000_000;
    day.start_us()
        .checked_add_micros(micros)
        .ok_or_else(|| super::Error::check("datetime", "timestamp overflow"))
}

fn parse_hms(text: &str, max: i64, full: &str) -> Result<i64, super::Error> {
    if text.len() != 2 || !text.bytes().all(|b| b.is_ascii_digit()) {
        return Err(super::Error::check("datetime", format!("bad time {full}")));
    }
    let value: i64 = text
        .parse()
        .map_err(|_| super::Error::check("datetime", format!("bad time {full}")))?;
    if value > max {
        return Err(super::Error::check("datetime", format!("bad time {full}")));
    }
    Ok(value)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn day(y: i32, m: u8, d: u8) -> CivilDay {
        CivilDay::new(y, m, d).expect("fixture date")
    }

    #[test]
    fn known_epoch_days() {
        assert_eq!(day(1970, 1, 1).epoch_days(), 0);
        assert_eq!(day(1970, 1, 1).start_us().micros(), 0);
        assert_eq!(day(2020, 1, 1).start_us().micros(), 1_577_836_800_000_000);
        assert_eq!(day(2025, 1, 1).start_us().micros(), 1_735_689_600_000_000);
        assert_eq!(day(2026, 9, 1).start_us().micros(), 1_788_220_800_000_000);
        assert_eq!(day(2026, 10, 20).start_us().micros(), 1_792_454_400_000_000);
    }

    #[test]
    fn round_trip_known_days() {
        for (y, m, d) in [
            (1970, 1, 1),
            (2020, 2, 29),
            (2021, 2, 28),
            (2024, 2, 29),
            (2025, 1, 1),
            (2026, 9, 30),
            (2099, 12, 31),
        ] {
            let civil = day(y, m, d);
            assert_eq!(day_of(civil.start_us()).unwrap(), civil);
        }
    }

    #[test]
    fn february_29_on_a_common_year_is_rejected() {
        assert!(CivilDay::new(2026, 2, 29).is_none());
        assert!(CivilDay::new(2024, 2, 29).is_some());
    }

    #[test]
    fn datetime_is_utc_and_rejects_a_bad_clock() {
        let ts = parse_utc_datetime("2026-09-01 00:00:00").unwrap();
        assert_eq!(ts.micros(), day(2026, 9, 1).start_us().micros());
        assert!(parse_utc_datetime("2026-09-01 24:00:00").is_err());
        assert!(parse_utc_datetime("2026-09-01T00:00:00Z").is_err());
    }
}

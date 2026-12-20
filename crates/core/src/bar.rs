//! Resampled UTC bars. The tape reader and resampler are the producers.
//!
//! `available_ts` is not a field. It lives on the enclosing observation and is
//! the last 1-minute bar's availability, which equals `close_time + 1 ms`.

use crate::fixed::{Notional, Price, Qty};
use crate::time::{Interval, UtcMicros, MICROS_PER_MILLIS};
use std::fmt;

/// Width of one resampled bar. Opens are aligned to the UTC epoch.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum BarInterval {
    M1,
    M5,
    M15,
    H1,
    H4,
    D1,
}

impl BarInterval {
    pub const fn micros(self) -> i64 {
        match self {
            Self::M1 => 60_000_000,
            Self::M5 => 300_000_000,
            Self::M15 => 900_000_000,
            Self::H1 => 3_600_000_000,
            Self::H4 => 14_400_000_000,
            Self::D1 => 86_400_000_000,
        }
    }

    pub const fn as_interval(self) -> Interval {
        match self {
            Self::M1 => Interval::ONE_MINUTE,
            Self::M5 => Interval::FIVE_MINUTES,
            Self::M15 => Interval::FIFTEEN_MINUTES,
            Self::H1 => Interval::ONE_HOUR,
            Self::H4 => Interval::FOUR_HOURS,
            Self::D1 => Interval::ONE_DAY,
        }
    }

    pub const fn from_interval(interval: Interval) -> Option<Self> {
        match interval.micros() {
            60_000_000 => Some(Self::M1),
            300_000_000 => Some(Self::M5),
            900_000_000 => Some(Self::M15),
            3_600_000_000 => Some(Self::H1),
            14_400_000_000 => Some(Self::H4),
            86_400_000_000 => Some(Self::D1),
            _ => None,
        }
    }
}

impl fmt::Display for BarInterval {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::M1 => write!(f, "1m"),
            Self::M5 => write!(f, "5m"),
            Self::M15 => write!(f, "15m"),
            Self::H1 => write!(f, "1h"),
            Self::H4 => write!(f, "4h"),
            Self::D1 => write!(f, "1d"),
        }
    }
}

/// Optional volume/trade-flow fields attached to a [`ResampledBar`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct BarFlow {
    pub volume: Qty,
    pub count: u64,
    pub quote_volume: Option<Notional>,
    pub taker_buy_quote_volume: Option<Notional>,
}

impl Default for BarFlow {
    fn default() -> Self {
        Self {
            volume: Qty::ZERO,
            count: 0,
            quote_volume: None,
            taker_buy_quote_volume: None,
        }
    }
}

/// Alias for [`ResampledBar`] representing a closed market OHLCV + flow bar.
pub type MarketBar = ResampledBar;

/// One closed OHLCV bar with optional quote-flow breakdown.
///
/// Fields stay private so a value only exists when the grid, price order,
/// close time, and quote-volume bounds have been checked.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct ResampledBar {
    open_time: UtcMicros,
    interval: BarInterval,
    open: Price,
    high: Price,
    low: Price,
    close: Price,
    volume: Qty,
    count: u64,
    quote_volume: Option<Notional>,
    taker_buy_quote_volume: Option<Notional>,
}

impl ResampledBar {
    pub fn new(
        open_time: UtcMicros,
        interval: BarInterval,
        open: Price,
        high: Price,
        low: Price,
        close: Price,
    ) -> Result<Self, BarError> {
        Self::new_with_flow(
            open_time,
            interval,
            open,
            high,
            low,
            close,
            BarFlow::default(),
        )
    }

    pub fn new_with_flow(
        open_time: UtcMicros,
        interval: BarInterval,
        open: Price,
        high: Price,
        low: Price,
        close: Price,
        flow: BarFlow,
    ) -> Result<Self, BarError> {
        if open_time.micros() % interval.micros() != 0 {
            return Err(BarError::Misaligned);
        }
        if low.ticks() > open.ticks().min(close.ticks())
            || high.ticks() < open.ticks().max(close.ticks())
        {
            return Err(BarError::OhlcOrder);
        }
        if close_of(open_time, interval).is_none() {
            return Err(BarError::Overflow);
        }
        validate_flow(flow.quote_volume, flow.taker_buy_quote_volume)?;
        Ok(Self {
            open_time,
            interval,
            open,
            high,
            low,
            close,
            volume: flow.volume,
            count: flow.count,
            quote_volume: flow.quote_volume,
            taker_buy_quote_volume: flow.taker_buy_quote_volume,
        })
    }

    pub fn with_flow(
        self,
        volume: Qty,
        count: u64,
        quote_volume: Option<Notional>,
        taker_buy_quote_volume: Option<Notional>,
    ) -> Result<Self, BarError> {
        validate_flow(quote_volume, taker_buy_quote_volume)?;
        Ok(Self {
            volume,
            count,
            quote_volume,
            taker_buy_quote_volume,
            ..self
        })
    }

    pub const fn open_time(self) -> UtcMicros {
        self.open_time
    }

    pub const fn interval(self) -> BarInterval {
        self.interval
    }

    /// `open + interval − 1 ms`. The constructor rejects a sum that does not fit.
    pub fn close_time(self) -> UtcMicros {
        match close_of(self.open_time, self.interval) {
            Some(close) => close,
            None => unreachable!("close_time checked in ResampledBar::new_with_flow"),
        }
    }

    pub const fn open(self) -> Price {
        self.open
    }

    pub const fn high(self) -> Price {
        self.high
    }

    pub const fn low(self) -> Price {
        self.low
    }

    pub const fn close(self) -> Price {
        self.close
    }

    pub const fn volume(self) -> Qty {
        self.volume
    }

    pub const fn count(self) -> u64 {
        self.count
    }

    pub const fn quote_volume(self) -> Option<Notional> {
        self.quote_volume
    }

    pub const fn taker_buy_quote_volume(self) -> Option<Notional> {
        self.taker_buy_quote_volume
    }
}

fn validate_flow(
    quote_volume: Option<Notional>,
    taker_buy_quote_volume: Option<Notional>,
) -> Result<(), BarError> {
    match (quote_volume, taker_buy_quote_volume) {
        (None, Some(_)) => Err(BarError::TakerVolumeWithoutQuoteVolume),
        (Some(total), Some(taker_buy)) if taker_buy > total => {
            Err(BarError::TakerVolumeExceedsTotal)
        }
        _ => Ok(()),
    }
}

fn close_of(open_time: UtcMicros, interval: BarInterval) -> Option<UtcMicros> {
    open_time
        .checked_add_micros(interval.micros())?
        .checked_add_micros(-MICROS_PER_MILLIS)
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum BarError {
    Misaligned,
    OhlcOrder,
    Overflow,
    TakerVolumeExceedsTotal,
    TakerVolumeWithoutQuoteVolume,
}

impl fmt::Display for BarError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Misaligned => write!(f, "bar open is not aligned to the interval"),
            Self::OhlcOrder => write!(f, "bar OHLC order is invalid"),
            Self::Overflow => write!(f, "bar close time overflowed"),
            Self::TakerVolumeExceedsTotal => {
                write!(f, "taker buy quote volume exceeds total quote volume")
            }
            Self::TakerVolumeWithoutQuoteVolume => {
                write!(f, "taker buy quote volume requires total quote volume")
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::fixed::Price;
    use proptest::prelude::*;

    fn px(ticks: i64) -> Price {
        Price::from_ticks(ticks).unwrap()
    }

    fn flat(open: i64, interval: BarInterval, ticks: i64) -> Result<ResampledBar, BarError> {
        let price = px(ticks);
        ResampledBar::new(
            UtcMicros::from_micros(open),
            interval,
            price,
            price,
            price,
            price,
        )
    }

    #[test]
    fn one_hour_close_is_one_millisecond_before_the_next_open() {
        let bar = flat(0, BarInterval::H1, 1).unwrap();
        assert_eq!(bar.close_time().micros(), 3_600_000_000 - 1_000);
        assert_eq!(bar.interval(), BarInterval::H1);
        assert_eq!(bar.volume(), Qty::ZERO);
        assert_eq!(bar.count(), 0);
        assert_eq!(bar.quote_volume(), None);
        assert_eq!(bar.taker_buy_quote_volume(), None);
    }

    #[test]
    fn all_bar_intervals_roundtrip_micros_and_display() {
        let cases = [
            (BarInterval::M1, 60_000_000_i64, "1m"),
            (BarInterval::M5, 300_000_000, "5m"),
            (BarInterval::M15, 900_000_000, "15m"),
            (BarInterval::H1, 3_600_000_000, "1h"),
            (BarInterval::H4, 14_400_000_000, "4h"),
            (BarInterval::D1, 86_400_000_000, "1d"),
        ];
        for (interval, expected_us, label) in cases {
            assert_eq!(interval.micros(), expected_us);
            assert_eq!(
                BarInterval::from_interval(interval.as_interval()),
                Some(interval)
            );
            assert_eq!(interval.to_string(), label);
            let bar = flat(expected_us, interval, 100).unwrap();
            assert_eq!(bar.close_time().micros(), 2 * expected_us - 1_000);
        }
    }

    #[test]
    fn flow_bounds_reject_invalid_taker_quote_volume() {
        let open = UtcMicros::from_micros(0);
        let qv = Notional::from_ticks(1_000).unwrap();
        let over = Notional::from_ticks(1_001).unwrap();
        let half = Notional::from_ticks(500).unwrap();

        assert_eq!(
            ResampledBar::new_with_flow(
                open,
                BarInterval::M5,
                px(10),
                px(12),
                px(9),
                px(11),
                BarFlow {
                    volume: Qty::from_ticks(20).unwrap(),
                    count: 7,
                    quote_volume: Some(qv),
                    taker_buy_quote_volume: Some(over),
                },
            ),
            Err(BarError::TakerVolumeExceedsTotal)
        );
        assert_eq!(
            ResampledBar::new_with_flow(
                open,
                BarInterval::M5,
                px(10),
                px(12),
                px(9),
                px(11),
                BarFlow {
                    volume: Qty::from_ticks(20).unwrap(),
                    count: 7,
                    quote_volume: None,
                    taker_buy_quote_volume: Some(half),
                },
            ),
            Err(BarError::TakerVolumeWithoutQuoteVolume)
        );

        let bar = ResampledBar::new_with_flow(
            open,
            BarInterval::M5,
            px(10),
            px(12),
            px(9),
            px(11),
            BarFlow {
                volume: Qty::from_ticks(20).unwrap(),
                count: 7,
                quote_volume: Some(qv),
                taker_buy_quote_volume: Some(half),
            },
        )
        .unwrap();
        assert_eq!(bar.volume().ticks(), 20);
        assert_eq!(bar.count(), 7);
        assert_eq!(bar.quote_volume(), Some(qv));
        assert_eq!(bar.taker_buy_quote_volume(), Some(half));
    }

    #[test]
    fn four_hour_opens_fall_on_the_utc_epoch_grid() {
        for hour in [0_i64, 4, 8, 12, 16, 20] {
            let open = hour * 3_600_000_000;
            assert!(flat(open, BarInterval::H4, 10).is_ok(), "hour {hour}");
        }
        for hour in [1_i64, 2, 3, 5, 6, 7, 21, 23] {
            let open = hour * 3_600_000_000;
            assert_eq!(
                flat(open, BarInterval::H4, 10),
                Err(BarError::Misaligned),
                "hour {hour}"
            );
        }
    }

    #[test]
    fn misaligned_open_is_rejected_before_ohlc() {
        let err = ResampledBar::new(
            UtcMicros::from_micros(1),
            BarInterval::H1,
            px(5),
            px(1),
            px(9),
            px(5),
        );
        assert_eq!(err, Err(BarError::Misaligned));
    }

    #[test]
    fn ohlc_must_bracket_open_and_close() {
        let open = UtcMicros::from_micros(0);
        assert_eq!(
            ResampledBar::new(open, BarInterval::H1, px(10), px(10), px(11), px(10)),
            Err(BarError::OhlcOrder)
        );
        assert_eq!(
            ResampledBar::new(open, BarInterval::H1, px(10), px(12), px(10), px(13)),
            Err(BarError::OhlcOrder)
        );
        let bar = ResampledBar::new(open, BarInterval::H1, px(10), px(14), px(8), px(12)).unwrap();
        assert_eq!(bar.low().ticks(), 8);
        assert_eq!(bar.high().ticks(), 14);
    }

    #[test]
    fn close_time_overflow_is_rejected() {
        let width = BarInterval::H1.micros();
        let remainder = i64::MAX % width;
        let open = i64::MAX - remainder;
        assert_eq!(open % width, 0);
        assert_eq!(flat(open, BarInterval::H1, 1), Err(BarError::Overflow));
    }

    fn non_negative_low_ticks(open_px: i64, close_px: i64, low_cut: i64) -> i64 {
        open_px.min(close_px).saturating_sub(low_cut).max(0)
    }

    #[test]
    fn proptest_low_ticks_helper_clamps_below_zero() {
        let low_ticks = non_negative_low_ticks(0, 5, 100);
        assert_eq!(low_ticks, 0);
        let bar = ResampledBar::new(
            UtcMicros::from_micros(0),
            BarInterval::M1,
            px(0),
            px(10),
            px(low_ticks),
            px(5),
        )
        .unwrap();
        assert_eq!(bar.low().ticks(), 0);
    }

    // These generators sample the constructor. They are not a proof.
    proptest! {
        #![proptest_config(ProptestConfig::with_cases(64))]

        #[test]
        fn aligned_bars_roundtrip_ohlc_and_close(
            steps in 0i64..20_000,
            open_px in 0i64..1_000_000_000,
            close_px in 0i64..1_000_000_000,
            high_extra in 0i64..10_000,
            low_cut in 0i64..10_000,
            kind in 0u8..6,
        ) {
            let interval = match kind {
                0 => BarInterval::M1,
                1 => BarInterval::M5,
                2 => BarInterval::M15,
                3 => BarInterval::H1,
                4 => BarInterval::H4,
                _ => BarInterval::D1,
            };
            let open_us = steps * interval.micros();
            let low_ticks = non_negative_low_ticks(open_px, close_px, low_cut);
            let high_ticks = open_px.max(close_px).saturating_add(high_extra);
            let bar = ResampledBar::new(
                UtcMicros::from_micros(open_us),
                interval,
                px(open_px),
                px(high_ticks),
                px(low_ticks),
                px(close_px),
            )
            .unwrap();
            prop_assert_eq!(bar.open_time().micros(), open_us);
            prop_assert_eq!(bar.close_time().micros(), open_us + interval.micros() - 1_000);
            prop_assert!(bar.low().ticks() <= bar.open().ticks().min(bar.close().ticks()));
            prop_assert!(bar.high().ticks() >= bar.open().ticks().max(bar.close().ticks()));
        }

        #[test]
        fn unaligned_opens_are_misaligned(open in 1i64..5_000_000_000_000i64, kind in 0u8..6) {
            let interval = match kind {
                0 => BarInterval::M1,
                1 => BarInterval::M5,
                2 => BarInterval::M15,
                3 => BarInterval::H1,
                4 => BarInterval::H4,
                _ => BarInterval::D1,
            };
            prop_assume!(open % interval.micros() != 0);
            prop_assert_eq!(flat(open, interval, 1), Err(BarError::Misaligned));
        }
    }
}

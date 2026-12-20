use parangsae_core::{Price, Qty, Ratio, Symbol, Timestamps, UtcDate};

use crate::PitError;

/// Inclusive `[ipo_date, delist_date]` tradable lifetime window for an asset.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct AssetLifetime {
    pub ipo_date: UtcDate,
    pub delist_date: Option<UtcDate>,
}

impl AssetLifetime {
    pub fn is_tradable_on(self, date: UtcDate) -> bool {
        if date < self.ipo_date {
            return false;
        }
        match self.delist_date {
            Some(delist) => date <= delist,
            None => true,
        }
    }
}

/// Market OHLCV bar record validated by [`validate_bar_series`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct OhlcBarRecord {
    pub date: UtcDate,
    pub timestamps: Timestamps,
    pub open: Price,
    pub high: Price,
    pub low: Price,
    pub close: Price,
    pub volume: Qty,
}

/// Rejects extreme earnings/EBIT yields that typically signal split or CIK bugs.
pub fn check_yield_sanity(
    symbol: &Symbol,
    yield_ratio: Ratio,
    max_abs_yield: Ratio,
) -> Result<(), PitError> {
    let max_abs = i128::from(max_abs_yield.ticks()).checked_abs().unwrap_or(0);
    let val = i128::from(yield_ratio.ticks());
    let abs_val = val.checked_abs().ok_or(PitError::ArithmeticOverflow)?;
    if abs_val > max_abs {
        return Err(PitError::YieldOutOfBounds {
            symbol: symbol.as_str().to_owned(),
            yield_ticks: yield_ratio.ticks(),
            max_abs_ticks: max_abs_yield.ticks(),
        });
    }
    Ok(())
}

/// Validates strict monotonic timestamps, OHLC consistency, positive prices,
/// non-negative volume, and optional asset IPO/delist lifetime bounds.
pub fn validate_bar_series(
    bars: &[OhlcBarRecord],
    lifetime: Option<AssetLifetime>,
) -> Result<(), PitError> {
    let mut prev_event_ts = None;
    let mut prev_avail_ts = None;
    for bar in bars {
        if let Some(life) = lifetime {
            if !life.is_tradable_on(bar.date) {
                return Err(PitError::OutsideAssetLifetime);
            }
        }
        let open = bar.open.ticks();
        let high = bar.high.ticks();
        let low = bar.low.ticks();
        let close = bar.close.ticks();
        if open <= 0 || high <= 0 || low <= 0 || close <= 0 {
            return Err(PitError::NonPositivePrice);
        }
        if low > open || low > close || high < open || high < close || low > high {
            return Err(PitError::InvalidOhlc);
        }
        if bar.volume.ticks() < 0 {
            return Err(PitError::NegativeVolume);
        }
        let event_ts = bar.timestamps.event_ts.micros();
        let avail_ts = bar.timestamps.available_ts.micros();
        if let Some(prev) = prev_event_ts {
            if event_ts <= prev {
                return Err(PitError::NonMonotonicTimestamp);
            }
        }
        if let Some(prev) = prev_avail_ts {
            if avail_ts <= prev {
                return Err(PitError::NonMonotonicTimestamp);
            }
        }
        prev_event_ts = Some(event_ts);
        prev_avail_ts = Some(avail_ts);
    }
    Ok(())
}

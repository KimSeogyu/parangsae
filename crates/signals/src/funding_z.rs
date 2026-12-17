//! Funding z-score on expected 8-hour slots.
//!
//! The window is anchored at the newest visible row. A missing slot is flat
//! and is never filled from an older row. `interval_hours` other than 8 is an
//! error. The sign is contrarian and fixed: `clamp(-z / z_scale)`.

use libm::sqrt;
use parangsae_core::{
    BarInterval, DecisionTime, FundingCadence, Observation, Ratio, ResampledBar, UtcMicros,
};
use std::cmp::Ordering;
use std::num::NonZeroUsize;

use crate::bars::{trigger, BarTiming};
use crate::funding::FundingRow;
use crate::output::{FlatReason, ParamError, SignalError, SignalOutput, WindowError};
use crate::target::Target;
use crate::tsmom::scale_ok;
use crate::window::{nonzero, CausalWindow};

/// 8h + 60s. Fixed. This is the staleness bound, not the visibility lag.
pub const PROD_MAX_AGE_US: i64 = 8 * 3_600_000_000 + 60 * 1_000_000;

const SLOT_US: i64 = 8 * 3_600_000_000;
const REQUIRED_INTERVAL_HOURS: u8 = 8;

/// Contrarian funding z-score. `M` is the number of expected 8h slots.
#[derive(Clone, Debug)]
pub struct FundingZ<const M: u16> {
    interval: BarInterval,
    z_scale: f64,
    max_age_us: i64,
}

impl<const M: u16> FundingZ<M> {
    pub const ID: &'static str = "funding_z";
    pub const BAR_CAP: NonZeroUsize = nonzero(1);
    pub const FUNDING_CAP: NonZeroUsize = nonzero(M as usize);

    pub fn new(interval: BarInterval, z_scale: f64, max_age_us: i64) -> Result<Self, ParamError> {
        if M < 2 {
            return Err(ParamError::Lookback);
        }
        if !scale_ok(z_scale) {
            return Err(ParamError::Scale);
        }
        if max_age_us <= 0 {
            return Err(ParamError::MaxAge);
        }
        Ok(Self {
            interval,
            z_scale,
            max_age_us,
        })
    }

    pub const fn m(&self) -> u16 {
        M
    }

    pub const fn interval(&self) -> BarInterval {
        self.interval
    }

    pub const fn z_scale(&self) -> f64 {
        self.z_scale
    }

    pub const fn max_age_us(&self) -> i64 {
        self.max_age_us
    }

    /// Both windows must share a decision time. A later funding window is
    /// [`SignalError::DecisionMismatch`] and is not read. [`drive_funding_z`]
    /// builds both windows at one decision.
    pub fn evaluate(
        &self,
        bars: &CausalWindow<'_, ResampledBar>,
        funding: &CausalWindow<'_, FundingRow>,
    ) -> Result<Option<SignalOutput>, SignalError> {
        if bars.decision() != funding.decision() {
            return Err(SignalError::DecisionMismatch);
        }
        let timing = trigger(bars, self.interval)?;
        self.decide(&timing, funding)
    }

    fn decide(
        &self,
        timing: &BarTiming,
        funding: &CausalWindow<'_, FundingRow>,
    ) -> Result<Option<SignalOutput>, SignalError> {
        // 1. Errors, in order: off-grid, not strictly increasing, interval != 8.
        for view in funding.iter() {
            let row = view.value();
            if row.funding_time().micros() % SLOT_US != 0 {
                return Err(SignalError::FundingOffGrid {
                    funding_time: row.funding_time(),
                });
            }
        }
        let mut previous: Option<UtcMicros> = None;
        for view in funding.iter() {
            let funding_time = view.value().funding_time();
            if let Some(prev) = previous {
                if funding_time == prev {
                    return Err(SignalError::DuplicateFunding);
                }
                if funding_time < prev {
                    return Err(SignalError::Window(WindowError::Unordered));
                }
            }
            previous = Some(funding_time);
        }
        for view in funding.iter() {
            let row = view.value();
            if row.interval_hours() != REQUIRED_INTERVAL_HOURS {
                return Err(SignalError::FundingIntervalChange {
                    funding_time: row.funding_time(),
                    interval_hours: row.interval_hours(),
                });
            }
        }

        // 2. Warmup.
        if funding.len() < usize::from(M) {
            return Ok(None);
        }

        let newest_view = funding.last().ok_or(SignalError::NoTriggeringBar)?;
        let newest = newest_view.value();
        // 3. Stale head. Checked before slot presence so a missing head is stale.
        let age = timing
            .decision
            .micros()
            .micros()
            .checked_sub(newest_view.available_ts().micros().micros())
            .ok_or(SignalError::Overflow)?;
        if age > self.max_age_us {
            return Ok(Some(SignalOutput::flat(
                timing.decision,
                timing.close_time,
                timing.interval,
                FlatReason::FundingStale,
            )));
        }

        // 4. Expected slots ending at the newest visible row. Never bridged.
        let origin = newest.funding_time();
        let mut rates = Vec::with_capacity(usize::from(M));
        for index in 0..M {
            let back_slots = i64::from(M - 1 - index);
            let back = back_slots
                .checked_mul(SLOT_US)
                .ok_or(SignalError::Overflow)?;
            let slot = origin
                .checked_add_micros(-back)
                .ok_or(SignalError::Overflow)?;
            match rate_at(funding, slot) {
                Some(rate) => rates.push(rate),
                None => {
                    return Ok(Some(SignalOutput::flat(
                        timing.decision,
                        timing.close_time,
                        timing.interval,
                        FlatReason::FundingSlotMissing,
                    )))
                }
            }
        }

        // 5. Constant windows stay a computed zero, before any f64 math.
        let first = rates[0].ticks();
        if rates.iter().all(|rate| rate.ticks() == first) {
            return Ok(Some(self.target(timing, Target::FLAT)));
        }
        let values: Vec<f64> = rates.iter().map(|rate| rate.ticks() as f64).collect();
        let width = f64::from(M);
        let mut sum = 0.0;
        for value in &values {
            sum += value;
        }
        let mean = sum / width;
        let mut squares = 0.0;
        for value in &values {
            let deviation = value - mean;
            squares += deviation * deviation;
        }
        let sigma = sqrt(squares / width);
        if !mean.is_finite() || !sigma.is_finite() {
            return Err(SignalError::InvalidFeature);
        }
        if sigma.partial_cmp(&0.0) == Some(Ordering::Equal) {
            return Ok(Some(self.target(timing, Target::FLAT)));
        }
        let last = values[values.len() - 1];
        let z = (last - mean) / sigma;
        let scaled = -z / self.z_scale;
        if !scaled.is_finite() {
            return Err(SignalError::InvalidFeature);
        }
        let target = Target::from_f64(scaled).map_err(SignalError::Target)?;
        Ok(Some(self.target(timing, target)))
    }

    fn target(&self, timing: &BarTiming, target: Target) -> SignalOutput {
        SignalOutput::computed(timing.decision, timing.close_time, timing.interval, target)
    }
}

fn rate_at(funding: &CausalWindow<'_, FundingRow>, slot: UtcMicros) -> Option<Ratio> {
    funding.iter().find_map(|view| {
        let row = view.value();
        if row.funding_time() == slot {
            Some(row.rate())
        } else {
            None
        }
    })
}

/// Bars and funding are both gated at `decision`.
pub fn drive_funding_z<const M: u16>(
    signal: &FundingZ<M>,
    bars: &[Observation<ResampledBar>],
    funding: &[Observation<FundingRow>],
    decision: DecisionTime,
) -> Result<Option<SignalOutput>, SignalError> {
    let bar_views = bars.iter().filter_map(|row| row.causal_at(decision));
    let fund_views = funding.iter().filter_map(|row| row.causal_at(decision));
    let bar_window = CausalWindow::from_views(decision, FundingZ::<M>::BAR_CAP, bar_views)?;
    let fund_window = CausalWindow::from_views(decision, FundingZ::<M>::FUNDING_CAP, fund_views)?;
    signal.evaluate(&bar_window, &fund_window)
}

/// 24h mask horizon around a 1h `SpecialDividend` funding row.
pub const SPECIAL_DIVIDEND_MASK_US: i64 = 24 * 3_600_000_000;

const HOUR_US: i64 = 3_600_000_000;
/// Lower bound of the tight jitter window around Binance's +1s `SpecialDividend` offset.
const SPECIAL_DIVIDEND_OFFSET_MIN_US: i64 = 500_000;
/// Upper bound of the tight jitter window around Binance's +1s `SpecialDividend` offset.
const SPECIAL_DIVIDEND_OFFSET_MAX_US: i64 = 2_500_000;

const fn is_special_dividend_funding_row(row: &FundingRow) -> bool {
    if matches!(row.cadence(), Some(FundingCadence::Hours1SpecialDividend)) {
        return true;
    }
    let offset_us = row.funding_time().micros().rem_euclid(HOUR_US);
    offset_us >= SPECIAL_DIVIDEND_OFFSET_MIN_US
        && offset_us <= SPECIAL_DIVIDEND_OFFSET_MAX_US
        && row.rate().ticks() < 0
}

/// Cadence-aware active-only contrarian funding z-score for Binance TradFi perpetuals.
///
/// Unlike legacy 8h-only [`FundingZ`]:
/// - accepts both [`FundingCadence::Hours4`] (commodities) and [`FundingCadence::Hours8`] (equities)
/// - masks [`FundingCadence::Hours1SpecialDividend`] corporate-action rows within 24h
/// - excludes `0.00%` funding plateaus so z-scores are computed strictly over active settlements
/// - scales staleness to `cadence.micros() + 60s`
#[derive(Clone, Debug)]
pub struct TradFiFundingZ<const M: u16> {
    interval: BarInterval,
    cadence: FundingCadence,
    min_active: u16,
    z_scale: f64,
    max_age_us: i64,
}

impl<const M: u16> TradFiFundingZ<M> {
    pub const BAR_CAP: NonZeroUsize = nonzero(1);
    pub const FUNDING_CAP: NonZeroUsize = nonzero((M as usize) * 4);

    pub fn new(
        interval: BarInterval,
        cadence: FundingCadence,
        min_active: u16,
        z_scale: f64,
    ) -> Result<Self, ParamError> {
        if M < 2 || min_active < 2 || min_active > M {
            return Err(ParamError::Lookback);
        }
        if matches!(cadence, FundingCadence::Hours1SpecialDividend) {
            return Err(ParamError::MaxAge);
        }
        if !scale_ok(z_scale) {
            return Err(ParamError::Scale);
        }
        let max_age_us = cadence.micros() + 60_000_000;
        Ok(Self {
            interval,
            cadence,
            min_active,
            z_scale,
            max_age_us,
        })
    }

    pub const fn cadence(&self) -> FundingCadence {
        self.cadence
    }

    pub const fn max_age_us(&self) -> i64 {
        self.max_age_us
    }

    pub fn evaluate(
        &self,
        bars: &CausalWindow<'_, ResampledBar>,
        funding: &CausalWindow<'_, FundingRow>,
    ) -> Result<Option<SignalOutput>, SignalError> {
        if bars.decision() != funding.decision() {
            return Err(SignalError::DecisionMismatch);
        }
        let timing = trigger(bars, self.interval)?;
        let decision_us = timing.decision.micros().micros();

        let mut previous: Option<UtcMicros> = None;
        let mut active_ann = Vec::with_capacity(usize::from(M));
        let mut newest_regular_avail_us: Option<i64> = None;
        let mut special_div_masked = false;

        for view in funding.iter() {
            let row = view.value();
            let ft = row.funding_time();
            if let Some(prev) = previous {
                if ft == prev {
                    return Err(SignalError::DuplicateFunding);
                }
                if ft < prev {
                    return Err(SignalError::Window(WindowError::Unordered));
                }
            }
            previous = Some(ft);

            let Some(row_cadence) = row.cadence() else {
                return Err(SignalError::FundingIntervalChange {
                    funding_time: ft,
                    interval_hours: row.interval_hours(),
                });
            };
            if is_special_dividend_funding_row(row) {
                let delta = decision_us
                    .checked_sub(ft.micros())
                    .ok_or(SignalError::Overflow)?;
                if (0..=SPECIAL_DIVIDEND_MASK_US).contains(&delta) {
                    special_div_masked = true;
                }
                continue;
            }
            newest_regular_avail_us = Some(view.available_ts().micros().micros());
            if row.rate().ticks() != 0 {
                let ann = (row.rate().ticks() as f64 / 100_000_000.0)
                    * f64::from(row_cadence.periods_per_day())
                    * 365.0;
                if !ann.is_finite() {
                    return Err(SignalError::InvalidFeature);
                }
                active_ann.push(ann);
            }
        }

        if special_div_masked {
            return Ok(None);
        }

        let Some(avail_us) = newest_regular_avail_us else {
            return Ok(None);
        };
        let age = decision_us
            .checked_sub(avail_us)
            .ok_or(SignalError::Overflow)?;
        if age > self.max_age_us {
            return Ok(Some(SignalOutput::flat(
                timing.decision,
                timing.close_time,
                timing.interval,
                FlatReason::FundingStale,
            )));
        }

        if active_ann.len() < usize::from(self.min_active) {
            return Ok(None);
        }
        let start = active_ann.len().saturating_sub(usize::from(M));
        let slice = &active_ann[start..];
        let count_f = f64::from(u16::try_from(slice.len()).map_err(|_| SignalError::Overflow)?);
        let mut sum = 0.0;
        for &v in slice {
            sum += v;
        }
        let mean = sum / count_f;
        let mut sq = 0.0;
        for &v in slice {
            let d = v - mean;
            sq += d * d;
        }
        let sigma = sqrt(sq / count_f);
        if !mean.is_finite() || !sigma.is_finite() {
            return Err(SignalError::InvalidFeature);
        }
        if sigma.partial_cmp(&0.0) == Some(Ordering::Equal) {
            return Ok(Some(SignalOutput::computed(
                timing.decision,
                timing.close_time,
                timing.interval,
                Target::FLAT,
            )));
        }
        let last = slice[slice.len() - 1];
        let scaled = -((last - mean) / sigma) / self.z_scale;
        if !scaled.is_finite() {
            return Err(SignalError::InvalidFeature);
        }
        let target = Target::from_f64(scaled).map_err(SignalError::Target)?;
        Ok(Some(SignalOutput::computed(
            timing.decision,
            timing.close_time,
            timing.interval,
            target,
        )))
    }
}

/// Cadence-aware driver gating bars and funding at one `decision`.
pub fn drive_tradfi_funding_z<const M: u16>(
    signal: &TradFiFundingZ<M>,
    bars: &[Observation<ResampledBar>],
    funding: &[Observation<FundingRow>],
    decision: DecisionTime,
) -> Result<Option<SignalOutput>, SignalError> {
    let bar_views = bars.iter().filter_map(|row| row.causal_at(decision));
    let fund_views = funding.iter().filter_map(|row| row.causal_at(decision));
    let bar_window = CausalWindow::from_views(decision, TradFiFundingZ::<M>::BAR_CAP, bar_views)?;
    let fund_window =
        CausalWindow::from_views(decision, TradFiFundingZ::<M>::FUNDING_CAP, fund_views)?;
    signal.evaluate(&bar_window, &fund_window)
}

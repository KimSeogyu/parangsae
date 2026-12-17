//! Hysteresis entry and exit for the PM carry basket, and per-leg sizing.
//!
//! Every function here is pure. A funding row counts only when its
//! `available` is at or before the decision. Windows are measured in time,
//! not rows, so a symbol that moves from 8-hour to 4-hour funding keeps
//! every observed settlement.

use parangsae_core::pm_universe::{quantize_hedge_qty, PmSymbolRule, PmUniverseError};
use parangsae_core::{Price, Qty, Ratio, UtcMicros, SCALE};
use parangsae_sim::Cash;

use super::math::BPS;
use super::PmSimError;
use crate::FundingStamp;

pub(crate) const HOUR_US: i64 = 3_600_000_000;
pub(crate) const HOURS_PER_YEAR: i128 = 365 * 24;
pub(crate) const LOW_FUNDING_WINDOW_US: i64 = 30 * 24 * HOUR_US;
/// Prereg section 8 G4 threshold: 5% APR at `10^8` scale (`0.05 * 10^8`).
pub(crate) const LOW_FUNDING_THRESHOLD_APR_TICKS: i128 = 5_000_000;

/// One grid point of the PM1 rule plus its fixed pins.
///
/// `c_rt` is the headline round-trip cost per unit notional as a `10^8`
/// ratio: 22.6 bps is `226_000` ticks.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmCarryStrategyConfig {
    /// `10_000` is 1.0x of `c_rt`.
    pub entry_cost_multiple_bps: u32,
    pub trailing_funding_window_hours: u32,
    /// Consecutive nonpositive visible settlements that trigger an exit.
    pub negative_exit_persistence: u32,
    pub min_hold_hours: u32,
    pub max_symbol_weight_bps: u32,
    pub min_usdt_buffer_bps: u32,
    pub maker_timeout_us: u64,
    pub c_rt: Ratio,
    /// Minimum entry basis `(perp - spot) / spot` in bps required before quoting
    /// a new carry entry. `0` refuses negative-basis entry (`perp < spot`).
    pub min_entry_basis_bps: i64,
}

impl PmCarryStrategyConfig {
    /// PM1 prereg pins: 72-hour window, 35% cap, 15% buffer, 600-second
    /// slice deadline, 22.6 bps headline `C_rt`, `0` bps entry basis floor.
    /// The three swept values are the arguments.
    pub const fn pm1(
        entry_cost_multiple_bps: u32,
        negative_exit_persistence: u32,
        min_hold_hours: u32,
    ) -> Self {
        Self {
            entry_cost_multiple_bps,
            trailing_funding_window_hours: 72,
            negative_exit_persistence,
            min_hold_hours,
            max_symbol_weight_bps: 3_500,
            min_usdt_buffer_bps: 1_500,
            maker_timeout_us: 600_000_000,
            c_rt: Ratio::from_ticks(226_000),
            min_entry_basis_bps: 0,
        }
    }

    pub const fn with_min_entry_basis_bps(mut self, min_entry_basis_bps: i64) -> Self {
        self.min_entry_basis_bps = min_entry_basis_bps;
        self
    }

    pub(crate) fn validate(&self) -> Result<(), PmSimError> {
        let ok = self.entry_cost_multiple_bps > 0
            && self.trailing_funding_window_hours > 0
            && self.negative_exit_persistence > 0
            && (1..=10_000).contains(&self.max_symbol_weight_bps)
            && self.min_usdt_buffer_bps < 10_000
            && self.maker_timeout_us > 0
            && i64::try_from(self.maker_timeout_us).is_ok()
            && self.c_rt.ticks() >= 0;
        if ok {
            Ok(())
        } else {
            Err(PmSimError::InvalidConfig)
        }
    }

    pub(crate) fn window_us(&self) -> i64 {
        i64::from(self.trailing_funding_window_hours) * HOUR_US
    }
}

/// What one symbol's visible funding history says at a decision.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) struct FundingSignal {
    /// Sum of visible rates with `funding_time` in `[decision - window, decision]`.
    pub(super) trailing_sum: Ratio,
    /// Latest visible settlement.
    pub(super) latest: Option<FundingStamp>,
    /// Visible settlements, newest first, that are at or below zero, capped
    /// at `cap`.
    pub(super) nonpositive_streak: u32,
}

/// Rows of `stamps` visible at `decision`. `stamps` must be sorted by
/// `funding_time` with nondecreasing `available` (checked at the tape boundary).
fn visible(stamps: &[FundingStamp], decision: UtcMicros) -> &[FundingStamp] {
    let end = stamps.partition_point(|stamp| stamp.available <= decision);
    &stamps[..end]
}

pub(super) fn funding_signal(
    stamps: &[FundingStamp],
    decision: UtcMicros,
    window_us: i64,
    cap: u32,
) -> Result<FundingSignal, PmSimError> {
    let seen = visible(stamps, decision);
    let from = decision
        .micros()
        .checked_sub(window_us)
        .ok_or(PmSimError::Overflow)?;
    let start = seen.partition_point(|stamp| stamp.funding_time.micros() < from);
    let mut sum = 0i64;
    for stamp in &seen[start..] {
        sum = sum
            .checked_add(stamp.rate.ticks())
            .ok_or(PmSimError::Overflow)?;
    }
    let mut streak = 0u32;
    for stamp in seen.iter().rev() {
        if streak >= cap || stamp.rate.ticks() > 0 {
            break;
        }
        streak += 1;
    }
    Ok(FundingSignal {
        trailing_sum: Ratio::from_ticks(sum),
        latest: seen.last().copied(),
        nonpositive_streak: streak,
    })
}

/// Median annualized funding rate (at `10^8` ticks) over causally visible
/// settlements with `funding_time` in `[at - window_us, at]`.
/// Returns `None` when fewer than 1 settlement is visible in the window.
pub(crate) fn median_annualized_funding_ticks(
    stamps: &[FundingStamp],
    at: UtcMicros,
    window_us: i64,
) -> Result<Option<i128>, PmSimError> {
    let seen = visible(stamps, at);
    let from = at
        .micros()
        .checked_sub(window_us)
        .ok_or(PmSimError::Overflow)?;
    let start = seen.partition_point(|stamp| stamp.funding_time.micros() < from);
    let mut rates = Vec::with_capacity(seen.len().saturating_sub(start));
    for stamp in &seen[start..] {
        if stamp.funding_time > at {
            break;
        }
        if stamp.interval_hours <= 0 {
            return Err(PmSimError::InvalidConfig);
        }
        let annualized = i128::from(stamp.rate.ticks())
            .checked_mul(HOURS_PER_YEAR)
            .ok_or(PmSimError::Overflow)?
            / i128::from(stamp.interval_hours);
        rates.push(annualized);
    }
    Ok(median_i128(&mut rates))
}

/// Exact integer median (floor-averaged when `values.len()` is even).
pub(crate) fn median_i128(values: &mut [i128]) -> Option<i128> {
    if values.is_empty() {
        return None;
    }
    values.sort_unstable();
    let mid = values.len() / 2;
    if values.len() % 2 == 1 {
        Some(values[mid])
    } else {
        Some((values[mid - 1] + values[mid]).div_euclid(2))
    }
}

/// Checks `trailing * H_min / window >= k * C_rt` using exact integer cross-multiplication.
pub(super) fn funding_meets_hurdle(cfg: &PmCarryStrategyConfig, signal: &FundingSignal) -> bool {
    let income = i128::from(signal.trailing_sum.ticks()) * i128::from(cfg.min_hold_hours) * BPS;
    let hurdle = i128::from(cfg.entry_cost_multiple_bps)
        * i128::from(cfg.c_rt.ticks())
        * i128::from(cfg.trailing_funding_window_hours);
    income >= hurdle
}

/// Prereg section 5 entry test for a flat symbol:
/// the latest visible rate is positive, it is a newer settlement than the one
/// seen at the last exit, and `trailing * H_min / window >= k * C_rt`.
pub(super) fn entry_eligible(
    cfg: &PmCarryStrategyConfig,
    signal: &FundingSignal,
    last_exit_settlement: Option<UtcMicros>,
) -> bool {
    let Some(latest) = signal.latest else {
        return false;
    };
    if latest.rate.ticks() <= 0 {
        return false;
    }
    if last_exit_settlement.is_some_and(|seen| latest.funding_time <= seen) {
        return false;
    }
    funding_meets_hurdle(cfg, signal)
}

/// Held at least `H_min` hours and the last `p` visible settlements are nonpositive.
pub(super) fn exit_due(
    cfg: &PmCarryStrategyConfig,
    signal: &FundingSignal,
    held_since: UtcMicros,
    decision: UtcMicros,
) -> bool {
    let held = i128::from(decision.micros()) - i128::from(held_since.micros());
    held >= i128::from(cfg.min_hold_hours) * i128::from(HOUR_US)
        && signal.nonpositive_streak >= cfg.negative_exit_persistence
}

/// Per-leg notional for one new entry:
/// `min(equity * cap, equity * (1 - buffer) / n_universe, spendable / n_new)`
/// with `spendable = (usdt - equity * buffer) / (1 + C_rt)`.
///
/// `n_universe` is the admitted universe size (`>= 1`), so an early entrant
/// receives an equal slot of deployable capital instead of taking the full
/// single-symbol cap and starving later entrants. The last term keeps the USDT
/// buffer after the spot buys and their costs, using one `C_rt` as the cost
/// reserve. Every division floors, so the leg never exceeds a limit.
pub(super) fn target_notional(
    cfg: &PmCarryStrategyConfig,
    equity: Cash,
    usdt: Cash,
    n_universe: u32,
    n_new: u32,
) -> Result<Cash, PmSimError> {
    if equity.0 <= 0 || n_universe == 0 || n_new == 0 {
        return Ok(Cash(0));
    }
    let equity = i128::from(equity.0);
    let cap = equity * i128::from(cfg.max_symbol_weight_bps) / BPS;
    let deployable = equity * (BPS - i128::from(cfg.min_usdt_buffer_bps)) / BPS;
    let share = deployable / i128::from(n_universe);
    let reserve = equity * i128::from(cfg.min_usdt_buffer_bps) / BPS;
    let spendable =
        (i128::from(usdt.0) - reserve).max(0) * SCALE / (SCALE + i128::from(cfg.c_rt.ticks()));
    let free = spendable / i128::from(n_new);
    let leg = cap.min(share).min(free);
    Ok(Cash(i64::try_from(leg).map_err(|_| PmSimError::Overflow)?))
}

/// Quantity for `notional` at `limit`, floored onto both leg grids.
/// `None` when the result is below either leg's minimum notional.
pub(super) fn entry_qty(
    notional: Cash,
    limit: Price,
    mark: Price,
    rule: &PmSymbolRule,
) -> Result<Option<Qty>, PmSimError> {
    if notional.0 <= 0 || limit.ticks() <= 0 {
        return Ok(None);
    }
    let raw = i128::from(notional.0) * SCALE / i128::from(limit.ticks());
    let raw = Qty::from_ticks(i64::try_from(raw).map_err(|_| PmSimError::Overflow)?)
        .map_err(|_| PmSimError::Overflow)?;
    match quantize_hedge_qty(raw, mark, rule) {
        Ok(qty) => Ok(Some(qty)),
        Err(PmUniverseError::BelowMinNotional { .. }) => Ok(None),
        Err(err) => Err(PmSimError::Universe(err)),
    }
}

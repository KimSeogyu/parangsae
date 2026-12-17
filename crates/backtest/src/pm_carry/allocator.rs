//! Hysteresis entry and exit for the PM carry basket, and per-leg sizing.
//!
//! Every function here is pure. A funding row counts only when its
//! `available` is at or before the decision. Windows are measured in time,
//! not rows, so a symbol that moves from 8-hour to 4-hour funding keeps
//! every observed settlement.

use std::collections::BTreeSet;
use std::fmt;

use parangsae_core::pm_universe::{
    quantize_hedge_qty, CarryAssetClass, CarryPair, FundingExitPredicate, PerpSymbol, PmSymbolRule,
    PmUniverseError,
};
use parangsae_core::{Price, Qty, Ratio, Symbol, UtcMicros, SCALE};
use parangsae_sim::{round_against_trader, Cash};

use super::math::BPS;
use super::PmSimError;
use crate::FundingStamp;

pub(crate) const HOUR_US: i64 = 3_600_000_000;
const MIN_MAKER_TIMEOUT_US: u64 = 120_000_000;
const MAX_MAKER_TIMEOUT_US: u64 = 3_540_000_000;
/// Nominal Binance SpecialDividend timestamp offset (+1s past the hour) and
/// tight jitter tolerance window (`[+500ms, +2500ms]` past the hour).
pub(crate) const SPECIAL_DIVIDEND_OFFSET_US: i64 = 1_000_000;
pub(crate) const SPECIAL_DIVIDEND_OFFSET_MIN_US: i64 = SPECIAL_DIVIDEND_OFFSET_US - 500_000;
pub(crate) const SPECIAL_DIVIDEND_OFFSET_MAX_US: i64 = SPECIAL_DIVIDEND_OFFSET_US + 1_500_000;
pub(crate) const HOURS_PER_YEAR: i128 = 365 * 24;
pub(crate) const LOW_FUNDING_WINDOW_US: i64 = 30 * 24 * HOUR_US;
/// Prereg section 8 G4 threshold: 5% APR at `10^8` scale (`0.05 * 10^8`).
pub(crate) const LOW_FUNDING_THRESHOLD_APR_TICKS: i128 = 5_000_000;

pub(crate) const fn is_special_dividend_offset_us(funding_time_us: i64) -> bool {
    let offset = funding_time_us.rem_euclid(HOUR_US);
    offset >= SPECIAL_DIVIDEND_OFFSET_MIN_US && offset <= SPECIAL_DIVIDEND_OFFSET_MAX_US
}

pub(crate) const fn is_special_dividend(stamp: &FundingStamp) -> bool {
    stamp.interval_hours == 1 && is_special_dividend_offset_us(stamp.funding_time.micros())
}

/// One grid point of the PM1 rule plus its fixed pins.
///
/// `c_rt` is the headline round-trip cost per unit notional as a `10^8`
/// ratio: 22.6 bps is `226_000` ticks.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmCarryStrategyConfig {
    /// `10_000` is 1.0x of `c_rt`.
    pub entry_cost_multiple_bps: u32,
    pub trailing_funding_window_hours: u32,
    /// Consecutive visible settlements matching [`FundingExitPredicate`] that trigger an exit.
    pub negative_exit_persistence: u32,
    pub min_hold_hours: u32,
    pub max_symbol_weight_bps: u32,
    pub min_usdt_buffer_bps: u32,
    pub maker_timeout_us: u64,
    pub c_rt: Ratio,
    /// Minimum entry basis `(perp - spot) / spot` in bps required before quoting
    /// a new carry entry. `0` refuses negative-basis entry (`perp < spot`).
    pub min_entry_basis_bps: i64,
    pub exit_predicate: FundingExitPredicate,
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
            exit_predicate: FundingExitPredicate::NonPositive,
        }
    }

    pub const fn ts_pm2(
        entry_cost_multiple_bps: u32,
        negative_exit_persistence: u32,
        min_hold_hours: u32,
    ) -> Self {
        Self {
            entry_cost_multiple_bps,
            trailing_funding_window_hours: 72,
            negative_exit_persistence,
            min_hold_hours,
            max_symbol_weight_bps: 2_500,
            min_usdt_buffer_bps: 1_500,
            maker_timeout_us: 600_000_000,
            c_rt: Ratio::from_ticks(226_000),
            min_entry_basis_bps: 0,
            exit_predicate: FundingExitPredicate::StrictlyNegative,
        }
    }

    pub const fn with_min_entry_basis_bps(mut self, min_entry_basis_bps: i64) -> Self {
        self.min_entry_basis_bps = min_entry_basis_bps;
        self
    }

    pub const fn with_exit_predicate(mut self, exit_predicate: FundingExitPredicate) -> Self {
        self.exit_predicate = exit_predicate;
        self
    }

    pub const fn with_max_symbol_weight_bps(mut self, max_symbol_weight_bps: u32) -> Self {
        self.max_symbol_weight_bps = max_symbol_weight_bps;
        self
    }

    pub(crate) fn validate(&self) -> Result<(), PmSimError> {
        let ok = self.entry_cost_multiple_bps > 0
            && self.trailing_funding_window_hours > 0
            && self.negative_exit_persistence > 0
            && (1..=10_000).contains(&self.max_symbol_weight_bps)
            && self.min_usdt_buffer_bps < 10_000
            && (MIN_MAKER_TIMEOUT_US..=MAX_MAKER_TIMEOUT_US).contains(&self.maker_timeout_us)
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
    /// Latest visible regular settlement.
    pub(super) latest: Option<FundingStamp>,
    /// Visible regular settlements, newest first, matching the configured
    /// [`FundingExitPredicate`], capped at `cap`.
    pub(super) exit_streak: u32,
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
    predicate: FundingExitPredicate,
) -> Result<FundingSignal, PmSimError> {
    let seen = visible(stamps, decision);
    let causal_end = seen.partition_point(|stamp| stamp.funding_time <= decision);
    let seen = &seen[..causal_end];
    let from = decision
        .micros()
        .checked_sub(window_us)
        .ok_or(PmSimError::Overflow)?;
    let start = seen.partition_point(|stamp| stamp.funding_time.micros() < from);
    let mut sum = 0i64;
    for stamp in &seen[start..] {
        if is_special_dividend(stamp) {
            continue;
        }
        sum = sum
            .checked_add(stamp.rate.ticks())
            .ok_or(PmSimError::Overflow)?;
    }
    let mut streak = 0u32;
    for stamp in seen.iter().rev() {
        if is_special_dividend(stamp) {
            continue;
        }
        if streak >= cap || !predicate.matches(stamp.rate.ticks()) {
            break;
        }
        streak += 1;
    }
    let latest = seen
        .iter()
        .rev()
        .find(|stamp| !is_special_dividend(stamp))
        .copied();
    Ok(FundingSignal {
        trailing_sum: Ratio::from_ticks(sum),
        latest,
        exit_streak: streak,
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
        if is_special_dividend(stamp) {
            continue;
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

/// Held at least `H_min` hours and the last `p` visible settlements match [`FundingExitPredicate`].
pub(super) fn exit_due(
    cfg: &PmCarryStrategyConfig,
    signal: &FundingSignal,
    held_since: UtcMicros,
    decision: UtcMicros,
) -> bool {
    let held = i128::from(decision.micros()) - i128::from(held_since.micros());
    held >= i128::from(cfg.min_hold_hours) * i128::from(HOUR_US)
        && signal.exit_streak >= cfg.negative_exit_persistence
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
    let reserve = round_against_trader(equity * i128::from(cfg.min_usdt_buffer_bps), BPS, true)?;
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

pub const TS_PM2_MAX_PAIR_WEIGHT_BPS: u32 = 2_500;
pub const TS_PM2_MIN_USDT_BUFFER_BPS: u32 = 1_500;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum SleeveAllocationError {
    EmptySleeve,
    InvalidAssetClass(Symbol),
    OverlappingSymbol(Symbol),
    InvalidCapBps(u32),
    InvalidBufferBps(u32),
    InvalidInput,
    UnauthorizedSleeveSymbol(Symbol),
    DuplicateEntrant(Symbol),
    Overflow,
}

impl fmt::Display for SleeveAllocationError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::EmptySleeve => write!(f, "both PM1 and TS-PM2 sleeves must be non-empty"),
            Self::InvalidAssetClass(sym) => {
                write!(f, "{sym} asset class does not match its assigned sleeve")
            }
            Self::OverlappingSymbol(sym) => {
                write!(f, "{sym} appears more than once across sleeve universes")
            }
            Self::InvalidCapBps(bps) => {
                write!(f, "per-pair cap {bps} bps is outside 1..=10000")
            }
            Self::InvalidBufferBps(bps) => {
                write!(f, "USDT buffer {bps} bps must be below 10000")
            }
            Self::InvalidInput => write!(f, "negative notional or cost input"),
            Self::UnauthorizedSleeveSymbol(sym) => {
                write!(f, "{sym} does not belong to the TS-PM2 sleeve")
            }
            Self::DuplicateEntrant(sym) => write!(f, "{sym} listed twice in entrant request"),
            Self::Overflow => write!(f, "fixed-point overflow in sleeve allocation"),
        }
    }
}

impl std::error::Error for SleeveAllocationError {}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct IdleUsdtHandoff {
    pub total_equity: Cash,
    pub usdt_buffer_reserve: Cash,
    pub deployable_capital: Cash,
    pub pm1_used_notional: Cash,
    pub idle_usdt_budget: Cash,
    pub per_pair_cap: Cash,
}

/// Priority-2 idle-USDT allocator pairing disjoint `PM1` (crypto) and
/// `TS-PM2` (tokenized equity) sleeves via a single immutable budget handoff.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct IdleUsdtSleeveAllocator {
    pm1_perps: BTreeSet<PerpSymbol>,
    pm2_perps: BTreeSet<PerpSymbol>,
    pm2_max_pair_weight_bps: u32,
    min_usdt_buffer_bps: u32,
}

impl IdleUsdtSleeveAllocator {
    pub fn new(
        pm1_pairs: &[CarryPair],
        pm2_pairs: &[CarryPair],
        pm2_max_pair_weight_bps: u32,
        min_usdt_buffer_bps: u32,
    ) -> Result<Self, SleeveAllocationError> {
        if pm1_pairs.is_empty() || pm2_pairs.is_empty() {
            return Err(SleeveAllocationError::EmptySleeve);
        }
        if !(1..=10_000).contains(&pm2_max_pair_weight_bps) {
            return Err(SleeveAllocationError::InvalidCapBps(
                pm2_max_pair_weight_bps,
            ));
        }
        if min_usdt_buffer_bps >= 10_000 {
            return Err(SleeveAllocationError::InvalidBufferBps(min_usdt_buffer_bps));
        }
        let mut seen_symbols = BTreeSet::new();
        let mut pm1_perps = BTreeSet::new();
        for pair in pm1_pairs {
            if !matches!(pair.asset_class(), CarryAssetClass::Crypto) {
                return Err(SleeveAllocationError::InvalidAssetClass(
                    pair.perp().as_symbol().clone(),
                ));
            }
            register_pair_symbols(pair, &mut seen_symbols)?;
            pm1_perps.insert(pair.perp().clone());
        }
        let mut pm2_perps = BTreeSet::new();
        for pair in pm2_pairs {
            if !matches!(pair.asset_class(), CarryAssetClass::TokenizedEquity { .. }) {
                return Err(SleeveAllocationError::InvalidAssetClass(
                    pair.perp().as_symbol().clone(),
                ));
            }
            register_pair_symbols(pair, &mut seen_symbols)?;
            pm2_perps.insert(pair.perp().clone());
        }
        Ok(Self {
            pm1_perps,
            pm2_perps,
            pm2_max_pair_weight_bps,
            min_usdt_buffer_bps,
        })
    }

    pub fn ts_pm2_default(
        pm1_pairs: &[CarryPair],
        pm2_pairs: &[CarryPair],
    ) -> Result<Self, SleeveAllocationError> {
        Self::new(
            pm1_pairs,
            pm2_pairs,
            TS_PM2_MAX_PAIR_WEIGHT_BPS,
            TS_PM2_MIN_USDT_BUFFER_BPS,
        )
    }

    pub const fn pm2_max_pair_weight_bps(&self) -> u32 {
        self.pm2_max_pair_weight_bps
    }

    pub const fn min_usdt_buffer_bps(&self) -> u32 {
        self.min_usdt_buffer_bps
    }

    pub fn owns_pm1(&self, perp: &PerpSymbol) -> bool {
        self.pm1_perps.contains(perp)
    }

    pub fn owns_pm2(&self, perp: &PerpSymbol) -> bool {
        self.pm2_perps.contains(perp)
    }

    pub fn compute_handoff(
        &self,
        total_equity: Cash,
        free_usdt: Cash,
        pm1_used_notional: Cash,
        pm2_used_notional: Cash,
        pm2_c_rt: Ratio,
    ) -> Result<IdleUsdtHandoff, SleeveAllocationError> {
        if pm1_used_notional.0 < 0 || pm2_used_notional.0 < 0 || pm2_c_rt.ticks() < 0 {
            return Err(SleeveAllocationError::InvalidInput);
        }
        if total_equity.0 <= 0 {
            return Ok(IdleUsdtHandoff {
                total_equity,
                usdt_buffer_reserve: Cash(0),
                deployable_capital: Cash(0),
                pm1_used_notional,
                idle_usdt_budget: Cash(0),
                per_pair_cap: Cash(0),
            });
        }
        let equity = i128::from(total_equity.0);
        let buf_bps = i128::from(self.min_usdt_buffer_bps);
        let reserve_num = equity
            .checked_mul(buf_bps)
            .ok_or(SleeveAllocationError::Overflow)?;
        let reserve = round_against_trader(reserve_num, BPS, true)
            .map_err(|_| SleeveAllocationError::Overflow)?;
        let deployable = equity
            .checked_mul(BPS - buf_bps)
            .ok_or(SleeveAllocationError::Overflow)?
            / BPS;
        let used = i128::from(pm1_used_notional.0)
            .checked_add(i128::from(pm2_used_notional.0))
            .ok_or(SleeveAllocationError::Overflow)?;
        let remaining_deployable = (deployable - used).max(0);
        let cost_denom = SCALE
            .checked_add(i128::from(pm2_c_rt.ticks()))
            .ok_or(SleeveAllocationError::Overflow)?;
        let spendable_usdt = (i128::from(free_usdt.0) - reserve)
            .max(0)
            .checked_mul(SCALE)
            .ok_or(SleeveAllocationError::Overflow)?
            / cost_denom;
        let idle_budget = remaining_deployable.min(spendable_usdt);
        let per_pair_cap = deployable
            .checked_mul(i128::from(self.pm2_max_pair_weight_bps))
            .ok_or(SleeveAllocationError::Overflow)?
            / BPS;
        Ok(IdleUsdtHandoff {
            total_equity,
            usdt_buffer_reserve: Cash(fit_sleeve_i64(reserve)?),
            deployable_capital: Cash(fit_sleeve_i64(deployable)?),
            pm1_used_notional,
            idle_usdt_budget: Cash(fit_sleeve_i64(idle_budget)?),
            per_pair_cap: Cash(fit_sleeve_i64(per_pair_cap)?),
        })
    }

    pub fn allocate_pm2_entrants(
        &self,
        handoff: &IdleUsdtHandoff,
        entrants: &[PerpSymbol],
    ) -> Result<Vec<(PerpSymbol, Cash)>, SleeveAllocationError> {
        let mut seen = BTreeSet::new();
        for entrant in entrants {
            if !self.pm2_perps.contains(entrant) {
                return Err(SleeveAllocationError::UnauthorizedSleeveSymbol(
                    entrant.as_symbol().clone(),
                ));
            }
            if !seen.insert(entrant) {
                return Err(SleeveAllocationError::DuplicateEntrant(
                    entrant.as_symbol().clone(),
                ));
            }
        }
        if entrants.is_empty() || handoff.idle_usdt_budget.0 <= 0 || handoff.per_pair_cap.0 <= 0 {
            return Ok(Vec::new());
        }
        let n = i128::try_from(entrants.len()).map_err(|_| SleeveAllocationError::Overflow)?;
        let equal_share = i128::from(handoff.idle_usdt_budget.0) / n;
        let per_leg = fit_sleeve_i64(equal_share.min(i128::from(handoff.per_pair_cap.0)))?;
        if per_leg <= 0 {
            return Ok(Vec::new());
        }
        Ok(entrants
            .iter()
            .map(|perp| (perp.clone(), Cash(per_leg)))
            .collect())
    }
}

fn register_pair_symbols(
    pair: &CarryPair,
    seen: &mut BTreeSet<Symbol>,
) -> Result<(), SleeveAllocationError> {
    let perp = pair.perp().as_symbol();
    if !seen.insert(perp.clone()) {
        return Err(SleeveAllocationError::OverlappingSymbol(perp.clone()));
    }
    let spot = pair.spot().as_symbol();
    if spot != perp && !seen.insert(spot.clone()) {
        return Err(SleeveAllocationError::OverlappingSymbol(spot.clone()));
    }
    Ok(())
}

fn fit_sleeve_i64(value: i128) -> Result<i64, SleeveAllocationError> {
    i64::try_from(value).map_err(|_| SleeveAllocationError::Overflow)
}

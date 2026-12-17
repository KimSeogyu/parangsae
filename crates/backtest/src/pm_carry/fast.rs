//! Dense SoA fast PM1/TS-PM2 carry simulation engine and lock-free parallel
//! parameter sweep runner.
//!
//! [`PreparedPmTape`] validates and packs aligned multi-symbol 1m tapes once
//! into cache-friendly contiguous `i64` Structure-of-Arrays (SoA) slices indexed
//! by dense symbol indices `0..S`, eliminating all per-bar `BTreeMap<Symbol, _>`
//! traversals, `String` clones, and repeated tape validation across sweeps.
//!
//! [`run_pm_carry_prepared`] executes a zero-allocation dense `0..S` fused
//! integer ledger loop with bit-exact 0-tick equivalence to
//! [`super::run_pm_carry`]. [`run_pm_carry_sweep_prepared`] fans out independent
//! configurations across all CPU cores using `std::thread::scope` with zero
//! shared mutable state.

use std::collections::BTreeMap;
use std::sync::atomic::{AtomicUsize, Ordering};

use parangsae_core::pm_universe::{
    quantize_maker_price, CarryAssetClass, FundingExitPredicate, PmSymbolRule,
};
use parangsae_core::{Price, Qty, Ratio, Side, Symbol, UtcMicros, SCALE};
use parangsae_sim::pm_carry::{
    div_ceil_scale_bps_nonneg, div_floor_scale, div_floor_scale_bps_nonneg, PmAccountState,
    PmAccountingError, PmInterestBasis, PmMmr, PmPosition, CM_BORROW_MAINT_MARGIN_BPS,
};
use parangsae_sim::{round_against_trader, Cash};

use super::allocator::{
    entry_eligible, entry_qty, exit_due, funding_signal, is_special_dividend,
    median_annualized_funding_ticks, median_i128, target_notional, FundingSignal, HOUR_US,
    LOW_FUNDING_THRESHOLD_APR_TICKS, LOW_FUNDING_WINDOW_US,
};
use super::math::{
    basis_bps, haircut_collateral_ratio_bps, slipped_price, BPS, DD_HALT_BPS, DD_UNWIND_BPS,
    MMR_HALT_BPS, MMR_LIQUIDATION_BPS, MMR_UNWIND_BPS,
};
use super::sim::{
    bar_ohlc_valid, resolve_marks, ExitReason, PmAction, PmDecision, PmFill, PmLeg, PmSimConfig,
    PmSimOutput, PmSymbolTape, TS_PM2_HOLDOUT_START_US,
};
use super::PmSimError;
use crate::{FundingStamp, HOLDOUT_START_US};

const MINUTE_US: i64 = 60_000_000;
const DAY_US: i64 = 86_400_000_000;
const DECISION_OFFSET_US: i64 = 1_000;
const CORE_SYMBOLS: [&str; 3] = ["BTCUSDT", "ETHUSDT", "SOLUSDT"];

#[derive(Clone, Copy, Debug)]
struct FundingBarEvent {
    bar_idx: usize,
    sym_idx: usize,
    stamp_idx: usize,
}

#[derive(Clone, Debug)]
struct PreparedSymbol {
    rule: PmSymbolRule,
    perp_symbol: Symbol,
    spot_symbol: Symbol,
    collateral_ratio_bps: i128,
    maint_margin_bps: i128,
    dividend_withholding_bps: Option<u32>,
    spot_open: Vec<i64>,
    spot_close: Vec<i64>,
    perp_high: Vec<i64>,
    perp_low: Vec<i64>,
    perp_close: Vec<i64>,
    perp_available: Vec<i64>,
    perp_tradable: Vec<u8>,
    mark_open: Vec<i64>,
    mark_close: Vec<i64>,
    funding: Vec<FundingStamp>,
    regular_funding_prefix: Vec<i128>,
    has_extreme_rate: bool,
}

/// Pre-validated, cache-friendly dense SoA tape shared across single runs and
/// multi-config sweeps without re-reading or re-validating bar grids.
#[derive(Clone, Debug)]
pub struct PreparedPmTape {
    n_bars: usize,
    first_open_us: i64,
    last_open_us: i64,
    first_day_us: i64,
    open_times: Vec<i64>,
    bar_available: Vec<i64>,
    symbols: Vec<PreparedSymbol>,
    funding_events: Vec<FundingBarEvent>,
    day_low_funding: Vec<bool>,
    holdout_breach: Option<UtcMicros>,
}

impl PreparedPmTape {
    /// Validates alignment, OHLC integrity, causality, and certified mark
    /// absences once, packing all symbols into contiguous SoA slices.
    pub fn new(tapes: &[PmSymbolTape]) -> Result<Self, PmSimError> {
        let first = tapes.first().ok_or(PmSimError::EmptyTape)?;
        let n_bars = first.perp.len();
        if n_bars == 0 || first.perp[0].open_time.micros().rem_euclid(MINUTE_US) != 0 {
            return Err(PmSimError::EmptyTape);
        }
        for (k, tape) in tapes.iter().enumerate() {
            let perp = tape.rule.perp_symbol();
            let spot = tape.rule.spot_symbol();
            if tapes[..k]
                .iter()
                .any(|other| other.rule.perp_symbol() == perp)
            {
                return Err(PmSimError::DuplicateSymbol(perp.as_symbol().clone()));
            }
            if tapes[..k]
                .iter()
                .any(|other| other.rule.spot_symbol() == spot)
            {
                return Err(PmSimError::DuplicateSymbol(spot.as_symbol().clone()));
            }
            let ordered = tape.funding.windows(2).all(|pair| {
                pair[0].funding_time < pair[1].funding_time
                    && pair[0].available <= pair[1].available
            });
            let causal_funding = tape
                .funding
                .iter()
                .all(|stamp| stamp.available >= stamp.funding_time);
            if !ordered || !causal_funding {
                return Err(PmSimError::UnsortedFunding(perp.as_symbol().clone()));
            }
            if tape.funding.iter().any(|stamp| stamp.interval_hours <= 0) {
                return Err(PmSimError::InvalidConfig);
            }
        }

        let mut open_times: Vec<i64> = Vec::with_capacity(n_bars);
        let mut bar_available: Vec<i64> = Vec::with_capacity(n_bars);
        for (i, bar) in first.perp.iter().enumerate() {
            let open_us = bar.open_time.micros();
            if i > 0 {
                let expected = open_times[i - 1]
                    .checked_add(MINUTE_US)
                    .ok_or(PmSimError::Overflow)?;
                if open_us != expected {
                    return Err(PmSimError::Gap { at: bar.open_time });
                }
            }
            open_times.push(open_us);
            bar_available.push(bar.available.micros());
        }

        let first_open_us = open_times[0];
        let last_open_us = open_times[n_bars - 1];
        let mut symbols = Vec::with_capacity(tapes.len());
        let mut holdout_breach: Option<UtcMicros> = None;
        let mut funding_events = Vec::new();

        for (k, tape) in tapes.iter().enumerate() {
            let symbol = tape.rule.perp_symbol().as_symbol();
            for (i, first_bar) in first.perp.iter().enumerate() {
                let expected = first_bar.open_time;
                let spot_ok = tape
                    .spot
                    .get(i)
                    .is_some_and(|bar| bar.open_time == expected && bar_ohlc_valid(bar));
                let perp_ok = tape
                    .perp
                    .get(i)
                    .is_some_and(|bar| bar.open_time == expected && bar_ohlc_valid(bar));
                if !spot_ok || !perp_ok {
                    return Err(PmSimError::Misaligned {
                        symbol: symbol.clone(),
                        index: i,
                        open_time: expected,
                    });
                }
            }
            if let Some(extra) = tape.spot.get(n_bars) {
                return Err(PmSimError::Misaligned {
                    symbol: symbol.clone(),
                    index: n_bars,
                    open_time: extra.open_time,
                });
            }
            if let Some(extra) = tape.perp.get(n_bars) {
                return Err(PmSimError::Misaligned {
                    symbol: symbol.clone(),
                    index: n_bars,
                    open_time: extra.open_time,
                });
            }
            let resolved = resolve_marks(symbol, &first.perp, &tape.mark, &tape.mark_absences)?;

            let holdout_start = match tape.rule.asset_class() {
                CarryAssetClass::Crypto => HOLDOUT_START_US,
                CarryAssetClass::TokenizedEquity { .. } => TS_PM2_HOLDOUT_START_US,
            };
            let last_bar = tape.perp[n_bars - 1].open_time;
            let last_mark = tape.mark.last().map(|bar| bar.open_time);
            let last_funding = tape.funding.last().map(|stamp| stamp.funding_time);
            let last = [Some(last_bar), last_mark, last_funding]
                .into_iter()
                .flatten()
                .max()
                .unwrap_or(last_bar);
            if last.micros() >= holdout_start && holdout_breach.is_none() {
                holdout_breach = Some(last);
            }

            let mut spot_open = Vec::with_capacity(n_bars);
            let mut spot_close = Vec::with_capacity(n_bars);
            let mut perp_high = Vec::with_capacity(n_bars);
            let mut perp_low = Vec::with_capacity(n_bars);
            let mut perp_close = Vec::with_capacity(n_bars);
            let mut perp_available = Vec::with_capacity(n_bars);
            let mut perp_tradable = Vec::with_capacity(n_bars);
            let mut mark_open = Vec::with_capacity(n_bars);
            let mut mark_close = Vec::with_capacity(n_bars);

            for (i, mb) in resolved.iter().enumerate().take(n_bars) {
                let sb = &tape.spot[i];
                let pb = &tape.perp[i];
                spot_open.push(sb.open.ticks());
                spot_close.push(sb.close.ticks());
                perp_high.push(pb.high.ticks());
                perp_low.push(pb.low.ticks());
                perp_close.push(pb.close.ticks());
                perp_available.push(pb.available.micros());
                perp_tradable.push(u8::from(!pb.is_filler() && pb.volume.ticks() > 0));
                mark_open.push(mb.open.ticks());
                mark_close.push(mb.close.ticks());
            }

            let mut regular_funding_prefix = Vec::with_capacity(tape.funding.len() + 1);
            regular_funding_prefix.push(0i128);
            let mut running = 0i128;
            let mut has_extreme_rate = false;
            let extreme_limit = i64::MAX / 10_000;
            for (stamp_idx, stamp) in tape.funding.iter().enumerate() {
                if !is_special_dividend(stamp) {
                    let rate = stamp.rate.ticks();
                    if rate == i64::MIN || rate.abs() > extreme_limit {
                        has_extreme_rate = true;
                    }
                    running = running
                        .checked_add(i128::from(rate))
                        .ok_or(PmSimError::Overflow)?;
                }
                regular_funding_prefix.push(running);

                let ft = stamp.funding_time.micros();
                let bar_idx = if ft <= first_open_us {
                    0
                } else if ft <= last_open_us {
                    let delta = ft - first_open_us;
                    let idx = (delta + MINUTE_US - 1) / MINUTE_US;
                    usize::try_from(idx).map_err(|_| PmSimError::Overflow)?
                } else {
                    continue;
                };
                if bar_idx < n_bars {
                    funding_events.push(FundingBarEvent {
                        bar_idx,
                        sym_idx: k,
                        stamp_idx,
                    });
                }
            }

            let dividend_withholding_bps = match tape.rule.asset_class() {
                CarryAssetClass::TokenizedEquity {
                    dividend_withholding_bps,
                    ..
                } => Some(dividend_withholding_bps),
                CarryAssetClass::Crypto => None,
            };

            symbols.push(PreparedSymbol {
                rule: tape.rule.clone(),
                perp_symbol: symbol.clone(),
                spot_symbol: tape.rule.spot_symbol().as_symbol().clone(),
                collateral_ratio_bps: i128::from(haircut_collateral_ratio_bps(
                    tape.rule.collateral_ratio_bps,
                )),
                maint_margin_bps: i128::from(tape.rule.maint_margin_bps),
                dividend_withholding_bps,
                spot_open,
                spot_close,
                perp_high,
                perp_low,
                perp_close,
                perp_available,
                perp_tradable,
                mark_open,
                mark_close,
                funding: tape.funding.clone(),
                regular_funding_prefix,
                has_extreme_rate,
            });
        }

        funding_events.sort_unstable_by_key(|ev| (ev.bar_idx, ev.sym_idx, ev.stamp_idx));

        let first_day_us = first_open_us - first_open_us.rem_euclid(DAY_US);
        let last_day_us = last_open_us - last_open_us.rem_euclid(DAY_US);
        let n_days = usize::try_from((last_day_us - first_day_us) / DAY_US + 1)
            .map_err(|_| PmSimError::Overflow)?;
        let mut day_low_funding = Vec::with_capacity(n_days);
        for d in 0..n_days {
            let day_open =
                first_day_us + i64::try_from(d).map_err(|_| PmSimError::Overflow)? * DAY_US;
            day_low_funding.push(compute_basket_low_funding(
                &symbols,
                UtcMicros::from_micros(day_open),
            )?);
        }

        Ok(Self {
            n_bars,
            first_open_us,
            last_open_us,
            first_day_us,
            open_times,
            bar_available,
            symbols,
            funding_events,
            day_low_funding,
            holdout_breach,
        })
    }

    pub const fn n_bars(&self) -> usize {
        self.n_bars
    }

    pub fn n_symbols(&self) -> usize {
        self.symbols.len()
    }

    fn low_funding_at(&self, open_us: i64) -> Result<bool, PmSimError> {
        if open_us.rem_euclid(DAY_US) == 0 && open_us >= self.first_day_us {
            let idx = usize::try_from((open_us - self.first_day_us) / DAY_US)
                .map_err(|_| PmSimError::Overflow)?;
            if let Some(&cached) = self.day_low_funding.get(idx) {
                return Ok(cached);
            }
        }
        compute_basket_low_funding(&self.symbols, UtcMicros::from_micros(open_us))
    }
}

/// Runs one PM carry configuration over a pre-validated [`PreparedPmTape`] with
/// 0-tick bit-exact equivalence to [`super::run_pm_carry`].
pub fn run_pm_carry_prepared(
    tape: &PreparedPmTape,
    cfg: &PmSimConfig,
) -> Result<PmSimOutput, PmSimError> {
    cfg.strategy.validate()?;
    cfg.costs.validate()?;
    if cfg.initial_usdt.0 < 0 {
        return Err(PmSimError::Accounting(PmAccountingError::InvalidConfig));
    }
    let start_idx = if let Some(score_start) = cfg.score_start {
        let s = score_start.micros();
        if s < tape.first_open_us || s > tape.last_open_us || s.rem_euclid(MINUTE_US) != 0 {
            return Err(PmSimError::InvalidConfig);
        }
        usize::try_from((s - tape.first_open_us) / MINUTE_US).map_err(|_| PmSimError::Overflow)?
    } else {
        0
    };
    if !cfg.allow_holdout {
        if let Some(at) = tape.holdout_breach {
            return Err(PmSimError::HoldoutLocked { at });
        }
    }

    let mut runner = FastSim::new(tape, cfg, start_idx)?;
    runner.run()?;
    runner.finish()
}

/// Executes a batch of configurations in parallel over one shared immutable
/// [`PreparedPmTape`] using `std::thread::scope` (lock-free, zero shared
/// mutable state). Output order matches `configs` order deterministically.
pub fn run_pm_carry_sweep_prepared(
    tape: &PreparedPmTape,
    configs: &[PmSimConfig],
) -> Vec<Result<PmSimOutput, PmSimError>> {
    if configs.is_empty() {
        return Vec::new();
    }
    if configs.len() == 1 {
        return vec![run_pm_carry_prepared(tape, &configs[0])];
    }
    let workers = std::thread::available_parallelism()
        .map(usize::from)
        .unwrap_or(1)
        .min(configs.len());
    if workers <= 1 {
        return configs
            .iter()
            .map(|cfg| run_pm_carry_prepared(tape, cfg))
            .collect();
    }
    let cursor = AtomicUsize::new(0);
    let mut worker_buckets: Vec<Vec<(usize, Result<PmSimOutput, PmSimError>)>> =
        (0..workers).map(|_| Vec::new()).collect();
    std::thread::scope(|scope| {
        for bucket in &mut worker_buckets {
            let cursor = &cursor;
            scope.spawn(move || loop {
                let idx = cursor.fetch_add(1, Ordering::Relaxed);
                if idx >= configs.len() {
                    break;
                }
                bucket.push((idx, run_pm_carry_prepared(tape, &configs[idx])));
            });
        }
    });
    let mut results: Vec<Option<Result<PmSimOutput, PmSimError>>> =
        (0..configs.len()).map(|_| None).collect();
    for bucket in worker_buckets {
        for (idx, res) in bucket {
            results[idx] = Some(res);
        }
    }
    results
        .into_iter()
        .map(|slot| slot.expect("every sweep slot populated"))
        .collect()
}

#[derive(Clone, Copy, Debug)]
struct MakerOrder {
    side: Side,
    qty: Qty,
    limit: Price,
    placed_us: i64,
    deadline_us: i64,
}

#[derive(Clone, Copy, Debug)]
enum LegState {
    Flat {
        last_exit_settlement: Option<UtcMicros>,
    },
    Entering {
        order: MakerOrder,
        last_exit_settlement: Option<UtcMicros>,
    },
    EntryHedge {
        qty: Qty,
    },
    Held {
        since: UtcMicros,
    },
    Exiting {
        order: MakerOrder,
        since: UtcMicros,
        settlement: Option<UtcMicros>,
    },
    ExitHedge {
        qty: Qty,
        settlement: Option<UtcMicros>,
    },
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Rail {
    Normal,
    HaltNew,
    Unwind,
}

#[derive(Clone, Copy, Debug)]
struct DensePos {
    spot_qty: i64,
    perp_short_qty: i64,
    perp_entry_cost_scaled: i128,
    accrued_funding: i64,
    accrued_fees: i64,
}

impl DensePos {
    const FLAT: Self = Self {
        spot_qty: 0,
        perp_short_qty: 0,
        perp_entry_cost_scaled: 0,
        accrued_funding: 0,
        accrued_fees: 0,
    };

    const fn is_open(&self) -> bool {
        self.spot_qty != 0 || self.perp_short_qty != 0
    }
}

struct DenseLedger {
    cm_usdt: i64,
    um_usdt: i64,
    usdt: i64,
    interest_paid: i64,
    realized_perp: i64,
    neg_rate_ticks: i128,
    positions: Vec<DensePos>,
    open_count: usize,
}

impl DenseLedger {
    fn new(initial_usdt: Cash, n_symbols: usize, neg_rate: Ratio) -> Result<Self, PmSimError> {
        let rate = i128::from(neg_rate.ticks());
        if initial_usdt.0 < 0 || n_symbols == 0 || !(0..SCALE).contains(&rate) {
            return Err(PmSimError::Accounting(PmAccountingError::InvalidConfig));
        }
        Ok(Self {
            cm_usdt: initial_usdt.0,
            um_usdt: 0,
            usdt: initial_usdt.0,
            interest_paid: 0,
            realized_perp: 0,
            neg_rate_ticks: rate,
            positions: vec![DensePos::FLAT; n_symbols],
            open_count: 0,
        })
    }

    fn set_subwallets(&mut self, cm: i64, um: i64) -> Result<(), PmSimError> {
        let total = cm
            .checked_add(um)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        self.cm_usdt = cm;
        self.um_usdt = um;
        self.usdt = total;
        Ok(())
    }

    fn update_open_count(&mut self, was_open: bool, now_open: bool) {
        if !was_open && now_open {
            self.open_count += 1;
        } else if was_open && !now_open {
            self.open_count -= 1;
        }
    }

    fn apply_spot_fill(
        &mut self,
        k: usize,
        side: Side,
        qty_in: Qty,
        price: Price,
        fee_usdt: Cash,
    ) -> Result<(), PmSimError> {
        if qty_in.ticks() == 0 {
            return Err(PmSimError::Accounting(PmAccountingError::ZeroQuantity));
        }
        if fee_usdt.0 < 0 {
            return Err(PmSimError::Accounting(PmAccountingError::InvalidFee));
        }
        if price.ticks() <= 0 {
            return Err(PmSimError::Accounting(PmAccountingError::InvalidPrice));
        }
        let mut pos = self.positions[k];
        let was_open = pos.is_open();
        let prod = i128::from(price.ticks())
            .checked_mul(i128::from(qty_in.ticks()))
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let (cash_delta, new_spot) = match side {
            Side::Buy => {
                let notl = i64::try_from(round_against_trader(prod, SCALE, true)?)
                    .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?;
                let paid = notl
                    .checked_add(fee_usdt.0)
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                let neg_paid = paid
                    .checked_neg()
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                let next_spot = pos
                    .spot_qty
                    .checked_add(qty_in.ticks())
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                (neg_paid, next_spot)
            }
            Side::Sell => {
                if qty_in.ticks() > pos.spot_qty {
                    return Err(PmSimError::Accounting(
                        PmAccountingError::InsufficientSpotQty,
                    ));
                }
                let notl = i64::try_from(round_against_trader(prod, SCALE, false)?)
                    .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?;
                let received = notl
                    .checked_sub(fee_usdt.0)
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                let next_spot = pos
                    .spot_qty
                    .checked_sub(qty_in.ticks())
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                (received, next_spot)
            }
        };
        let next_cm = self
            .cm_usdt
            .checked_add(cash_delta)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let next_fees = pos
            .accrued_fees
            .checked_add(fee_usdt.0)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        self.set_subwallets(next_cm, self.um_usdt)?;
        pos.spot_qty = new_spot;
        pos.accrued_fees = next_fees;
        self.positions[k] = pos;
        self.update_open_count(was_open, pos.is_open());
        Ok(())
    }

    fn apply_perp_fill(
        &mut self,
        k: usize,
        side: Side,
        qty_in: Qty,
        price: Price,
        fee_usdt: Cash,
    ) -> Result<(), PmSimError> {
        if qty_in.ticks() == 0 {
            return Err(PmSimError::Accounting(PmAccountingError::ZeroQuantity));
        }
        if fee_usdt.0 < 0 {
            return Err(PmSimError::Accounting(PmAccountingError::InvalidFee));
        }
        if price.ticks() <= 0 {
            return Err(PmSimError::Accounting(PmAccountingError::InvalidPrice));
        }
        let mut pos = self.positions[k];
        let was_open = pos.is_open();
        let lots = qty_in.ticks();
        let mut um_usdt = i128::from(self.um_usdt)
            .checked_sub(i128::from(fee_usdt.0))
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let mut realized = self.realized_perp;
        match side {
            Side::Sell => {
                let prod = i128::from(lots)
                    .checked_mul(i128::from(price.ticks()))
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                pos.perp_entry_cost_scaled = pos
                    .perp_entry_cost_scaled
                    .checked_add(prod)
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                pos.perp_short_qty = pos
                    .perp_short_qty
                    .checked_add(lots)
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            }
            Side::Buy => {
                let open = pos.perp_short_qty;
                if lots > open {
                    return Err(PmSimError::Accounting(PmAccountingError::NotShort));
                }
                let basis = proportional(pos.perp_entry_cost_scaled, lots, open)?;
                let exit_notl = i128::from(lots)
                    .checked_mul(i128::from(price.ticks()))
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                let pnl_scaled = basis
                    .checked_sub(exit_notl)
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                let pnl = i64::try_from(div_floor_i128(pnl_scaled, SCALE)?)
                    .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?;
                um_usdt = um_usdt
                    .checked_add(i128::from(pnl))
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                realized = realized
                    .checked_add(pnl)
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                pos.perp_entry_cost_scaled = pos
                    .perp_entry_cost_scaled
                    .checked_sub(basis)
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                pos.perp_short_qty = open
                    .checked_sub(lots)
                    .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            }
        }
        let next_um = i64::try_from(um_usdt)
            .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?;
        let next_fees = pos
            .accrued_fees
            .checked_add(fee_usdt.0)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        self.set_subwallets(self.cm_usdt, next_um)?;
        self.realized_perp = realized;
        pos.accrued_fees = next_fees;
        self.positions[k] = pos;
        self.update_open_count(was_open, pos.is_open());
        Ok(())
    }

    fn apply_funding(&mut self, k: usize, mark_ticks: i64, rate: Ratio) -> Result<i64, PmSimError> {
        if mark_ticks <= 0 {
            return Err(PmSimError::Accounting(PmAccountingError::InvalidPrice));
        }
        let pos = &mut self.positions[k];
        let credit = funding_credit_ticks(pos.perp_short_qty, mark_ticks, rate.ticks())?;
        let next_um = self
            .um_usdt
            .checked_add(credit)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let next_total = self
            .cm_usdt
            .checked_add(next_um)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        pos.accrued_funding = pos
            .accrued_funding
            .checked_add(credit)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        self.um_usdt = next_um;
        self.usdt = next_total;
        Ok(credit)
    }

    fn apply_special_dividend(
        &mut self,
        k: usize,
        mark_ticks: i64,
        rate: Ratio,
        withholding_bps: u32,
    ) -> Result<i64, PmSimError> {
        if i128::from(withholding_bps) > BPS {
            return Err(PmSimError::Accounting(PmAccountingError::InvalidConfig));
        }
        if mark_ticks <= 0 {
            return Err(PmSimError::Accounting(PmAccountingError::InvalidPrice));
        }
        let pos = self.positions[k];
        let perp_cash = funding_credit_ticks(pos.perp_short_qty, mark_ticks, rate.ticks())?;
        let spot_cash = if rate.ticks() < 0 && pos.spot_qty > 0 {
            let abs_rate = i128::from(rate.ticks())
                .checked_neg()
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            let gross_scaled = i128::from(pos.spot_qty)
                .checked_mul(i128::from(mark_ticks))
                .and_then(|v| v.checked_mul(abs_rate))
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            let denom = SCALE * SCALE * BPS;
            let net_bps = BPS - i128::from(withholding_bps);
            let spot_num = gross_scaled
                .checked_mul(net_bps)
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            i64::try_from(div_floor_i128(spot_num, denom)?)
                .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?
        } else {
            0
        };
        let net_cash = perp_cash
            .checked_add(spot_cash)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let next_cm = self
            .cm_usdt
            .checked_add(spot_cash)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let next_um = self
            .um_usdt
            .checked_add(perp_cash)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        self.set_subwallets(next_cm, next_um)?;
        self.positions[k].accrued_funding = self.positions[k]
            .accrued_funding
            .checked_add(net_cash)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        Ok(net_cash)
    }

    fn auto_repay_subwallets(&mut self) -> Result<(), PmSimError> {
        let cm = self.cm_usdt;
        let um = self.um_usdt;
        if cm > 0 && um < 0 {
            let need = i128::from(um)
                .checked_neg()
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            let amt = i64::try_from(i128::from(cm).min(need))
                .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?;
            if amt > 0 {
                self.set_subwallets(cm - amt, um + amt)?;
            }
        } else if um > 0 && cm < 0 {
            let need = i128::from(cm)
                .checked_neg()
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            let amt = i64::try_from(i128::from(um).min(need))
                .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?;
            if amt > 0 {
                self.set_subwallets(cm + amt, um - amt)?;
            }
        }
        Ok(())
    }

    fn accrue_subwallet_interest_1h(
        &mut self,
        last_perp_marks: &[i64],
        um_free_threshold: Cash,
        basis: PmInterestBasis,
    ) -> Result<(), PmSimError> {
        if um_free_threshold.0 < 0 {
            return Err(PmSimError::Accounting(PmAccountingError::InvalidConfig));
        }
        let um_balance = match basis {
            PmInterestBasis::RealizedWalletOnly => i128::from(self.um_usdt),
            PmInterestBasis::IncludeUnrealizedUmPnl => {
                let mut total = i128::from(self.um_usdt);
                for (k, pos) in self.positions.iter().enumerate() {
                    if pos.perp_short_qty == 0 {
                        continue;
                    }
                    let perp = last_perp_marks[k];
                    let scaled = pos
                        .perp_entry_cost_scaled
                        .checked_sub(i128::from(pos.perp_short_qty) * i128::from(perp))
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                    total = total
                        .checked_add(div_floor_i128(scaled, SCALE)?)
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                }
                i128::from(
                    i64::try_from(total)
                        .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?,
                )
            }
        };
        let cm_debt = i128::from(self.cm_usdt)
            .checked_neg()
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let um_debt = um_balance
            .checked_add(i128::from(um_free_threshold.0))
            .and_then(i128::checked_neg)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let cm_charged = interest_1h(cm_debt, self.neg_rate_ticks)?;
        let um_charged = interest_1h(um_debt, self.neg_rate_ticks)?;
        let total_charged = cm_charged
            .checked_add(um_charged)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let next_cm = self
            .cm_usdt
            .checked_sub(cm_charged)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let next_um = self
            .um_usdt
            .checked_sub(um_charged)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let next_paid = self
            .interest_paid
            .checked_add(total_charged)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        self.set_subwallets(next_cm, next_um)?;
        self.interest_paid = next_paid;
        Ok(())
    }

    fn total_equity_from_marks(
        &self,
        spot_marks: &[i64],
        perp_marks: &[i64],
    ) -> Result<i64, PmSimError> {
        let mut total = i128::from(self.usdt);
        for (k, pos) in self.positions.iter().enumerate() {
            if !pos.is_open() {
                continue;
            }
            let spot_scaled = i128::from(pos.spot_qty)
                .checked_mul(i128::from(spot_marks[k]))
                .and_then(|v| v.checked_mul(BPS))
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            let spot_val = div_floor_i128(spot_scaled, SCALE * BPS)?;
            let upnl_scaled = pos
                .perp_entry_cost_scaled
                .checked_sub(
                    i128::from(pos.perp_short_qty)
                        .checked_mul(i128::from(perp_marks[k]))
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?,
                )
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            let upnl = div_floor_i128(upnl_scaled, SCALE)?;
            total = total
                .checked_add(spot_val)
                .and_then(|t| t.checked_add(upnl))
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        }
        i64::try_from(total).map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))
    }

    #[inline]
    fn fused_bar_metrics(
        &self,
        symbols: &[PreparedSymbol],
        bar_idx: usize,
    ) -> Result<(i64, i64, i64), PmSimError> {
        let mut total_eq = i128::from(self.usdt);
        let mut adj_eq = total_eq;
        let mut maint = self.cm_borrow_maint_margin()?;

        for (k, pos) in self.positions.iter().enumerate() {
            if !pos.is_open() {
                continue;
            }
            let sym = &symbols[k];
            let spot_px = sym.spot_close[bar_idx];
            let perp_px = sym.mark_close[bar_idx];

            let spot_notl = i128::from(pos.spot_qty) * i128::from(spot_px);
            let spot_val = div_floor_scale(spot_notl);
            let adj_spot_scaled = spot_notl
                .checked_mul(sym.collateral_ratio_bps)
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            let adj_spot_val = div_floor_scale_bps_nonneg(adj_spot_scaled as u128);

            let perp_notl = i128::from(pos.perp_short_qty) * i128::from(perp_px);
            let upnl_scaled = pos
                .perp_entry_cost_scaled
                .checked_sub(perp_notl)
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            let upnl = div_floor_scale(upnl_scaled);
            let mm_scaled = perp_notl
                .checked_mul(sym.maint_margin_bps)
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            let mm =
                div_ceil_scale_bps_nonneg(mm_scaled as u128).map_err(PmAccountingError::from)?;

            total_eq = total_eq
                .checked_add(spot_val)
                .and_then(|t| t.checked_add(upnl))
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            adj_eq = adj_eq
                .checked_add(adj_spot_val)
                .and_then(|t| t.checked_add(upnl))
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
            maint = maint
                .checked_add(mm)
                .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        }

        Ok((
            i64::try_from(total_eq)
                .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?,
            i64::try_from(adj_eq)
                .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?,
            i64::try_from(maint)
                .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?,
        ))
    }

    #[inline]
    fn cm_borrow_maint_margin(&self) -> Result<i128, PmSimError> {
        if self.cm_usdt >= 0 {
            return Ok(0);
        }
        let cm_debt = i128::from(self.cm_usdt)
            .checked_neg()
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        let scaled = cm_debt
            .checked_mul(i128::from(CM_BORROW_MAINT_MARGIN_BPS))
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
        Ok(round_against_trader(scaled, BPS, true)?)
    }

    fn to_account_state(&self, symbols: &[PreparedSymbol]) -> Result<PmAccountState, PmSimError> {
        let mut positions = BTreeMap::new();
        for (sym, pos) in symbols.iter().zip(self.positions.iter()) {
            positions.insert(
                sym.perp_symbol.clone(),
                PmPosition {
                    spot_qty: Qty::from_ticks(pos.spot_qty)
                        .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?,
                    perp_short_qty: Qty::from_ticks(pos.perp_short_qty)
                        .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?,
                    perp_entry_cost_scaled: pos.perp_entry_cost_scaled,
                    funding_net: Cash(pos.accrued_funding),
                    fees_paid: Cash(pos.accrued_fees),
                },
            );
        }
        Ok(PmAccountState {
            usdt_balance: Cash(self.usdt),
            cm_usdt_balance: Cash(self.cm_usdt),
            um_usdt_balance: Cash(self.um_usdt),
            positions,
            interest_paid: Cash(self.interest_paid),
            realized_perp: Cash(self.realized_perp),
        })
    }
}

struct FastRisk {
    peak: i64,
    max_dd_bps: i64,
    min_mmr: Option<u64>,
    rail: Rail,
}

impl FastRisk {
    fn new(initial_usdt: i64) -> Self {
        Self {
            peak: initial_usdt.max(0),
            max_dd_bps: 0,
            min_mmr: None,
            rail: Rail::Normal,
        }
    }

    #[inline]
    fn sample(&mut self, equity: i64, mmr: PmMmr) -> Result<Rail, PmSimError> {
        if equity > self.peak {
            self.peak = equity;
        }
        let dd = if self.peak > 0 && equity < self.peak {
            let num = (i128::from(self.peak) - i128::from(equity)) * 10_000;
            fit(round_against_trader(num, i128::from(self.peak), true)?)?
        } else {
            0
        };
        if dd > self.max_dd_bps {
            self.max_dd_bps = dd;
        }
        let mmr_bps = match mmr {
            PmMmr::RatioBps(bps) => {
                self.min_mmr = Some(self.min_mmr.map_or(bps, |m| m.min(bps)));
                bps
            }
            PmMmr::NoMarginRequired => u64::MAX,
        };
        if self.rail == Rail::Unwind || dd >= i64::from(DD_UNWIND_BPS) || mmr_bps <= MMR_UNWIND_BPS
        {
            self.rail = Rail::Unwind;
        } else if self.rail == Rail::HaltNew
            || dd >= i64::from(DD_HALT_BPS)
            || mmr_bps <= MMR_HALT_BPS
        {
            self.rail = Rail::HaltNew;
        }
        Ok(self.rail)
    }
}

struct FastSim<'a> {
    tape: &'a PreparedPmTape,
    cfg: &'a PmSimConfig,
    start_idx: usize,
    ledger: DenseLedger,
    last_spot_marks: Vec<i64>,
    last_perp_marks: Vec<i64>,
    states: Vec<LegState>,
    pending_hedges: usize,
    pending_makers: usize,
    funding_ptr: usize,
    unseen: Vec<(i64, i64)>,
    entrants_buf: Vec<(usize, Option<UtcMicros>)>,
    risk: FastRisk,
    liquidated: bool,
    days: Vec<super::PmDay>,
    day: Option<super::PmDay>,
    equity: Cash,
    n_entries: u64,
    n_exits: u64,
    n_timeouts: u64,
    decisions: Vec<PmDecision>,
    fills: Vec<PmFill>,
}

impl<'a> FastSim<'a> {
    fn new(
        tape: &'a PreparedPmTape,
        cfg: &'a PmSimConfig,
        start_idx: usize,
    ) -> Result<Self, PmSimError> {
        let n_sym = tape.symbols.len();
        let ledger =
            DenseLedger::new(cfg.initial_usdt, n_sym, cfg.costs.negative_usdt_hourly_rate)?;
        let mut last_spot_marks = Vec::with_capacity(n_sym);
        let mut last_perp_marks = Vec::with_capacity(n_sym);
        for sym in &tape.symbols {
            if start_idx == 0 {
                last_spot_marks.push(sym.spot_open[0]);
                last_perp_marks.push(sym.mark_open[0]);
            } else {
                last_spot_marks.push(sym.spot_close[start_idx - 1]);
                last_perp_marks.push(sym.mark_close[start_idx - 1]);
            }
        }
        let funding_ptr = tape
            .funding_events
            .partition_point(|ev| ev.bar_idx < start_idx);
        Ok(Self {
            tape,
            cfg,
            start_idx,
            ledger,
            last_spot_marks,
            last_perp_marks,
            states: vec![
                LegState::Flat {
                    last_exit_settlement: None,
                };
                n_sym
            ],
            pending_hedges: 0,
            pending_makers: 0,
            funding_ptr,
            unseen: Vec::new(),
            entrants_buf: Vec::with_capacity(n_sym),
            risk: FastRisk::new(cfg.initial_usdt.0),
            liquidated: false,
            days: Vec::with_capacity(tape.day_low_funding.len()),
            day: None,
            equity: cfg.initial_usdt,
            n_entries: 0,
            n_exits: 0,
            n_timeouts: 0,
            decisions: Vec::new(),
            fills: Vec::new(),
        })
    }

    fn run(&mut self) -> Result<(), PmSimError> {
        let n = self.tape.n_bars;
        let mut i = self.start_idx;
        while i < n {
            if self.liquidated && self.day.is_some() && self.unseen.is_empty() {
                let open_us = self.tape.open_times[i];
                let day_rem = (DAY_US - open_us.rem_euclid(DAY_US)) / MINUTE_US;
                let day_end = (i + usize::try_from(day_rem).map_err(|_| PmSimError::Overflow)? - 1)
                    .min(n - 1);
                while self.funding_ptr < self.tape.funding_events.len()
                    && self.tape.funding_events[self.funding_ptr].bar_idx <= day_end
                {
                    self.funding_ptr += 1;
                }
                let day_end_next = self.tape.open_times[day_end]
                    .checked_add(MINUTE_US)
                    .ok_or(PmSimError::Overflow)?;
                if day_end == n - 1 && day_end_next.rem_euclid(DAY_US) != 0 {
                    self.update_last_marks(day_end);
                    break;
                }
                self.step_full(day_end)?;
                i = day_end + 1;
                continue;
            }

            if self.day.is_some()
                && self.pending_hedges == 0
                && self.pending_makers == 0
                && self.unseen.is_empty()
                && !self.liquidated
            {
                let open_us = self.tape.open_times[i];
                let next_event = self.next_event_bar(i, open_us)?;
                if i < next_event {
                    if self.ledger.open_count == 0 {
                        let last_skipped = next_event - 1;
                        self.update_last_marks(last_skipped);
                        i = next_event;
                        continue;
                    } else {
                        let stopped_at = self.scan_constant_positions(i, next_event)?;
                        i = stopped_at;
                        continue;
                    }
                }
            }

            self.step_full(i)?;
            i += 1;
        }
        Ok(())
    }

    #[inline]
    fn next_event_bar(&self, i: usize, open_us: i64) -> Result<usize, PmSimError> {
        let rem_hour = open_us.rem_euclid(HOUR_US);
        if i > 0 && rem_hour == 0 {
            return Ok(i);
        }
        let rem_day = open_us.rem_euclid(DAY_US);
        let next_min = open_us.checked_add(MINUTE_US).ok_or(PmSimError::Overflow)?;
        if rem_day == 0 || next_min.rem_euclid(DAY_US) == 0 {
            return Ok(i);
        }
        let next_hour_delta =
            usize::try_from((HOUR_US - rem_hour) / MINUTE_US).map_err(|_| PmSimError::Overflow)?;
        let next_day_end_delta = usize::try_from((DAY_US - rem_day) / MINUTE_US - 1)
            .map_err(|_| PmSimError::Overflow)?;
        let mut next = (i + next_hour_delta)
            .min(i + next_day_end_delta)
            .min(self.tape.n_bars);
        if let Some(ev) = self.tape.funding_events.get(self.funding_ptr) {
            next = next.min(ev.bar_idx);
        }
        Ok(next)
    }

    #[inline]
    fn update_last_marks(&mut self, bar_idx: usize) {
        for (k, sym) in self.tape.symbols.iter().enumerate() {
            self.last_spot_marks[k] = sym.spot_close[bar_idx];
            self.last_perp_marks[k] = sym.mark_close[bar_idx];
        }
    }

    fn scan_constant_positions(&mut self, start: usize, end: usize) -> Result<usize, PmSimError> {
        struct ActiveLeg<'b> {
            spot_qty: i128,
            perp_qty: i128,
            entry_cost: i128,
            cr_bps: i128,
            mm_bps: i128,
            spot_close: &'b [i64],
            mark_close: &'b [i64],
        }

        let symbols = &self.tape.symbols;
        let mut active: Vec<ActiveLeg<'_>> = Vec::with_capacity(self.ledger.open_count);
        for (k, pos) in self.ledger.positions.iter().enumerate() {
            if !pos.is_open() {
                continue;
            }
            let sym = &symbols[k];
            active.push(ActiveLeg {
                spot_qty: i128::from(pos.spot_qty),
                perp_qty: i128::from(pos.perp_short_qty),
                entry_cost: pos.perp_entry_cost_scaled,
                cr_bps: sym.collateral_ratio_bps,
                mm_bps: sym.maint_margin_bps,
                spot_close: &sym.spot_close[start..end],
                mark_close: &sym.mark_close[start..end],
            });
        }

        let base_usdt = i128::from(self.ledger.usdt);
        let base_cm_mm = self.ledger.cm_borrow_maint_margin()?;
        let mut peak = self.risk.peak;
        let mut max_dd_bps = self.risk.max_dd_bps;
        let mut dd_trigger_num = i128::from(max_dd_bps) * i128::from(peak);
        let mut min_mmr = self.risk.min_mmr;
        let mut rail = self.risk.rail;
        let mut last_equity = self.equity.0;
        let len = end - start;

        if let Some(day) = self.day.as_mut() {
            day.exposed = true;
        }

        for offset in 0..len {
            let mut total_eq = base_usdt;
            let mut adj_eq = base_usdt;
            let mut maint = base_cm_mm;

            for leg in &active {
                let spot_px = leg.spot_close[offset];
                let perp_px = leg.mark_close[offset];

                if leg.spot_qty != 0 {
                    let spot_notl = leg.spot_qty * i128::from(spot_px);
                    let spot_val = div_floor_scale(spot_notl);
                    let adj_spot_scaled = spot_notl
                        .checked_mul(leg.cr_bps)
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                    let adj_spot_val = div_floor_scale_bps_nonneg(adj_spot_scaled as u128);
                    total_eq = total_eq
                        .checked_add(spot_val)
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                    adj_eq = adj_eq
                        .checked_add(adj_spot_val)
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                }

                if leg.perp_qty != 0 {
                    let perp_notl = leg.perp_qty * i128::from(perp_px);
                    let upnl_scaled = leg
                        .entry_cost
                        .checked_sub(perp_notl)
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                    let upnl = div_floor_scale(upnl_scaled);
                    let mm_scaled = perp_notl
                        .checked_mul(leg.mm_bps)
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                    let mm = div_ceil_scale_bps_nonneg(mm_scaled as u128)
                        .map_err(PmAccountingError::from)?;
                    total_eq = total_eq
                        .checked_add(upnl)
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                    adj_eq = adj_eq
                        .checked_add(upnl)
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                    maint = maint
                        .checked_add(mm)
                        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
                }
            }

            let eq = i64::try_from(total_eq)
                .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?;
            let adj = i64::try_from(adj_eq)
                .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?;
            let maint_i64 = i64::try_from(maint)
                .map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))?;
            last_equity = eq;

            if eq > peak {
                peak = eq;
                dd_trigger_num = i128::from(max_dd_bps) * i128::from(peak);
            } else if peak > 0 && eq < peak {
                let num = (i128::from(peak) - i128::from(eq)) * 10_000;
                if num > dd_trigger_num {
                    let dd = fit(round_against_trader(num, i128::from(peak), true)?)?;
                    max_dd_bps = dd;
                    dd_trigger_num = i128::from(max_dd_bps) * i128::from(peak);
                    if dd >= i64::from(DD_UNWIND_BPS) {
                        rail = Rail::Unwind;
                    } else if rail == Rail::Normal && dd >= i64::from(DD_HALT_BPS) {
                        rail = Rail::HaltNew;
                    }
                }
            }

            let mut liq_breach = eq <= 0;
            if maint_i64 == 0 {
                if adj < 0 {
                    min_mmr = Some(0);
                    rail = Rail::Unwind;
                    liq_breach = true;
                }
            } else {
                let adj_lhs = i128::from(adj.max(0)) * 10_000;
                let need_mmr_div = match min_mmr {
                    None => true,
                    Some(best) => i128::from(maint_i64)
                        .checked_mul(i128::from(best))
                        .is_none_or(|rhs| adj_lhs < rhs),
                };
                if need_mmr_div {
                    let bps = u64::try_from(adj_lhs / i128::from(maint_i64))
                        .map_err(|_| PmSimError::Overflow)?;
                    min_mmr = Some(min_mmr.map_or(bps, |m| m.min(bps)));
                    if bps <= MMR_UNWIND_BPS {
                        rail = Rail::Unwind;
                    } else if rail == Rail::Normal && bps <= MMR_HALT_BPS {
                        rail = Rail::HaltNew;
                    }
                    if bps <= MMR_LIQUIDATION_BPS {
                        liq_breach = true;
                    }
                }
            }

            if liq_breach {
                let j = start + offset;
                self.risk.peak = peak;
                self.risk.max_dd_bps = max_dd_bps;
                self.risk.min_mmr = min_mmr;
                self.risk.rail = rail;
                self.update_last_marks(j);
                let avail = UtcMicros::from_micros(self.tape.bar_available[j]);
                self.liquidate_all(j, avail)?;
                let (post_eq, post_adj, post_maint) = self.ledger.fused_bar_metrics(symbols, j)?;
                let post_mmr = compute_mmr(post_adj, post_maint)?;
                self.risk.sample(post_eq, post_mmr)?;
                self.equity = Cash(post_eq);
                if let Some(day) = self.day.as_mut() {
                    day.equity_end = self.equity;
                }
                return Ok(j + 1);
            }
        }

        self.risk.peak = peak;
        self.risk.max_dd_bps = max_dd_bps;
        self.risk.min_mmr = min_mmr;
        self.risk.rail = rail;
        self.update_last_marks(end - 1);
        self.equity = Cash(last_equity);
        if let Some(day) = self.day.as_mut() {
            day.equity_end = self.equity;
        }
        Ok(end)
    }

    fn step_full(&mut self, i: usize) -> Result<(), PmSimError> {
        let open_us = self.tape.open_times[i];
        let open = UtcMicros::from_micros(open_us);
        let hour_key = i > 0 && open_us.rem_euclid(HOUR_US) == 0;
        if hour_key && !self.liquidated {
            self.ledger.accrue_subwallet_interest_1h(
                &self.last_perp_marks,
                self.cfg.costs.um_free_threshold,
                self.cfg.costs.interest_basis,
            )?;
            self.ledger.auto_repay_subwallets()?;
        }
        self.settle_funding(i)?;
        if !self.liquidated && self.pending_hedges > 0 {
            self.fill_hedges(i, open)?;
        }
        if self.day.is_none() || open_us.rem_euclid(DAY_US) == 0 {
            self.day = Some(super::PmDay {
                start: open,
                equity_end: self.equity,
                exposed: false,
                low_funding: self.tape.low_funding_at(open_us)?,
            });
        }
        if hour_key && !self.liquidated {
            self.decide(
                i,
                UtcMicros::from_micros(
                    open_us
                        .checked_add(DECISION_OFFSET_US)
                        .ok_or(PmSimError::Overflow)?,
                ),
            )?;
        }
        if !self.liquidated && self.pending_makers > 0 {
            self.work_maker_orders(i)?;
        }
        self.sample(i, open_us)
    }

    fn settle_funding(&mut self, i: usize) -> Result<(), PmSimError> {
        while let Some(&ev) = self.tape.funding_events.get(self.funding_ptr) {
            if ev.bar_idx > i {
                break;
            }
            let sym = &self.tape.symbols[ev.sym_idx];
            let stamp = &sym.funding[ev.stamp_idx];
            let mark_open = sym.mark_open[i];
            let credit = match sym.dividend_withholding_bps {
                Some(withholding_bps) if is_special_dividend(stamp) => self
                    .ledger
                    .apply_special_dividend(ev.sym_idx, mark_open, stamp.rate, withholding_bps)?,
                _ => self
                    .ledger
                    .apply_funding(ev.sym_idx, mark_open, stamp.rate)?,
            };
            if credit != 0 {
                self.unseen.push((stamp.available.micros(), credit));
            }
            self.funding_ptr += 1;
        }
        Ok(())
    }

    fn fill_hedges(&mut self, i: usize, open: UtcMicros) -> Result<(), PmSimError> {
        for (k, sym) in self.tape.symbols.iter().enumerate() {
            let (side, qty, next) = match self.states[k] {
                LegState::EntryHedge { qty } => (Side::Buy, qty, LegState::Held { since: open }),
                LegState::ExitHedge { qty, settlement } => (
                    Side::Sell,
                    qty,
                    LegState::Flat {
                        last_exit_settlement: settlement,
                    },
                ),
                _ => continue,
            };
            let spot_open =
                Price::from_ticks(sym.spot_open[i]).map_err(|_| PmSimError::Overflow)?;
            let price = slipped_price(spot_open, self.cfg.costs.taker_slippage, side)?;
            let fill_fee = fee(qty, price, self.cfg.costs.spot_taker_fee)?;
            self.ledger.apply_spot_fill(k, side, qty, price, fill_fee)?;
            self.fills.push(PmFill {
                ts: open,
                symbol: sym.spot_symbol.clone(),
                leg: PmLeg::Spot,
                side,
                qty,
                price,
                fee: fill_fee,
            });
            match side {
                Side::Buy => self.n_entries += 1,
                Side::Sell => self.n_exits += 1,
            }
            self.states[k] = next;
            self.pending_hedges -= 1;
        }
        Ok(())
    }

    fn decide(&mut self, i: usize, at: UtcMicros) -> Result<(), PmSimError> {
        let strategy = self.cfg.strategy;
        let rail = self.risk.rail;
        let window = strategy.window_us();
        let cap = strategy.negative_exit_persistence;
        self.entrants_buf.clear();

        for (k, sym) in self.tape.symbols.iter().enumerate() {
            let signal = fast_funding_signal(sym, at, window, cap, strategy.exit_predicate)?;
            match self.states[k] {
                LegState::Held { since } => {
                    let reason = if rail == Rail::Unwind {
                        ExitReason::RiskRail
                    } else if exit_due(&strategy, &signal, since, at) {
                        ExitReason::Funding
                    } else {
                        continue;
                    };
                    let qty = Qty::from_ticks(self.ledger.positions[k].perp_short_qty)
                        .map_err(|_| PmSimError::Overflow)?;
                    let prev_close = Price::from_ticks(sym.perp_close[i - 1])
                        .map_err(|_| PmSimError::Overflow)?;
                    let limit =
                        quantize_maker_price(prev_close, sym.rule.perp_tick_size, Side::Buy)?;
                    let order = self.make_order(at, Side::Buy, qty, limit)?;
                    self.states[k] = LegState::Exiting {
                        order,
                        since,
                        settlement: signal.latest.map(|stamp| stamp.funding_time),
                    };
                    self.pending_makers += 1;
                    self.decisions.push(PmDecision {
                        ts: at,
                        symbol: sym.perp_symbol.clone(),
                        action: PmAction::Exit {
                            qty,
                            limit: order.limit,
                            reason,
                        },
                    });
                }
                LegState::Flat {
                    last_exit_settlement,
                } if rail == Rail::Normal
                    && entry_eligible(&strategy, &signal, last_exit_settlement)
                    && basis_bps(
                        Price::from_ticks(sym.perp_close[i - 1])
                            .map_err(|_| PmSimError::Overflow)?,
                        Price::from_ticks(sym.spot_close[i - 1])
                            .map_err(|_| PmSimError::Overflow)?,
                    )
                    .saturating_sub(self.cfg.costs.entry_basis_spread_bps)
                        >= strategy.min_entry_basis_bps =>
                {
                    self.entrants_buf.push((k, last_exit_settlement));
                }
                _ => {}
            }
        }
        if self.entrants_buf.is_empty() {
            return Ok(());
        }
        let n_new = u32::try_from(self.entrants_buf.len()).map_err(|_| PmSimError::Overflow)?;
        let n_universe =
            u32::try_from(self.tape.symbols.len().max(1)).map_err(|_| PmSimError::Overflow)?;
        let unseen = self.unseen_credit(at.micros())?;
        let raw_equity = self
            .ledger
            .total_equity_from_marks(&self.last_spot_marks, &self.last_perp_marks)?;
        let equity = Cash(sub(raw_equity, unseen)?);
        let usdt = Cash(sub(self.ledger.usdt, unseen)?);
        let notional = target_notional(&strategy, equity, usdt, n_universe, n_new)?;
        for idx in 0..self.entrants_buf.len() {
            let (k, last_exit_settlement) = self.entrants_buf[idx];
            let sym = &self.tape.symbols[k];
            let prev_close =
                Price::from_ticks(sym.perp_close[i - 1]).map_err(|_| PmSimError::Overflow)?;
            let limit = quantize_maker_price(prev_close, sym.rule.perp_tick_size, Side::Sell)?;
            let prev_mark =
                Price::from_ticks(sym.mark_close[i - 1]).map_err(|_| PmSimError::Overflow)?;
            let Some(qty) = entry_qty(notional, limit, prev_mark, &sym.rule)? else {
                continue;
            };
            let order = self.make_order(at, Side::Sell, qty, limit)?;
            self.states[k] = LegState::Entering {
                order,
                last_exit_settlement,
            };
            self.pending_makers += 1;
            self.decisions.push(PmDecision {
                ts: at,
                symbol: sym.perp_symbol.clone(),
                action: PmAction::Enter { qty, limit },
            });
        }
        Ok(())
    }

    fn make_order(
        &self,
        at: UtcMicros,
        side: Side,
        qty: Qty,
        limit: Price,
    ) -> Result<MakerOrder, PmSimError> {
        let timeout =
            i64::try_from(self.cfg.strategy.maker_timeout_us).map_err(|_| PmSimError::Overflow)?;
        let placed_us = at.micros();
        let deadline_us = placed_us.checked_add(timeout).ok_or(PmSimError::Overflow)?;
        Ok(MakerOrder {
            side,
            qty,
            limit,
            placed_us,
            deadline_us,
        })
    }

    fn work_maker_orders(&mut self, i: usize) -> Result<(), PmSimError> {
        let open_us = self.tape.open_times[i];
        for (k, sym) in self.tape.symbols.iter().enumerate() {
            let (order, on_timeout) = match self.states[k] {
                LegState::Entering {
                    order,
                    last_exit_settlement,
                } => (
                    order,
                    LegState::Flat {
                        last_exit_settlement,
                    },
                ),
                LegState::Exiting { order, since, .. } => (order, LegState::Held { since }),
                _ => continue,
            };
            if order.placed_us > open_us {
                continue;
            }
            let bar_avail = sym.perp_available[i];
            if bar_avail > order.deadline_us {
                self.n_timeouts += 1;
                self.states[k] = on_timeout;
                self.pending_makers -= 1;
                continue;
            }
            if sym.perp_tradable[i] == 0 {
                continue;
            }
            let through = match order.side {
                Side::Sell => sym.perp_high[i] > order.limit.ticks(),
                Side::Buy => sym.perp_low[i] < order.limit.ticks(),
            };
            if !through {
                continue;
            }
            let fill_fee = fee(order.qty, order.limit, self.cfg.costs.perp_maker_fee)?;
            self.ledger
                .apply_perp_fill(k, order.side, order.qty, order.limit, fill_fee)?;
            self.fills.push(PmFill {
                ts: UtcMicros::from_micros(bar_avail),
                symbol: sym.perp_symbol.clone(),
                leg: PmLeg::Perp,
                side: order.side,
                qty: order.qty,
                price: order.limit,
                fee: fill_fee,
            });
            self.pending_makers -= 1;
            self.pending_hedges += 1;
            self.states[k] = match self.states[k] {
                LegState::Exiting { settlement, .. } => {
                    let spot = Qty::from_ticks(self.ledger.positions[k].spot_qty)
                        .map_err(|_| PmSimError::Overflow)?;
                    LegState::ExitHedge {
                        qty: spot,
                        settlement,
                    }
                }
                _ => LegState::EntryHedge { qty: order.qty },
            };
        }
        Ok(())
    }

    fn cancel_entering_makers(&mut self) {
        if self.pending_makers == 0 {
            return;
        }
        for state in &mut self.states {
            if let LegState::Entering {
                last_exit_settlement,
                ..
            } = *state
            {
                *state = LegState::Flat {
                    last_exit_settlement,
                };
                self.pending_makers -= 1;
            }
        }
    }

    fn liquidate_all(&mut self, i: usize, ts: UtcMicros) -> Result<(), PmSimError> {
        for (k, sym) in self.tape.symbols.iter().enumerate() {
            let pos = self.ledger.positions[k];
            if pos.perp_short_qty > 0 {
                let qty = Qty::from_ticks(pos.perp_short_qty).map_err(|_| PmSimError::Overflow)?;
                let close =
                    Price::from_ticks(sym.perp_close[i]).map_err(|_| PmSimError::Overflow)?;
                let price = slipped_price(close, self.cfg.costs.taker_slippage, Side::Buy)?;
                let fill_fee = fee(qty, price, self.cfg.costs.spot_taker_fee)?;
                self.ledger
                    .apply_perp_fill(k, Side::Buy, qty, price, fill_fee)?;
                self.fills.push(PmFill {
                    ts,
                    symbol: sym.perp_symbol.clone(),
                    leg: PmLeg::Perp,
                    side: Side::Buy,
                    qty,
                    price,
                    fee: fill_fee,
                });
            }
            if pos.spot_qty > 0 {
                let qty = Qty::from_ticks(pos.spot_qty).map_err(|_| PmSimError::Overflow)?;
                let close =
                    Price::from_ticks(sym.spot_close[i]).map_err(|_| PmSimError::Overflow)?;
                let price = slipped_price(close, self.cfg.costs.taker_slippage, Side::Sell)?;
                let fill_fee = fee(qty, price, self.cfg.costs.spot_taker_fee)?;
                self.ledger
                    .apply_spot_fill(k, Side::Sell, qty, price, fill_fee)?;
                self.fills.push(PmFill {
                    ts,
                    symbol: sym.spot_symbol.clone(),
                    leg: PmLeg::Spot,
                    side: Side::Sell,
                    qty,
                    price,
                    fee: fill_fee,
                });
                self.n_exits += 1;
            }
            self.states[k] = LegState::Flat {
                last_exit_settlement: None,
            };
        }
        self.pending_hedges = 0;
        self.pending_makers = 0;
        self.liquidated = true;
        self.risk.rail = Rail::Unwind;
        Ok(())
    }

    fn sample(&mut self, i: usize, open_us: i64) -> Result<(), PmSimError> {
        self.update_last_marks(i);
        let (eq, adj, maint) = self.ledger.fused_bar_metrics(&self.tape.symbols, i)?;
        self.equity = Cash(eq);
        let available_us = self.tape.bar_available[i];
        let unseen = self.unseen_credit(available_us)?;
        let seen_equity = sub(eq, unseen)?;
        let seen_adj = i128::from(adj) - i128::from(unseen);
        let mmr = compute_mmr_i128(seen_adj, maint)?;
        let rail = self.risk.sample(seen_equity, mmr)?;
        if !self.liquidated {
            if rail != Rail::Normal {
                self.cancel_entering_makers();
            }
            let liq_breach = seen_equity <= 0
                || matches!(mmr, PmMmr::RatioBps(bps) if bps <= MMR_LIQUIDATION_BPS);
            if liq_breach {
                self.liquidate_all(i, UtcMicros::from_micros(available_us))?;
                let (post_eq, post_adj, post_maint) =
                    self.ledger.fused_bar_metrics(&self.tape.symbols, i)?;
                self.equity = Cash(post_eq);
                let post_seen_eq = sub(post_eq, unseen)?;
                let post_mmr =
                    compute_mmr_i128(i128::from(post_adj) - i128::from(unseen), post_maint)?;
                self.risk.sample(post_seen_eq, post_mmr)?;
            }
        }
        let exposed = self.ledger.open_count > 0;
        if let Some(day) = self.day.as_mut() {
            day.exposed |= exposed;
            day.equity_end = self.equity;
        }
        if open_us
            .checked_add(MINUTE_US)
            .ok_or(PmSimError::Overflow)?
            .rem_euclid(DAY_US)
            == 0
        {
            self.days.extend(self.day.take());
        }
        Ok(())
    }

    #[inline]
    fn unseen_credit(&mut self, at_us: i64) -> Result<i64, PmSimError> {
        if self.unseen.is_empty() {
            return Ok(0);
        }
        self.unseen.retain(|(available, _)| *available > at_us);
        let mut total = 0i64;
        for (_, credit) in &self.unseen {
            total = total.checked_add(*credit).ok_or(PmSimError::Overflow)?;
        }
        Ok(total)
    }

    fn finish(mut self) -> Result<PmSimOutput, PmSimError> {
        if self.pending_hedges > 0 {
            for (k, state) in self.states.iter().enumerate() {
                if matches!(
                    state,
                    LegState::EntryHedge { .. } | LegState::ExitHedge { .. }
                ) {
                    return Err(PmSimError::HedgeUnavailable(
                        self.tape.symbols[k].perp_symbol.clone(),
                    ));
                }
            }
        }
        self.days.extend(self.day.take());
        let account = self.ledger.to_account_state(&self.tape.symbols)?;
        Ok(PmSimOutput {
            strategy: self.cfg.strategy,
            initial_usdt: self.cfg.initial_usdt,
            final_equity: self.equity,
            days: self.days,
            min_uni_mmr_bps: self.risk.min_mmr,
            max_minute_drawdown_bps: self.risk.max_dd_bps,
            n_entries: self.n_entries,
            n_exits: self.n_exits,
            n_maker_timeouts: self.n_timeouts,
            decisions: self.decisions,
            fills: self.fills,
            account,
        })
    }
}

fn compute_basket_low_funding(
    symbols: &[PreparedSymbol],
    at: UtcMicros,
) -> Result<bool, PmSimError> {
    let has_core = symbols
        .iter()
        .any(|sym| CORE_SYMBOLS.contains(&sym.perp_symbol.as_str()));
    let mut medians = Vec::with_capacity(symbols.len());
    for sym in symbols {
        if has_core && !CORE_SYMBOLS.contains(&sym.perp_symbol.as_str()) {
            continue;
        }
        if let Some(median) =
            median_annualized_funding_ticks(&sym.funding, at, LOW_FUNDING_WINDOW_US)?
        {
            medians.push(median);
        }
    }
    match median_i128(&mut medians) {
        Some(basket_median) => Ok(basket_median < LOW_FUNDING_THRESHOLD_APR_TICKS),
        None => Ok(false),
    }
}

fn fast_funding_signal(
    sym: &PreparedSymbol,
    decision: UtcMicros,
    window_us: i64,
    cap: u32,
    predicate: FundingExitPredicate,
) -> Result<FundingSignal, PmSimError> {
    if sym.has_extreme_rate {
        return funding_signal(&sym.funding, decision, window_us, cap, predicate);
    }
    let stamps = &sym.funding;
    let avail_end = stamps.partition_point(|s| s.available <= decision);
    let causal_end = stamps[..avail_end].partition_point(|s| s.funding_time <= decision);
    let seen = &stamps[..causal_end];
    let from = decision
        .micros()
        .checked_sub(window_us)
        .ok_or(PmSimError::Overflow)?;
    let start = seen.partition_point(|s| s.funding_time.micros() < from);
    let sum_i128 = sym.regular_funding_prefix[causal_end] - sym.regular_funding_prefix[start];
    let sum = i64::try_from(sum_i128).map_err(|_| PmSimError::Overflow)?;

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

#[inline]
fn compute_mmr(adjusted_equity: i64, margin: i64) -> Result<PmMmr, PmSimError> {
    compute_mmr_i128(i128::from(adjusted_equity), margin)
}

#[inline]
fn compute_mmr_i128(adjusted_equity: i128, margin: i64) -> Result<PmMmr, PmSimError> {
    if margin == 0 {
        return if adjusted_equity < 0 {
            Ok(PmMmr::RatioBps(0))
        } else {
            Ok(PmMmr::NoMarginRequired)
        };
    }
    let ratio = adjusted_equity.max(0) * 10_000 / i128::from(margin);
    u64::try_from(ratio)
        .map(PmMmr::RatioBps)
        .map_err(|_| PmSimError::Overflow)
}

#[inline]
fn div_floor_i128(num: i128, den: i128) -> Result<i128, PmSimError> {
    if den <= 0 {
        return Err(PmSimError::Accounting(PmAccountingError::Overflow));
    }
    let quot = num / den;
    let rem = num % den;
    if rem != 0 && num < 0 {
        quot.checked_sub(1)
            .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))
    } else {
        Ok(quot)
    }
}

#[inline]
fn proportional(value: i128, part: i64, whole: i64) -> Result<i128, PmSimError> {
    if whole <= 0 || value < 0 || part < 0 {
        return Err(PmSimError::Accounting(PmAccountingError::Overflow));
    }
    let (part, whole) = (i128::from(part), i128::from(whole));
    (value / whole)
        .checked_mul(part)
        .and_then(|a| (value % whole).checked_mul(part).map(|r| (a, r)))
        .and_then(|(a, r)| a.checked_add(r / whole))
        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))
}

#[inline]
fn funding_credit_ticks(
    short_qty: i64,
    mark_ticks: i64,
    rate_ticks: i64,
) -> Result<i64, PmSimError> {
    let position = i128::from(short_qty)
        .checked_neg()
        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
    let product = position
        .checked_mul(i128::from(mark_ticks))
        .and_then(|v| v.checked_mul(i128::from(rate_ticks)))
        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
    let num = product
        .checked_neg()
        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
    let pays = num < 0;
    let ticks = round_against_trader(num, SCALE * SCALE, pays)?;
    i64::try_from(ticks).map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))
}

#[inline]
fn interest_1h(start_debt: i128, rate: i128) -> Result<i64, PmSimError> {
    if start_debt <= 0 || rate == 0 {
        return Ok(0);
    }
    let scaled = start_debt
        .checked_mul(rate)
        .ok_or(PmSimError::Accounting(PmAccountingError::Overflow))?;
    let hour = round_against_trader(scaled, SCALE, true)?;
    i64::try_from(hour).map_err(|_| PmSimError::Accounting(PmAccountingError::Overflow))
}

#[inline]
fn fee(qty: Qty, price: Price, rate: Ratio) -> Result<Cash, PmSimError> {
    let num = i128::from(qty.ticks())
        .checked_mul(i128::from(price.ticks()))
        .and_then(|value| value.checked_mul(i128::from(rate.ticks())))
        .ok_or(PmSimError::Overflow)?;
    Ok(Cash(fit(round_against_trader(num, SCALE * SCALE, true)?)?))
}

#[inline]
fn fit(value: i128) -> Result<i64, PmSimError> {
    i64::try_from(value).map_err(|_| PmSimError::Overflow)
}

#[inline]
fn sub(a: i64, b: i64) -> Result<i64, PmSimError> {
    a.checked_sub(b).ok_or(PmSimError::Overflow)
}

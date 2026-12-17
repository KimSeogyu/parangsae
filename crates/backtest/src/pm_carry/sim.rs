//! Minute-stepped multi-symbol Portfolio Margin carry simulator.
//!
//! Each 1m bar `i` runs these steps in order:
//!
//! 1. On an hour key (when not liquidated), accrue one hour of negative-USDT
//!    interest for the just-completed hour, then run Binance PM Auto-Repay to
//!    sweep surplus USDT between Cross Margin and USD-M Futures. Running both
//!    before step 2 ensures neither leaks unseen funding from `open_i` into
//!    step 4 and sub-wallet deficits honestly pay borrow interest before sweep.
//! 2. Settle every funding row with `funding_time <= open_i` on the open
//!    short at the mark open. Cash lands at the settlement, as the venue
//!    credits it. Until the row's `available`, sizing and the risk rail
//!    subtract that credit, so no choice reads a rate it cannot see yet.
//! 3. Fill queued spot hedges as takers at the spot open, slipped against
//!    the trader.
//! 4. On an hour key, decide at `open_i + 1 ms` from bars before `i` and
//!    funding rows visible at that instant.
//! 5. Work resting post-only perp orders placed before `open_i` against bar
//!    `i`: skip filler / zero-volume bars, cancel once the bar ends after the
//!    deadline, otherwise fill at the limit only when the bar trades strictly
//!    through it.
//! 6. Mark equity at the bar close; track sticky drawdown / `uniMMR` rails,
//!    cancel resting entering makers on rail breach, liquidate on insolvency
//!    (`seen_equity <= 0` or `uniMMR <= 1.05x`), and record the day.
//!
//! A fill seen on bar `i` is known at its close, so its hedge waits for the
//! next open and no decision reads a bar that is not yet available.

use parangsae_core::pm_universe::{quantize_maker_price, CarryAssetClass, PmSymbolRule};
use parangsae_core::{Bar, Price, Qty, Ratio, Side, Symbol, UtcMicros, SCALE};
use parangsae_sim::pm_carry::{
    PmAccountState, PmAccountingError, PmCarryLedger, PmInterestBasis, PmMarks, PmMmr, PmPosition,
    PmSymbolSpec,
};
use parangsae_sim::{round_against_trader, Cash};

use super::allocator::{
    entry_eligible, entry_qty, exit_due, funding_signal, is_special_dividend,
    median_annualized_funding_ticks, median_i128, target_notional, PmCarryStrategyConfig, HOUR_US,
    LOW_FUNDING_THRESHOLD_APR_TICKS, LOW_FUNDING_WINDOW_US,
};
use super::math::{
    basis_bps, haircut_collateral_ratio_bps, pm_fee_schedule, slipped_price, DD_HALT_BPS,
    DD_UNWIND_BPS, MMR_HALT_BPS, MMR_LIQUIDATION_BPS, MMR_UNWIND_BPS,
};
use super::PmSimError;
use crate::{FundingStamp, MarkAbsence, HOLDOUT_START_US};

const MINUTE_US: i64 = 60_000_000;
const DAY_US: i64 = 86_400_000_000;
const DECISION_OFFSET_US: i64 = 1_000;
const MAX_MARK_ABSENCE_MINUTES: i64 = 5;
const CORE_SYMBOLS: [&str; 3] = ["BTCUSDT", "ETHUSDT", "SOLUSDT"];
pub const TS_PM2_HOLDOUT_START_US: i64 = 1_793_491_200_000_000;

/// Fees, slippage, and sub-wallet borrow settings.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmCostModel {
    pub perp_maker_fee: Ratio,
    pub spot_taker_fee: Ratio,
    pub taker_slippage: Ratio,
    pub negative_usdt_hourly_rate: Ratio,
    /// Interest-free band on USD-M Futures negative USDT balance.
    pub um_free_threshold: Cash,
    /// Whether UM negative-balance interest uses realized wallet balance only
    /// (Binance PM official rule) or includes unrealized perp PnL (stress bound).
    pub interest_basis: PmInterestBasis,
    /// Optional L1 bid-ask spread deduction (bps, >= 0) subtracted from the
    /// 1m bar-close entry basis to approximate live `(perp_bid - spot_ask)`.
    pub entry_basis_spread_bps: i64,
}

impl PmCostModel {
    /// Prereg section 4 headline: 1.8 bps maker, 7.5 bps taker, 2 bps slippage,
    /// Binance VIP 0 `1,000 USDT` free band, realized wallet basis + Auto-Repay.
    pub const fn headline() -> Self {
        Self {
            perp_maker_fee: Ratio::from_ticks(18_000),
            spot_taker_fee: Ratio::from_ticks(75_000),
            taker_slippage: Ratio::from_ticks(20_000),
            negative_usdt_hourly_rate: Ratio::from_ticks(2_283),
            um_free_threshold: Cash(1_000 * 100_000_000),
            interest_basis: PmInterestBasis::RealizedWalletOnly,
            entry_basis_spread_bps: 0,
        }
    }

    /// Prereg section 4 stress: taker slippage 5 bps, zero UM free threshold,
    /// and unrealized perp PnL included in UM borrow debt.
    pub const fn stress() -> Self {
        let mut costs = Self::headline();
        costs.taker_slippage = Ratio::from_ticks(50_000);
        costs.um_free_threshold = Cash(0);
        costs.interest_basis = PmInterestBasis::IncludeUnrealizedUmPnl;
        costs
    }

    pub const fn with_entry_basis_spread_bps(mut self, entry_basis_spread_bps: i64) -> Self {
        self.entry_basis_spread_bps = entry_basis_spread_bps;
        self
    }

    pub fn validate(&self) -> Result<(), PmSimError> {
        let ok = (0..SCALE).contains(&i128::from(self.perp_maker_fee.ticks()))
            && (0..SCALE).contains(&i128::from(self.spot_taker_fee.ticks()))
            && (0..SCALE).contains(&i128::from(self.taker_slippage.ticks()))
            && (0..SCALE).contains(&i128::from(self.negative_usdt_hourly_rate.ticks()))
            && self.um_free_threshold.0 >= 0
            && self.entry_basis_spread_bps >= 0;
        if ok {
            Ok(())
        } else {
            Err(PmSimError::InvalidConfig)
        }
    }
}

/// One symbol's inputs. Spot and perp share one gap-free 1m grid across every
/// symbol; `mark` may omit minutes covered by a certified short
/// [`MarkAbsence`] in `mark_absences`. `funding` is sorted by `funding_time`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmSymbolTape {
    pub rule: PmSymbolRule,
    pub spot: Vec<Bar>,
    pub perp: Vec<Bar>,
    pub mark: Vec<Bar>,
    pub funding: Vec<FundingStamp>,
    pub mark_absences: Vec<MarkAbsence>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmSimConfig {
    pub strategy: PmCarryStrategyConfig,
    pub costs: PmCostModel,
    pub initial_usdt: Cash,
    /// Optional start of the scored window. Bars before this instant warm up
    /// causal funding history without trading, settling funding, or recording
    /// scored days. `None` scores from the first bar.
    pub score_start: Option<UtcMicros>,
    /// Rows at or after 2025-10-01 are refused unless this is set.
    pub allow_holdout: bool,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PmLeg {
    Spot,
    Perp,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmFill {
    pub ts: UtcMicros,
    pub symbol: Symbol,
    pub leg: PmLeg,
    pub side: Side,
    pub qty: Qty,
    pub price: Price,
    pub fee: Cash,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ExitReason {
    Funding,
    RiskRail,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PmAction {
    Enter {
        qty: Qty,
        limit: Price,
    },
    Exit {
        qty: Qty,
        limit: Price,
        reason: ExitReason,
    },
}

/// One order placed at decision `ts`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmDecision {
    pub ts: UtcMicros,
    pub symbol: Symbol,
    pub action: PmAction,
}

/// One UTC day. `low_funding` is fixed at the day open from visible rows.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmDay {
    pub start: UtcMicros,
    pub equity_end: Cash,
    pub exposed: bool,
    pub low_funding: bool,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmSimOutput {
    pub strategy: PmCarryStrategyConfig,
    pub initial_usdt: Cash,
    pub final_equity: Cash,
    pub days: Vec<PmDay>,
    /// Minute samples as the risk rail sees them: funding cash whose row is
    /// not yet available is left out.
    pub min_uni_mmr_bps: Option<u64>,
    pub max_minute_drawdown_bps: i64,
    pub n_entries: u64,
    pub n_exits: u64,
    pub n_maker_timeouts: u64,
    pub decisions: Vec<PmDecision>,
    pub fills: Vec<PmFill>,
    pub account: PmAccountState,
}

#[derive(Clone, Copy, Debug)]
struct MakerOrder {
    side: Side,
    qty: Qty,
    limit: Price,
    placed: UtcMicros,
    deadline: UtcMicros,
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

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
enum Rail {
    #[default]
    Normal,
    HaltNew,
    /// Latched emergency unwind: once entered, persists for the rest of the run.
    Unwind,
}

#[derive(Debug, Default)]
struct Risk {
    peak: i64,
    max_dd_bps: i64,
    min_mmr: Option<u64>,
    rail: Rail,
}

impl Risk {
    fn new(initial_usdt: i64) -> Self {
        Self {
            peak: initial_usdt.max(0),
            max_dd_bps: 0,
            min_mmr: None,
            rail: Rail::Normal,
        }
    }

    fn sample(&mut self, equity: i64, mmr: PmMmr) -> Result<Rail, PmSimError> {
        self.peak = self.peak.max(equity);
        let dd = if self.peak > 0 && equity < self.peak {
            let num = (i128::from(self.peak) - i128::from(equity)) * 10_000;
            fit(round_against_trader(num, i128::from(self.peak), true)?)?
        } else {
            0
        };
        self.max_dd_bps = self.max_dd_bps.max(dd);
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

    fn rail(&self) -> Rail {
        self.rail
    }
}

#[derive(Clone, Copy, Debug)]
pub(super) struct ResolvedMark {
    pub(super) open: Price,
    pub(super) close: Price,
}

struct Sim<'a> {
    tapes: &'a [PmSymbolTape],
    resolved_marks: Vec<Vec<ResolvedMark>>,
    score_start: UtcMicros,
    cfg: &'a PmSimConfig,
    ledger: PmCarryLedger,
    marks: PmMarks,
    states: Vec<LegState>,
    cursors: Vec<usize>,
    /// `(available, credit)` of settled funding rows not yet visible.
    unseen: Vec<(UtcMicros, i64)>,
    risk: Risk,
    liquidated: bool,
    days: Vec<PmDay>,
    day: Option<PmDay>,
    equity: Cash,
    n_entries: u64,
    n_exits: u64,
    n_timeouts: u64,
    decisions: Vec<PmDecision>,
    fills: Vec<PmFill>,
}

/// Runs the PM carry rule over `tapes`. A technical fault returns an error
/// and no partial output.
pub fn run_pm_carry(tapes: &[PmSymbolTape], cfg: &PmSimConfig) -> Result<PmSimOutput, PmSimError> {
    cfg.strategy.validate()?;
    cfg.costs.validate()?;
    let (n, resolved_marks) = check_tapes(tapes, cfg)?;
    let mut sim = Sim::new(tapes, resolved_marks, cfg)?;
    for i in 0..n {
        sim.step(i)?;
    }
    sim.finish()
}

fn check_tapes(
    tapes: &[PmSymbolTape],
    cfg: &PmSimConfig,
) -> Result<(usize, Vec<Vec<ResolvedMark>>), PmSimError> {
    let first = tapes.first().ok_or(PmSimError::EmptyTape)?;
    let n = first.perp.len();
    if n == 0 || first.perp[0].open_time.micros().rem_euclid(MINUTE_US) != 0 {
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
            pair[0].funding_time < pair[1].funding_time && pair[0].available <= pair[1].available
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
    for i in 1..n {
        let at = first.perp[i].open_time;
        let expected = add_us(first.perp[i - 1].open_time, MINUTE_US)?;
        if at != expected {
            return Err(PmSimError::Gap { at });
        }
    }
    if let Some(score_start) = cfg.score_start {
        let first_open = first.perp[0].open_time;
        let last_open = first.perp[n - 1].open_time;
        if score_start < first_open
            || score_start > last_open
            || score_start.micros().rem_euclid(MINUTE_US) != 0
        {
            return Err(PmSimError::InvalidConfig);
        }
    }
    let mut resolved_marks = Vec::with_capacity(tapes.len());
    for tape in tapes {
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
        if let Some(extra) = tape.spot.get(n) {
            return Err(PmSimError::Misaligned {
                symbol: symbol.clone(),
                index: n,
                open_time: extra.open_time,
            });
        }
        if let Some(extra) = tape.perp.get(n) {
            return Err(PmSimError::Misaligned {
                symbol: symbol.clone(),
                index: n,
                open_time: extra.open_time,
            });
        }
        resolved_marks.push(resolve_marks(
            symbol,
            &first.perp,
            &tape.mark,
            &tape.mark_absences,
        )?);
    }
    if !cfg.allow_holdout {
        for tape in tapes {
            let holdout_start = match tape.rule.asset_class() {
                CarryAssetClass::Crypto => HOLDOUT_START_US,
                CarryAssetClass::TokenizedEquity { .. } => TS_PM2_HOLDOUT_START_US,
            };
            let last_bar = tape.perp[n - 1].open_time;
            let last_mark = tape.mark.last().map(|bar| bar.open_time);
            let last_funding = tape.funding.last().map(|stamp| stamp.funding_time);
            let last = [Some(last_bar), last_mark, last_funding]
                .into_iter()
                .flatten()
                .max()
                .unwrap_or(last_bar);
            if last.micros() >= holdout_start {
                return Err(PmSimError::HoldoutLocked { at: last });
            }
        }
    }
    Ok((n, resolved_marks))
}

pub(super) fn resolve_marks(
    symbol: &Symbol,
    grid: &[Bar],
    marks: &[Bar],
    absences: &[MarkAbsence],
) -> Result<Vec<ResolvedMark>, PmSimError> {
    let n = grid.len();
    let mut out = Vec::with_capacity(n);
    let mut m = 0usize;
    let mut last_real: Option<&Bar> = None;
    let mut carried_run: i64 = 0;
    for (i, ref_bar) in grid.iter().enumerate() {
        let expected = ref_bar.open_time;
        match marks.get(m) {
            Some(bar) if bar.open_time == expected => {
                if !mark_bar_valid(bar) {
                    return Err(PmSimError::Misaligned {
                        symbol: symbol.clone(),
                        index: i,
                        open_time: bar.open_time,
                    });
                }
                out.push(ResolvedMark {
                    open: bar.open,
                    close: bar.close,
                });
                last_real = Some(bar);
                carried_run = 0;
                m += 1;
            }
            Some(bar) if bar.open_time < expected => {
                return Err(PmSimError::Misaligned {
                    symbol: symbol.clone(),
                    index: i,
                    open_time: bar.open_time,
                });
            }
            _ => {
                let Some(prev) = last_real else {
                    return Err(PmSimError::Misaligned {
                        symbol: symbol.clone(),
                        index: i,
                        open_time: expected,
                    });
                };
                if !is_certified_mark_absence(absences, expected) {
                    return Err(PmSimError::Misaligned {
                        symbol: symbol.clone(),
                        index: i,
                        open_time: expected,
                    });
                }
                carried_run += 1;
                if carried_run > MAX_MARK_ABSENCE_MINUTES {
                    return Err(PmSimError::Misaligned {
                        symbol: symbol.clone(),
                        index: i,
                        open_time: expected,
                    });
                }
                out.push(ResolvedMark {
                    open: prev.close,
                    close: prev.close,
                });
            }
        }
    }
    if let Some(extra) = marks.get(m) {
        return Err(PmSimError::Misaligned {
            symbol: symbol.clone(),
            index: n,
            open_time: extra.open_time,
        });
    }
    Ok(out)
}

fn is_certified_mark_absence(absences: &[MarkAbsence], open: UtcMicros) -> bool {
    absences.iter().any(|gap| {
        gap.known_source_absence
            && open >= gap.first_open
            && open <= gap.last_open
            && gap
                .validated_minutes()
                .is_ok_and(|minutes| minutes <= MAX_MARK_ABSENCE_MINUTES)
    })
}

impl<'a> Sim<'a> {
    fn new(
        tapes: &'a [PmSymbolTape],
        resolved_marks: Vec<Vec<ResolvedMark>>,
        cfg: &'a PmSimConfig,
    ) -> Result<Self, PmSimError> {
        let mut specs = std::collections::BTreeMap::new();
        let mut marks = PmMarks::new();
        for (k, tape) in tapes.iter().enumerate() {
            let rule = &tape.rule;
            let perp_symbol = rule.perp_symbol().as_symbol();
            specs.insert(
                perp_symbol.clone(),
                PmSymbolSpec {
                    symbol: perp_symbol.clone(),
                    collateral_ratio_bps: haircut_collateral_ratio_bps(rule.collateral_ratio_bps),
                    maint_margin_bps: rule.maint_margin_bps,
                },
            );
            marks.insert(
                perp_symbol.clone(),
                (tape.spot[0].open, resolved_marks[k][0].open),
            );
        }
        // Every fill passes its exact fee, so the ledger's bps schedule is zeroed.
        let fees = pm_fee_schedule(cfg.costs.negative_usdt_hourly_rate);
        let ledger = PmCarryLedger::new(cfg.initial_usdt, specs, fees)?;
        let score_start = cfg.score_start.unwrap_or(tapes[0].perp[0].open_time);
        Ok(Self {
            tapes,
            resolved_marks,
            score_start,
            cfg,
            ledger,
            marks,
            states: vec![
                LegState::Flat {
                    last_exit_settlement: None
                };
                tapes.len()
            ],
            cursors: vec![0; tapes.len()],
            unseen: Vec::new(),
            risk: Risk::new(cfg.initial_usdt.0),
            liquidated: false,
            days: Vec::new(),
            day: None,
            equity: cfg.initial_usdt,
            n_entries: 0,
            n_exits: 0,
            n_timeouts: 0,
            decisions: Vec::new(),
            fills: Vec::new(),
        })
    }

    fn step(&mut self, i: usize) -> Result<(), PmSimError> {
        let open = self.tapes[0].perp[i].open_time;
        if open < self.score_start {
            for (k, tape) in self.tapes.iter().enumerate() {
                while let Some(stamp) = tape.funding.get(self.cursors[k]) {
                    if stamp.funding_time > open {
                        break;
                    }
                    self.cursors[k] += 1;
                }
                if let Some(slot) = self.marks.get_mut(tape.rule.perp_symbol().as_symbol()) {
                    *slot = (tape.spot[i].close, self.resolved_marks[k][i].close);
                }
            }
            return Ok(());
        }
        let hour_key = i > 0 && open.micros().rem_euclid(HOUR_US) == 0;
        if hour_key && !self.liquidated {
            self.ledger.accrue_subwallet_interest(
                1,
                &self.marks,
                self.cfg.costs.um_free_threshold,
                self.cfg.costs.interest_basis,
            )?;
            self.ledger.auto_repay_subwallets()?;
        }
        self.settle_funding(i, open)?;
        if !self.liquidated {
            self.fill_hedges(i, open)?;
        }
        if self.day.is_none() || open.micros().rem_euclid(DAY_US) == 0 {
            self.day = Some(PmDay {
                start: open,
                equity_end: self.equity,
                exposed: false,
                low_funding: self.basket_low_funding(open)?,
            });
        }
        if hour_key && !self.liquidated {
            self.decide(i, add_us(open, DECISION_OFFSET_US)?)?;
        }
        if !self.liquidated {
            self.work_maker_orders(i)?;
        }
        self.sample(i, open)
    }

    fn settle_funding(&mut self, i: usize, open: UtcMicros) -> Result<(), PmSimError> {
        for (k, tape) in self.tapes.iter().enumerate() {
            let perp_symbol = tape.rule.perp_symbol().as_symbol();
            while let Some(stamp) = tape.funding.get(self.cursors[k]) {
                if stamp.funding_time > open {
                    break;
                }
                let credit = match tape.rule.asset_class() {
                    CarryAssetClass::TokenizedEquity {
                        dividend_withholding_bps,
                        ..
                    } if is_special_dividend(stamp) => {
                        let settled = self.ledger.apply_special_dividend(
                            perp_symbol,
                            self.resolved_marks[k][i].open,
                            stamp.rate,
                            dividend_withholding_bps,
                        )?;
                        Cash(
                            settled
                                .perp_cash
                                .0
                                .checked_add(settled.spot_cash.0)
                                .ok_or(PmSimError::Overflow)?,
                        )
                    }
                    CarryAssetClass::Crypto | CarryAssetClass::TokenizedEquity { .. } => self
                        .ledger
                        .apply_funding(perp_symbol, self.resolved_marks[k][i].open, stamp.rate)?,
                };
                if credit.0 != 0 {
                    self.unseen.push((stamp.available, credit.0));
                }
                self.cursors[k] += 1;
            }
        }
        Ok(())
    }

    fn fill_hedges(&mut self, i: usize, open: UtcMicros) -> Result<(), PmSimError> {
        for (k, tape) in self.tapes.iter().enumerate() {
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
            let price = slipped_price(tape.spot[i].open, self.cfg.costs.taker_slippage, side)?;
            let fee = fee(qty, price, self.cfg.costs.spot_taker_fee)?;
            self.ledger.apply_spot_fill(
                tape.rule.perp_symbol().as_symbol(),
                side,
                qty,
                price,
                fee,
            )?;
            self.fills.push(PmFill {
                ts: open,
                symbol: tape.rule.spot_symbol().as_symbol().clone(),
                leg: PmLeg::Spot,
                side,
                qty,
                price,
                fee,
            });
            match side {
                Side::Buy => self.n_entries += 1,
                Side::Sell => self.n_exits += 1,
            }
            self.states[k] = next;
        }
        Ok(())
    }

    fn basket_low_funding(&self, at: UtcMicros) -> Result<bool, PmSimError> {
        let has_core = self
            .tapes
            .iter()
            .any(|tape| CORE_SYMBOLS.contains(&tape.rule.perp_symbol().as_str()));
        let mut medians = Vec::with_capacity(self.tapes.len());
        for tape in self.tapes {
            if has_core && !CORE_SYMBOLS.contains(&tape.rule.perp_symbol().as_str()) {
                continue;
            }
            if let Some(median) =
                median_annualized_funding_ticks(&tape.funding, at, LOW_FUNDING_WINDOW_US)?
            {
                medians.push(median);
            }
        }
        match median_i128(&mut medians) {
            Some(basket_median) => Ok(basket_median < LOW_FUNDING_THRESHOLD_APR_TICKS),
            None => Ok(false),
        }
    }

    fn decide(&mut self, i: usize, at: UtcMicros) -> Result<(), PmSimError> {
        let strategy = self.cfg.strategy;
        let rail = self.risk.rail();
        let window = strategy.window_us();
        let cap = strategy.negative_exit_persistence;
        let mut entrants = Vec::new();
        for (k, tape) in self.tapes.iter().enumerate() {
            let perp_symbol = tape.rule.perp_symbol().as_symbol();
            let signal = funding_signal(&tape.funding, at, window, cap, strategy.exit_predicate)?;
            match self.states[k] {
                LegState::Held { since } => {
                    let reason = if rail == Rail::Unwind {
                        ExitReason::RiskRail
                    } else if exit_due(&strategy, &signal, since, at) {
                        ExitReason::Funding
                    } else {
                        continue;
                    };
                    let qty = self.position(perp_symbol)?.perp_short_qty;
                    let limit = maker_limit(tape, i, Side::Buy)?;
                    let order = self.order(at, Side::Buy, qty, limit)?;
                    self.states[k] = LegState::Exiting {
                        order,
                        since,
                        settlement: signal.latest.map(|stamp| stamp.funding_time),
                    };
                    self.decisions.push(PmDecision {
                        ts: at,
                        symbol: perp_symbol.clone(),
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
                    && causal_entry_basis_bps(tape, i, self.cfg.costs.entry_basis_spread_bps)
                        >= strategy.min_entry_basis_bps =>
                {
                    entrants.push((k, last_exit_settlement));
                }
                _ => {}
            }
        }
        if entrants.is_empty() {
            return Ok(());
        }
        let n_new = u32::try_from(entrants.len()).map_err(|_| PmSimError::Overflow)?;
        let n_universe =
            u32::try_from(self.tapes.len().max(1)).map_err(|_| PmSimError::Overflow)?;
        let unseen = self.unseen_credit(at)?;
        let equity = Cash(sub(self.ledger.total_equity(&self.marks)?.0, unseen)?);
        let usdt = Cash(sub(self.ledger.state().usdt_balance.0, unseen)?);
        let notional = target_notional(&strategy, equity, usdt, n_universe, n_new)?;
        for (k, last_exit_settlement) in entrants {
            let tape = &self.tapes[k];
            let limit = maker_limit(tape, i, Side::Sell)?;
            let Some(qty) = entry_qty(
                notional,
                limit,
                self.resolved_marks[k][i - 1].close,
                &tape.rule,
            )?
            else {
                continue;
            };
            let order = self.order(at, Side::Sell, qty, limit)?;
            self.states[k] = LegState::Entering {
                order,
                last_exit_settlement,
            };
            self.decisions.push(PmDecision {
                ts: at,
                symbol: tape.rule.perp_symbol().as_symbol().clone(),
                action: PmAction::Enter { qty, limit },
            });
        }
        Ok(())
    }

    fn order(
        &self,
        at: UtcMicros,
        side: Side,
        qty: Qty,
        limit: Price,
    ) -> Result<MakerOrder, PmSimError> {
        let timeout =
            i64::try_from(self.cfg.strategy.maker_timeout_us).map_err(|_| PmSimError::Overflow)?;
        Ok(MakerOrder {
            side,
            qty,
            limit,
            placed: at,
            deadline: add_us(at, timeout)?,
        })
    }

    fn position(&self, symbol: &Symbol) -> Result<&PmPosition, PmSimError> {
        self.ledger
            .state()
            .positions
            .get(symbol)
            .ok_or(PmSimError::Accounting(PmAccountingError::UnknownSymbol))
    }

    fn work_maker_orders(&mut self, i: usize) -> Result<(), PmSimError> {
        for (k, tape) in self.tapes.iter().enumerate() {
            let bar = &tape.perp[i];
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
            if order.placed > bar.open_time {
                continue;
            }
            if bar.available > order.deadline {
                self.n_timeouts += 1;
                self.states[k] = on_timeout;
                continue;
            }
            if bar.is_filler() || bar.volume.ticks() == 0 {
                continue;
            }
            let through = match order.side {
                Side::Sell => bar.high > order.limit,
                Side::Buy => bar.low < order.limit,
            };
            if !through {
                continue;
            }
            let symbol = tape.rule.perp_symbol().as_symbol();
            let fee = fee(order.qty, order.limit, self.cfg.costs.perp_maker_fee)?;
            self.ledger
                .apply_perp_fill(symbol, order.side, order.qty, order.limit, fee)?;
            self.fills.push(PmFill {
                ts: bar.available,
                symbol: symbol.clone(),
                leg: PmLeg::Perp,
                side: order.side,
                qty: order.qty,
                price: order.limit,
                fee,
            });
            self.states[k] = match self.states[k] {
                LegState::Exiting { settlement, .. } => {
                    let spot = self.position(symbol)?.spot_qty;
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
        for state in &mut self.states {
            if let LegState::Entering {
                last_exit_settlement,
                ..
            } = *state
            {
                *state = LegState::Flat {
                    last_exit_settlement,
                };
            }
        }
    }

    fn liquidate_all(&mut self, i: usize, ts: UtcMicros) -> Result<(), PmSimError> {
        for (k, tape) in self.tapes.iter().enumerate() {
            let perp_symbol = tape.rule.perp_symbol().as_symbol();
            let pos = *self.position(perp_symbol)?;
            if pos.perp_short_qty.ticks() > 0 {
                let price =
                    slipped_price(tape.perp[i].close, self.cfg.costs.taker_slippage, Side::Buy)?;
                let fill_fee = fee(pos.perp_short_qty, price, self.cfg.costs.spot_taker_fee)?;
                self.ledger.apply_perp_fill(
                    perp_symbol,
                    Side::Buy,
                    pos.perp_short_qty,
                    price,
                    fill_fee,
                )?;
                self.fills.push(PmFill {
                    ts,
                    symbol: perp_symbol.clone(),
                    leg: PmLeg::Perp,
                    side: Side::Buy,
                    qty: pos.perp_short_qty,
                    price,
                    fee: fill_fee,
                });
            }
            if pos.spot_qty.ticks() > 0 {
                let price = slipped_price(
                    tape.spot[i].close,
                    self.cfg.costs.taker_slippage,
                    Side::Sell,
                )?;
                let fill_fee = fee(pos.spot_qty, price, self.cfg.costs.spot_taker_fee)?;
                self.ledger.apply_spot_fill(
                    perp_symbol,
                    Side::Sell,
                    pos.spot_qty,
                    price,
                    fill_fee,
                )?;
                self.fills.push(PmFill {
                    ts,
                    symbol: tape.rule.spot_symbol().as_symbol().clone(),
                    leg: PmLeg::Spot,
                    side: Side::Sell,
                    qty: pos.spot_qty,
                    price,
                    fee: fill_fee,
                });
                self.n_exits += 1;
            }
            self.states[k] = LegState::Flat {
                last_exit_settlement: None,
            };
        }
        self.liquidated = true;
        self.risk.rail = Rail::Unwind;
        Ok(())
    }

    fn sample(&mut self, i: usize, open: UtcMicros) -> Result<(), PmSimError> {
        for (k, tape) in self.tapes.iter().enumerate() {
            if let Some(slot) = self.marks.get_mut(tape.rule.perp_symbol().as_symbol()) {
                *slot = (tape.spot[i].close, self.resolved_marks[k][i].close);
            }
        }
        self.equity = self.ledger.total_equity(&self.marks)?;
        let available = self.tapes[0].perp[i].available;
        let unseen = self.unseen_credit(available)?;
        let seen_equity = sub(self.equity.0, unseen)?;
        let mmr = self.seen_uni_mmr(unseen)?;
        let rail = self.risk.sample(seen_equity, mmr)?;
        if !self.liquidated {
            if rail != Rail::Normal {
                self.cancel_entering_makers();
            }
            let liq_breach = seen_equity <= 0
                || matches!(mmr, PmMmr::RatioBps(bps) if bps <= MMR_LIQUIDATION_BPS);
            if liq_breach {
                self.liquidate_all(i, available)?;
                self.equity = self.ledger.total_equity(&self.marks)?;
                let post_seen_equity = sub(self.equity.0, unseen)?;
                let post_mmr = self.seen_uni_mmr(unseen)?;
                self.risk.sample(post_seen_equity, post_mmr)?;
            }
        }
        let exposed = self
            .ledger
            .state()
            .positions
            .values()
            .any(|pos| pos.spot_qty.ticks() != 0 || pos.perp_short_qty.ticks() != 0);
        if let Some(day) = self.day.as_mut() {
            day.exposed |= exposed;
            day.equity_end = self.equity;
        }
        if add_us(open, MINUTE_US)?.micros().rem_euclid(DAY_US) == 0 {
            self.days.extend(self.day.take());
        }
        Ok(())
    }

    /// Funding cash settled but not visible at `at`. Callers pass
    /// nondecreasing instants, so visible rows are dropped.
    fn unseen_credit(&mut self, at: UtcMicros) -> Result<i64, PmSimError> {
        self.unseen.retain(|(available, _)| *available > at);
        let mut total = 0i64;
        for (_, credit) in &self.unseen {
            total = total.checked_add(*credit).ok_or(PmSimError::Overflow)?;
        }
        Ok(total)
    }

    /// The ledger's `uniMMR` with `unseen` taken out of adjusted equity.
    fn seen_uni_mmr(&self, unseen: i64) -> Result<PmMmr, PmSimError> {
        let margin = self.ledger.total_maint_margin(&self.marks)?.0;
        let adjusted = i128::from(self.ledger.adjusted_equity(&self.marks)?.0) - i128::from(unseen);
        if margin == 0 {
            return if adjusted < 0 {
                Ok(PmMmr::RatioBps(0))
            } else {
                Ok(PmMmr::NoMarginRequired)
            };
        }
        let ratio = adjusted.max(0) * 10_000 / i128::from(margin);
        u64::try_from(ratio)
            .map(PmMmr::RatioBps)
            .map_err(|_| PmSimError::Overflow)
    }

    fn finish(mut self) -> Result<PmSimOutput, PmSimError> {
        for (k, state) in self.states.iter().enumerate() {
            if matches!(
                state,
                LegState::EntryHedge { .. } | LegState::ExitHedge { .. }
            ) {
                return Err(PmSimError::HedgeUnavailable(
                    self.tapes[k].rule.perp_symbol().as_symbol().clone(),
                ));
            }
        }
        self.days.extend(self.day.take());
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
            account: self.ledger.state().clone(),
        })
    }
}

/// Causal entry basis `floor((perp_close - spot_close) * 10_000 / spot_close)`
/// from bar `i - 1`, reduced by `entry_basis_spread_bps` when configured to
/// model L1 `(perp_bid - spot_ask)` spread conservatively on 1m bar tapes.
fn causal_entry_basis_bps(tape: &PmSymbolTape, i: usize, entry_basis_spread_bps: i64) -> i64 {
    basis_bps(tape.perp[i - 1].close, tape.spot[i - 1].close).saturating_sub(entry_basis_spread_bps)
}

/// Post-only price at the last visible perp close, rounded to the passive side.
fn maker_limit(tape: &PmSymbolTape, i: usize, side: Side) -> Result<Price, PmSimError> {
    Ok(quantize_maker_price(
        tape.perp[i - 1].close,
        tape.rule.perp_tick_size,
        side,
    )?)
}

/// `ceil(qty * price * rate / 10^16)` cash ticks.
fn fee(qty: Qty, price: Price, rate: Ratio) -> Result<Cash, PmSimError> {
    let num = i128::from(qty.ticks())
        .checked_mul(i128::from(price.ticks()))
        .and_then(|value| value.checked_mul(i128::from(rate.ticks())))
        .ok_or(PmSimError::Overflow)?;
    Ok(Cash(fit(round_against_trader(num, SCALE * SCALE, true)?)?))
}

fn add_us(at: UtcMicros, delta: i64) -> Result<UtcMicros, PmSimError> {
    at.checked_add_micros(delta).ok_or(PmSimError::Overflow)
}

fn fit(value: i128) -> Result<i64, PmSimError> {
    i64::try_from(value).map_err(|_| PmSimError::Overflow)
}

pub(super) fn bar_ohlc_valid(bar: &Bar) -> bool {
    bar.open.ticks() > 0
        && bar.high.ticks() > 0
        && bar.low.ticks() > 0
        && bar.close.ticks() > 0
        && bar.low <= bar.open
        && bar.open <= bar.high
        && bar.low <= bar.close
        && bar.close <= bar.high
        && bar.close_time >= bar.open_time
        && bar.available >= bar.close_time
        && bar.count >= 0
}

fn mark_bar_valid(bar: &Bar) -> bool {
    bar.open.ticks() > 0
        && bar.close.ticks() > 0
        && bar.close_time >= bar.open_time
        && bar.available >= bar.close_time
        && bar.count >= 0
}

fn sub(a: i64, b: i64) -> Result<i64, PmSimError> {
    a.checked_sub(b).ok_or(PmSimError::Overflow)
}

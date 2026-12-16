//! Minute-stepped multi-symbol Portfolio Margin carry simulator.
//!
//! Each 1m bar `i` runs these steps in order:
//!
//! 1. Settle every funding row with `funding_time <= open_i` on the open
//!    short at the mark open. Cash lands at the settlement, as the venue
//!    credits it. Until the row's `available`, sizing and the risk rail
//!    subtract that credit, so no choice reads a rate it cannot see yet.
//! 2. On an hour key, charge one hour of negative-USDT interest.
//! 3. Fill queued spot hedges as takers at the spot open, slipped against
//!    the trader.
//! 4. On an hour key, decide at `open_i + 1 ms` from bars before `i` and
//!    funding rows visible at that instant.
//! 5. Work resting post-only perp orders placed before `open_i` against bar
//!    `i`: cancel once the bar ends after the deadline, otherwise fill at the
//!    limit only when the bar trades strictly through it.
//! 6. Mark equity at the bar close; track drawdown, `uniMMR`, and the day.
//!
//! A fill seen on bar `i` is known at its close, so its hedge waits for the
//! next open and no decision reads a bar that is not yet available.

use parangsae_core::pm_universe::{quantize_maker_price, PmSymbolRule};
use parangsae_core::{Bar, Price, Qty, Ratio, Side, Symbol, UtcMicros, SCALE};
use parangsae_sim::pm_carry::{
    PmAccountState, PmCarryLedger, PmFeeSchedule, PmMarks, PmMmr, PmSymbolSpec,
};
use parangsae_sim::{round_against_trader, Cash, FeeBps};

use super::allocator::{
    entry_eligible, entry_qty, exit_due, funding_signal, target_notional, PmCarryStrategyConfig,
    HOUR_US,
};
use super::PmSimError;
use crate::{FundingStamp, HOLDOUT_START_US};

const MINUTE_US: i64 = 60_000_000;
const DAY_US: i64 = 86_400_000_000;
const DECISION_OFFSET_US: i64 = 1_000;
/// Prereg section 3: a uniform extra 5-point haircut on the pinned ratio.
const EXTRA_HAIRCUT_BPS: u32 = 500;
/// Blueprint section 1 rails, sampled every minute between decisions.
const DD_HALT_BPS: i64 = 400;
const DD_UNWIND_BPS: i64 = 600;
const MMR_HALT_BPS: u64 = 25_000;
const MMR_UNWIND_BPS: u64 = 18_000;

/// Fees and slippage as exact `10^8` ratios: 1.8 bps is `18_000` ticks.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmCostModel {
    pub perp_maker_fee: Ratio,
    pub spot_taker_fee: Ratio,
    pub taker_slippage: Ratio,
    pub negative_usdt_hourly_rate: Ratio,
}

impl PmCostModel {
    /// Prereg section 4 headline: 1.8 bps maker, 7.5 bps taker, 2 bps slippage.
    pub const fn headline() -> Self {
        Self {
            perp_maker_fee: Ratio::from_ticks(18_000),
            spot_taker_fee: Ratio::from_ticks(75_000),
            taker_slippage: Ratio::from_ticks(20_000),
            negative_usdt_hourly_rate: Ratio::from_ticks(2_283),
        }
    }

    /// Prereg section 4 stress: taker slippage 5 bps, the rest unchanged.
    pub const fn stress() -> Self {
        let mut costs = Self::headline();
        costs.taker_slippage = Ratio::from_ticks(50_000);
        costs
    }
}

/// One symbol's inputs. The three bar series share one gap-free 1m grid
/// with every other symbol. `funding` is sorted by `funding_time`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmSymbolTape {
    pub rule: PmSymbolRule,
    pub spot: Vec<Bar>,
    pub perp: Vec<Bar>,
    pub mark: Vec<Bar>,
    pub funding: Vec<FundingStamp>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmSimConfig {
    pub strategy: PmCarryStrategyConfig,
    pub costs: PmCostModel,
    pub initial_usdt: Cash,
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

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Rail {
    Normal,
    HaltNew,
    Unwind,
}

#[derive(Debug, Default)]
struct Risk {
    peak: i64,
    max_dd_bps: i64,
    dd_since_bps: i64,
    min_mmr: Option<u64>,
    mmr_since: Option<u64>,
    halted: bool,
}

impl Risk {
    fn sample(&mut self, equity: i64, mmr: PmMmr) -> Result<(), PmSimError> {
        self.peak = self.peak.max(equity);
        let dd = if self.peak > 0 && equity < self.peak {
            let num = (i128::from(self.peak) - i128::from(equity)) * 10_000;
            fit(round_against_trader(num, i128::from(self.peak), true)?)?
        } else {
            0
        };
        self.max_dd_bps = self.max_dd_bps.max(dd);
        self.dd_since_bps = self.dd_since_bps.max(dd);
        if let PmMmr::RatioBps(bps) = mmr {
            self.min_mmr = Some(self.min_mmr.map_or(bps, |m| m.min(bps)));
            self.mmr_since = Some(self.mmr_since.map_or(bps, |m| m.min(bps)));
        }
        Ok(())
    }

    /// Worst minute sample since the last decision, then reset the window.
    fn rail(&mut self) -> Rail {
        let mmr = self.mmr_since.unwrap_or(u64::MAX);
        let rail = if self.dd_since_bps >= DD_UNWIND_BPS || mmr <= MMR_UNWIND_BPS {
            Rail::Unwind
        } else if self.dd_since_bps >= DD_HALT_BPS || mmr <= MMR_HALT_BPS {
            Rail::HaltNew
        } else {
            Rail::Normal
        };
        self.dd_since_bps = 0;
        self.mmr_since = None;
        if rail == Rail::Unwind {
            self.halted = true;
        }
        rail
    }
}

struct Sim<'a> {
    tapes: &'a [PmSymbolTape],
    cfg: &'a PmSimConfig,
    ledger: PmCarryLedger,
    marks: PmMarks,
    states: Vec<LegState>,
    cursors: Vec<usize>,
    /// `(available, credit)` of settled funding rows not yet visible.
    unseen: Vec<(UtcMicros, i64)>,
    risk: Risk,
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
    let n = check_tapes(tapes, cfg.allow_holdout)?;
    let mut sim = Sim::new(tapes, cfg)?;
    for i in 0..n {
        sim.step(i)?;
    }
    sim.finish()
}

fn check_tapes(tapes: &[PmSymbolTape], allow_holdout: bool) -> Result<usize, PmSimError> {
    let first = tapes.first().ok_or(PmSimError::EmptyTape)?;
    let n = first.perp.len();
    if n == 0 || first.perp[0].open_time.micros().rem_euclid(MINUTE_US) != 0 {
        return Err(PmSimError::EmptyTape);
    }
    for (k, tape) in tapes.iter().enumerate() {
        let symbol = &tape.rule.symbol;
        if tapes[..k].iter().any(|other| &other.rule.symbol == symbol) {
            return Err(PmSimError::DuplicateSymbol(symbol.clone()));
        }
        if tape.spot.len() != n || tape.perp.len() != n || tape.mark.len() != n {
            return Err(PmSimError::Misaligned {
                symbol: symbol.clone(),
                index: n,
            });
        }
        let ordered = tape.funding.windows(2).all(|pair| {
            pair[0].funding_time < pair[1].funding_time && pair[0].available <= pair[1].available
        });
        if !ordered {
            return Err(PmSimError::UnsortedFunding(symbol.clone()));
        }
    }
    for i in 0..n {
        let at = first.perp[i].open_time;
        if i > 0 && at.micros() != first.perp[i - 1].open_time.micros() + MINUTE_US {
            return Err(PmSimError::Gap { at });
        }
        for tape in tapes {
            let same = [&tape.spot[i], &tape.perp[i], &tape.mark[i]]
                .iter()
                .all(|bar| bar.open_time == at);
            if !same {
                return Err(PmSimError::Misaligned {
                    symbol: tape.rule.symbol.clone(),
                    index: i,
                });
            }
        }
    }
    if !allow_holdout {
        let last_bar = first.perp[n - 1].open_time;
        let last_funding = tapes
            .iter()
            .filter_map(|tape| tape.funding.last().map(|stamp| stamp.funding_time))
            .max();
        let last = last_funding.map_or(last_bar, |stamp| stamp.max(last_bar));
        if last.micros() >= HOLDOUT_START_US {
            return Err(PmSimError::HoldoutLocked { at: last });
        }
    }
    Ok(n)
}

impl<'a> Sim<'a> {
    fn new(tapes: &'a [PmSymbolTape], cfg: &'a PmSimConfig) -> Result<Self, PmSimError> {
        let mut specs = std::collections::BTreeMap::new();
        let mut marks = PmMarks::new();
        for tape in tapes {
            let rule = &tape.rule;
            specs.insert(
                rule.symbol.clone(),
                PmSymbolSpec {
                    symbol: rule.symbol.clone(),
                    collateral_ratio_bps: rule
                        .collateral_ratio_bps
                        .saturating_sub(EXTRA_HAIRCUT_BPS)
                        .max(1),
                    maint_margin_bps: rule.maint_margin_bps,
                },
            );
            marks.insert(rule.symbol.clone(), (tape.spot[0].open, tape.mark[0].open));
        }
        // The integer bps fields are not read: every fill passes its exact fee.
        let fees = PmFeeSchedule {
            spot_taker_bps: FeeBps(8),
            perp_maker_bps: FeeBps(2),
            perp_taker_bps: FeeBps(5),
            negative_usdt_hourly_rate: cfg.costs.negative_usdt_hourly_rate,
        };
        let ledger = PmCarryLedger::new(cfg.initial_usdt, specs, fees)?;
        Ok(Self {
            tapes,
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
            risk: Risk::default(),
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
        let hour_key = i > 0 && open.micros().rem_euclid(HOUR_US) == 0;
        self.settle_funding(i, open)?;
        if hour_key {
            self.ledger.accrue_negative_usdt_interest(1)?;
        }
        self.fill_hedges(i, open)?;
        if self.day.is_none() || open.micros().rem_euclid(DAY_US) == 0 {
            self.day = Some(PmDay {
                start: open,
                equity_end: self.equity,
                exposed: false,
                low_funding: self.basket_low_funding(open)?,
            });
        }
        if hour_key {
            self.decide(i, add_us(open, DECISION_OFFSET_US)?)?;
        }
        self.work_maker_orders(i)?;
        self.sample(i, open)
    }

    fn settle_funding(&mut self, i: usize, open: UtcMicros) -> Result<(), PmSimError> {
        for (k, tape) in self.tapes.iter().enumerate() {
            while let Some(stamp) = tape.funding.get(self.cursors[k]) {
                if stamp.funding_time > open {
                    break;
                }
                let credit =
                    self.ledger
                        .apply_funding(&tape.rule.symbol, tape.mark[i].open, stamp.rate)?;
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
            let price = slipped(tape.spot[i].open, self.cfg.costs.taker_slippage, side)?;
            let fee = fee(qty, price, self.cfg.costs.spot_taker_fee)?;
            self.ledger
                .apply_spot_fill(&tape.rule.symbol, side, qty, price, fee)?;
            self.fills.push(PmFill {
                ts: open,
                symbol: tape.rule.symbol.clone(),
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
        let window = self.cfg.strategy.window_us();
        let mut basket = 0i64;
        for tape in self.tapes {
            let signal = funding_signal(&tape.funding, at, window, 0)?;
            basket = basket
                .checked_add(signal.trailing_sum.ticks())
                .ok_or(PmSimError::Overflow)?;
        }
        Ok(basket <= 0)
    }

    fn decide(&mut self, i: usize, at: UtcMicros) -> Result<(), PmSimError> {
        let strategy = self.cfg.strategy;
        let rail = self.risk.rail();
        let window = strategy.window_us();
        let cap = strategy.negative_exit_persistence;
        let mut entrants = Vec::new();
        for (k, tape) in self.tapes.iter().enumerate() {
            let signal = funding_signal(&tape.funding, at, window, cap)?;
            match self.states[k] {
                LegState::Held { since } => {
                    let reason = if self.risk.halted {
                        ExitReason::RiskRail
                    } else if exit_due(&strategy, &signal, since, at) {
                        ExitReason::Funding
                    } else {
                        continue;
                    };
                    let qty = self.position_qty(&tape.rule.symbol)?;
                    let limit = maker_limit(tape, i, Side::Buy)?;
                    let order = self.order(at, Side::Buy, qty, limit)?;
                    self.states[k] = LegState::Exiting {
                        order,
                        since,
                        settlement: signal.latest.map(|stamp| stamp.funding_time),
                    };
                    self.decisions.push(PmDecision {
                        ts: at,
                        symbol: tape.rule.symbol.clone(),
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
                    && !self.risk.halted
                    && entry_eligible(&strategy, &signal, last_exit_settlement) =>
                {
                    entrants.push((k, last_exit_settlement));
                }
                _ => {}
            }
        }
        if entrants.is_empty() {
            return Ok(());
        }
        let busy = self
            .states
            .iter()
            .filter(|state| !matches!(state, LegState::Flat { .. }))
            .count();
        let n_new = u32::try_from(entrants.len()).map_err(|_| PmSimError::Overflow)?;
        let n_active = u32::try_from(busy + entrants.len()).map_err(|_| PmSimError::Overflow)?;
        let unseen = self.unseen_credit(at)?;
        let equity = Cash(sub(self.ledger.total_equity(&self.marks)?.0, unseen)?);
        let usdt = Cash(sub(self.ledger.state().usdt_balance.0, unseen)?);
        let notional = target_notional(&strategy, equity, usdt, n_active, n_new)?;
        for (k, last_exit_settlement) in entrants {
            let tape = &self.tapes[k];
            let limit = maker_limit(tape, i, Side::Sell)?;
            let Some(qty) = entry_qty(notional, limit, tape.mark[i - 1].close, &tape.rule)? else {
                continue;
            };
            let order = self.order(at, Side::Sell, qty, limit)?;
            self.states[k] = LegState::Entering {
                order,
                last_exit_settlement,
            };
            self.decisions.push(PmDecision {
                ts: at,
                symbol: tape.rule.symbol.clone(),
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

    fn position_qty(&self, symbol: &Symbol) -> Result<Qty, PmSimError> {
        self.ledger
            .state()
            .positions
            .get(symbol)
            .map(|pos| pos.perp_short_qty)
            .ok_or(PmSimError::Overflow)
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
            let through = match order.side {
                Side::Sell => bar.high > order.limit,
                Side::Buy => bar.low < order.limit,
            };
            if !through {
                continue;
            }
            let symbol = &tape.rule.symbol;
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
                    let spot = self.ledger.state().positions[symbol].spot_qty;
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

    fn sample(&mut self, i: usize, open: UtcMicros) -> Result<(), PmSimError> {
        for tape in self.tapes {
            if let Some(slot) = self.marks.get_mut(&tape.rule.symbol) {
                *slot = (tape.spot[i].close, tape.mark[i].close);
            }
        }
        self.equity = self.ledger.total_equity(&self.marks)?;
        let unseen = self.unseen_credit(self.tapes[0].perp[i].available)?;
        let mmr = self.seen_uni_mmr(unseen)?;
        self.risk.sample(sub(self.equity.0, unseen)?, mmr)?;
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
        if (open.micros() + MINUTE_US).rem_euclid(DAY_US) == 0 {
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
        if margin == 0 {
            return Ok(PmMmr::NoMarginRequired);
        }
        let adjusted = i128::from(self.ledger.adjusted_equity(&self.marks)?.0) - i128::from(unseen);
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
                    self.tapes[k].rule.symbol.clone(),
                ));
            }
        }
        self.days.extend(self.day.take());
        Ok(PmSimOutput {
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

/// Post-only price at the last visible perp close, rounded to the passive side.
fn maker_limit(tape: &PmSymbolTape, i: usize, side: Side) -> Result<Price, PmSimError> {
    Ok(quantize_maker_price(
        tape.perp[i - 1].close,
        tape.rule.perp_tick_size,
        side,
    )?)
}

/// `open * (1 ± slippage)`, rounded against the trader.
fn slipped(open: Price, slippage: Ratio, side: Side) -> Result<Price, PmSimError> {
    let (factor, pays) = match side {
        Side::Buy => (SCALE + i128::from(slippage.ticks()), true),
        Side::Sell => (SCALE - i128::from(slippage.ticks()), false),
    };
    let ticks = round_against_trader(i128::from(open.ticks()) * factor, SCALE, pays)?;
    Price::from_ticks(fit(ticks)?).map_err(|_| PmSimError::Overflow)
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

fn sub(a: i64, b: i64) -> Result<i64, PmSimError> {
    a.checked_sub(b).ok_or(PmSimError::Overflow)
}

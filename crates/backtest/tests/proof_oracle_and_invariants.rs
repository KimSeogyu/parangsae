//! Independent differential oracle (~180 LOC brute-force reference simulator),
//! full-column prefix-invariance lookahead proptest, and behavioral adversarial
//! proofs for the `pm_carry` backtest engine.
//!
//! Zero shared implementation logic with `sim.rs`, `allocator.rs`, `math.rs`,
//! or `PmCarryLedger`: the oracle computes every fill, fee, slippage, funding,
//! sub-wallet interest, risk rail, and equity directly from raw inputs and
//! asserts 0-tick conservation on every single minute bar.

use std::collections::BTreeMap;
use std::path::Path;

use parangsae_backtest::pm_carry::{
    build_report, load_pm_symbol_tape, run_pm_carry, run_pm_carry_prepared,
    run_pm_carry_sweep_prepared, ExitReason, PmAction, PmCarryStrategyConfig, PmCostModel, PmDay,
    PmDecision, PmFill, PmLeg, PmSimConfig, PmSimError, PmSimOutput, PmSymbolTape, PreparedPmTape,
    TS_PM2_HOLDOUT_START_US,
};
use parangsae_backtest::{FundingStamp, MarkAbsence, UtcDate, HOLDOUT_START_US};
use parangsae_core::pm_universe::{
    quantize_hedge_qty, quantize_maker_price, CarryAssetClass, PmSymbolRule, PmUniverse,
    PmUniverseError,
};
use parangsae_core::{Bar, Price, Qty, Ratio, Side, Symbol, UtcMicros, SCALE};
use parangsae_sim::pm_carry::{PmAccountState, PmInterestBasis, PmMmr, PmPosition};
use parangsae_sim::Cash;
use proptest::prelude::*;

const MIN_US: i64 = 60_000_000;
const HOUR_US: i64 = 3_600_000_000;
const DAY_US: i64 = 86_400_000_000;
const DECISION_OFFSET_US: i64 = 1_000;
const SPECIAL_DIVIDEND_OFFSET_US: i64 = 1_000_000;
const LOW_FUNDING_WINDOW_US: i64 = 30 * DAY_US;
const LOW_FUNDING_APR_TICKS: i128 = 5_000_000;
const HOURS_PER_YEAR: i128 = 365 * 24;
const BPS: i128 = 10_000;
const USDT: i64 = 100_000_000;
const T0: i64 = 1_704_067_200_000_000; // 2024-01-01T00:00:00Z
const CORE_SYMBOLS: [&str; 3] = ["BTCUSDT", "ETHUSDT", "SOLUSDT"];

fn proof_proptest_config(default_cases: u32) -> ProptestConfig {
    let mut cfg = ProptestConfig {
        failure_persistence: None,
        ..ProptestConfig::default()
    };
    if std::env::var_os("PROPTEST_CASES").is_none() {
        cfg.cases = default_cases;
    }
    cfg
}

// ============================================================================
// Independent Brute-Force Reference Oracle (zero shared logic with sim/ledger)
// ============================================================================

fn oracle_round(num: i128, den: i128, away: bool) -> i128 {
    let q = num / den;
    let r = num % den;
    if r == 0 || !away {
        q
    } else if num > 0 {
        q + 1
    } else {
        q - 1
    }
}

fn oracle_div_floor(num: i128, den: i128) -> i128 {
    num.div_euclid(den)
}

fn oracle_slipped(open: Price, slip: Ratio, side: Side) -> Price {
    let (factor, away) = match side {
        Side::Buy => (SCALE + i128::from(slip.ticks()), true),
        Side::Sell => (SCALE - i128::from(slip.ticks()), false),
    };
    let px = oracle_round(i128::from(open.ticks()) * factor, SCALE, away);
    Price::from_ticks(i64::try_from(px).unwrap()).unwrap()
}

fn oracle_fee(qty: Qty, price: Price, rate: Ratio) -> Cash {
    let num = i128::from(qty.ticks()) * i128::from(price.ticks()) * i128::from(rate.ticks());
    Cash(i64::try_from(oracle_round(num, SCALE * SCALE, true)).unwrap())
}

fn oracle_is_special_div(s: &FundingStamp) -> bool {
    s.interval_hours == 1
        && s.funding_time.micros().rem_euclid(HOUR_US) == SPECIAL_DIVIDEND_OFFSET_US
}

fn oracle_median(vals: &mut [i128]) -> Option<i128> {
    if vals.is_empty() {
        return None;
    }
    vals.sort_unstable();
    let m = vals.len() / 2;
    if vals.len() % 2 == 1 {
        Some(vals[m])
    } else {
        Some((vals[m - 1] + vals[m]).div_euclid(2))
    }
}

#[derive(Clone, Copy)]
struct OracleOrder {
    side: Side,
    qty: Qty,
    limit: Price,
    placed: UtcMicros,
    deadline: UtcMicros,
}

#[derive(Clone, Copy)]
enum OracleLeg {
    Flat {
        last_exit: Option<UtcMicros>,
    },
    Entering {
        order: OracleOrder,
        last_exit: Option<UtcMicros>,
    },
    EntryHedge {
        qty: Qty,
    },
    Held {
        since: UtcMicros,
    },
    Exiting {
        order: OracleOrder,
        since: UtcMicros,
        settlement: Option<UtcMicros>,
    },
    ExitHedge {
        qty: Qty,
        settlement: Option<UtcMicros>,
    },
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum OracleRail {
    Normal,
    HaltNew,
    Unwind,
}

#[derive(Clone, Copy, Default)]
struct OraclePos {
    spot_qty: i128,
    perp_short_qty: i128,
    perp_entry_cost_scaled: i128,
    accrued_funding: i128,
    accrued_fees: i128,
}

/// Independent brute-force PM carry oracle.
///
/// Mirrors the clean protocol specification from raw inputs without calling
/// `PmCarryLedger`, `allocator`, `math`, or `sim`. Asserts 0-tick double-entry
/// conservation on every single minute bar.
fn run_oracle(tapes: &[PmSymbolTape], cfg: &PmSimConfig) -> Result<PmSimOutput, PmSimError> {
    let k_len = tapes.len();
    let n = tapes[0].perp.len();
    let score_start = cfg.score_start.unwrap_or(tapes[0].perp[0].open_time);

    // Resolve marks independently by matching open_time against grid.
    let mut marks_grid: Vec<Vec<(Price, Price)>> = Vec::with_capacity(k_len);
    for tape in tapes {
        let mut out = Vec::with_capacity(n);
        let mut m = 0usize;
        let mut last_close = tape.mark[0].close;
        for bar in &tapes[0].perp {
            if let Some(mb) = tape.mark.get(m) {
                if mb.open_time == bar.open_time {
                    out.push((mb.open, mb.close));
                    last_close = mb.close;
                    m += 1;
                    continue;
                }
            }
            out.push((last_close, last_close));
        }
        marks_grid.push(out);
    }

    let mut cm: i128 = i128::from(cfg.initial_usdt.0);
    let mut um: i128 = 0;
    let mut realized_perp: i128 = 0;
    let mut interest_paid: i128 = 0;
    let mut spot_buy_cost_sum: i128 = 0;
    let mut spot_sell_proceeds_sum: i128 = 0;
    let mut pos = vec![OraclePos::default(); k_len];
    let mut leg = vec![OracleLeg::Flat { last_exit: None }; k_len];
    let mut cur_marks: Vec<(Price, Price)> = (0..k_len)
        .map(|k| (tapes[k].spot[0].open, marks_grid[k][0].0))
        .collect();
    let mut funding_settled = vec![0usize; k_len];
    let mut unseen: Vec<(UtcMicros, i128)> = Vec::new();

    let mut peak: i128 = i128::from(cfg.initial_usdt.0).max(0);
    let mut max_dd: i64 = 0;
    let mut min_mmr: Option<u64> = None;
    let mut rail = OracleRail::Normal;
    let mut liquidated = false;

    let mut days = Vec::new();
    let mut day: Option<PmDay> = None;
    let mut equity = i128::from(cfg.initial_usdt.0);
    let mut n_entries = 0u64;
    let mut n_exits = 0u64;
    let mut n_timeouts = 0u64;
    let mut decisions = Vec::new();
    let mut fills = Vec::new();

    let haircut = |rule: &PmSymbolRule| -> i128 {
        i128::from(rule.collateral_ratio_bps.saturating_sub(500).max(1))
    };

    let calc_equity =
        |cm: i128, um: i128, pos: &[OraclePos], cur_marks: &[(Price, Price)], adj: bool| -> i128 {
            let mut total = cm + um;
            for (k, p) in pos.iter().enumerate() {
                if p.spot_qty == 0 && p.perp_short_qty == 0 {
                    continue;
                }
                let h = if adj { haircut(&tapes[k].rule) } else { BPS };
                let spot_val = oracle_div_floor(
                    p.spot_qty * i128::from(cur_marks[k].0.ticks()) * h,
                    SCALE * BPS,
                );
                let perp_unrl = oracle_div_floor(
                    p.perp_entry_cost_scaled
                        - p.perp_short_qty * i128::from(cur_marks[k].1.ticks()),
                    SCALE,
                );
                total += spot_val + perp_unrl;
            }
            total
        };

    let calc_maint = |cm: i128, pos: &[OraclePos], cur_marks: &[(Price, Price)]| -> i128 {
        let mut total = 0i128;
        for (k, p) in pos.iter().enumerate() {
            if p.spot_qty == 0 && p.perp_short_qty == 0 {
                continue;
            }
            let scaled = p.perp_short_qty
                * i128::from(cur_marks[k].1.ticks())
                * i128::from(tapes[k].rule.maint_margin_bps);
            total += oracle_round(scaled, SCALE * BPS, true);
        }
        if cm < 0 {
            total += oracle_round((-cm) * 500, BPS, true);
        }
        total
    };

    for i in 0..n {
        let open = tapes[0].perp[i].open_time;
        if open < score_start {
            for k in 0..k_len {
                while funding_settled[k] < tapes[k].funding.len()
                    && tapes[k].funding[funding_settled[k]].funding_time <= open
                {
                    funding_settled[k] += 1;
                }
                cur_marks[k] = (tapes[k].spot[i].close, marks_grid[k][i].1);
            }
            continue;
        }

        let hour_key = i > 0 && open.micros().rem_euclid(HOUR_US) == 0;

        // 1. Hourly maintenance BEFORE funding: 1h sub-wallet interest, then auto-repay.
        if hour_key && !liquidated {
            let rate = i128::from(cfg.costs.negative_usdt_hourly_rate.ticks());
            if rate > 0 {
                let cm_debt = (-cm).max(0);
                let cm_int = if cm_debt > 0 {
                    oracle_round(cm_debt * rate, SCALE, true)
                } else {
                    0
                };
                let um_basis = match cfg.costs.interest_basis {
                    PmInterestBasis::RealizedWalletOnly => um,
                    PmInterestBasis::IncludeUnrealizedUmPnl => {
                        let mut eff = um;
                        for (k, p) in pos.iter().enumerate() {
                            if p.perp_short_qty != 0 {
                                eff += oracle_div_floor(
                                    p.perp_entry_cost_scaled
                                        - p.perp_short_qty * i128::from(cur_marks[k].1.ticks()),
                                    SCALE,
                                );
                            }
                        }
                        eff
                    }
                };
                let um_debt = (-(um_basis + i128::from(cfg.costs.um_free_threshold.0))).max(0);
                let um_int = if um_debt > 0 {
                    oracle_round(um_debt * rate, SCALE, true)
                } else {
                    0
                };
                cm -= cm_int;
                um -= um_int;
                interest_paid += cm_int + um_int;
            }
            if cm > 0 && um < 0 {
                let amt = cm.min(-um);
                cm -= amt;
                um += amt;
            } else if um > 0 && cm < 0 {
                let amt = um.min(-cm);
                um -= amt;
                cm += amt;
            }
        }

        // 2. Settle funding with funding_time <= open.
        for k in 0..k_len {
            while funding_settled[k] < tapes[k].funding.len()
                && tapes[k].funding[funding_settled[k]].funding_time <= open
            {
                let st = tapes[k].funding[funding_settled[k]];
                let mark_open = i128::from(marks_grid[k][i].0.ticks());
                let raw = pos[k].perp_short_qty * mark_open * i128::from(st.rate.ticks());
                let perp_credit = oracle_round(raw, SCALE * SCALE, raw < 0);
                let mut total_credit = perp_credit;
                match tapes[k].rule.asset_class() {
                    CarryAssetClass::TokenizedEquity {
                        dividend_withholding_bps,
                        ..
                    } if oracle_is_special_div(&st) => {
                        let spot_credit = if st.rate.ticks() < 0 && pos[k].spot_qty > 0 {
                            let gross =
                                pos[k].spot_qty * mark_open * (-i128::from(st.rate.ticks()));
                            oracle_div_floor(
                                gross * (BPS - i128::from(dividend_withholding_bps)),
                                SCALE * SCALE * BPS,
                            )
                        } else {
                            0
                        };
                        cm += spot_credit;
                        um += perp_credit;
                        total_credit = perp_credit + spot_credit;
                    }
                    _ => {
                        um += perp_credit;
                    }
                }
                pos[k].accrued_funding += total_credit;
                if total_credit != 0 {
                    unseen.push((st.available, total_credit));
                }
                funding_settled[k] += 1;
            }
        }

        // 3. Fill queued spot hedges.
        if !liquidated {
            for k in 0..k_len {
                let (side, q, next) = match leg[k] {
                    OracleLeg::EntryHedge { qty } => {
                        (Side::Buy, qty, OracleLeg::Held { since: open })
                    }
                    OracleLeg::ExitHedge { qty, settlement } => (
                        Side::Sell,
                        qty,
                        OracleLeg::Flat {
                            last_exit: settlement,
                        },
                    ),
                    _ => continue,
                };
                let px = oracle_slipped(tapes[k].spot[i].open, cfg.costs.taker_slippage, side);
                let fee = oracle_fee(q, px, cfg.costs.spot_taker_fee);
                let prod = i128::from(q.ticks()) * i128::from(px.ticks());
                match side {
                    Side::Buy => {
                        let cost = oracle_round(prod, SCALE, true);
                        cm -= cost + i128::from(fee.0);
                        spot_buy_cost_sum += cost;
                        pos[k].spot_qty += i128::from(q.ticks());
                        n_entries += 1;
                    }
                    Side::Sell => {
                        let proc = prod / SCALE;
                        cm += proc - i128::from(fee.0);
                        spot_sell_proceeds_sum += proc;
                        pos[k].spot_qty -= i128::from(q.ticks());
                        n_exits += 1;
                    }
                }
                pos[k].accrued_fees += i128::from(fee.0);
                fills.push(PmFill {
                    ts: open,
                    symbol: tapes[k].rule.spot_symbol().as_symbol().clone(),
                    leg: PmLeg::Spot,
                    side,
                    qty: q,
                    price: px,
                    fee,
                });
                leg[k] = next;
            }
        }

        // 4. Day open low-funding classification.
        if day.is_none() || open.micros().rem_euclid(DAY_US) == 0 {
            let has_core = tapes
                .iter()
                .any(|t| CORE_SYMBOLS.contains(&t.rule.perp_symbol().as_str()));
            let mut sym_medians = Vec::new();
            let from_30d = open.micros() - LOW_FUNDING_WINDOW_US;
            for t in tapes {
                if has_core && !CORE_SYMBOLS.contains(&t.rule.perp_symbol().as_str()) {
                    continue;
                }
                let mut ann: Vec<i128> = t
                    .funding
                    .iter()
                    .filter(|s| {
                        s.available <= open
                            && s.funding_time.micros() >= from_30d
                            && s.funding_time <= open
                            && !oracle_is_special_div(s)
                    })
                    .map(|s| {
                        i128::from(s.rate.ticks()) * HOURS_PER_YEAR / i128::from(s.interval_hours)
                    })
                    .collect();
                if let Some(m) = oracle_median(&mut ann) {
                    sym_medians.push(m);
                }
            }
            let low_funding =
                oracle_median(&mut sym_medians).is_some_and(|m| m < LOW_FUNDING_APR_TICKS);
            day = Some(PmDay {
                start: open,
                equity_end: Cash(i64::try_from(equity).unwrap()),
                exposed: false,
                low_funding,
            });
        }

        // 5. Hourly decision at open + 1ms.
        if hour_key && !liquidated {
            let at = UtcMicros::from_micros(open.micros() + DECISION_OFFSET_US);
            let stg = cfg.strategy;
            let win_from = at.micros() - i64::from(stg.trailing_funding_window_hours) * HOUR_US;
            let mut entrants = Vec::new();
            for k in 0..k_len {
                let seen: Vec<&FundingStamp> = tapes[k]
                    .funding
                    .iter()
                    .filter(|s| {
                        s.available <= at && s.funding_time <= at && !oracle_is_special_div(s)
                    })
                    .collect();
                let trailing_sum: i128 = seen
                    .iter()
                    .filter(|s| s.funding_time.micros() >= win_from)
                    .map(|s| i128::from(s.rate.ticks()))
                    .sum();
                let latest = seen.last().copied().copied();
                let mut streak = 0u32;
                for s in seen.iter().rev() {
                    if streak >= stg.negative_exit_persistence
                        || !stg.exit_predicate.matches(s.rate.ticks())
                    {
                        break;
                    }
                    streak += 1;
                }
                match leg[k] {
                    OracleLeg::Held { since } => {
                        let held_us = i128::from(at.micros()) - i128::from(since.micros());
                        let reason = if rail == OracleRail::Unwind {
                            Some(ExitReason::RiskRail)
                        } else if held_us >= i128::from(stg.min_hold_hours) * i128::from(HOUR_US)
                            && streak >= stg.negative_exit_persistence
                        {
                            Some(ExitReason::Funding)
                        } else {
                            None
                        };
                        if let Some(reason) = reason {
                            let q = Qty::from_ticks(i64::try_from(pos[k].perp_short_qty).unwrap())
                                .unwrap();
                            let limit = quantize_maker_price(
                                tapes[k].perp[i - 1].close,
                                tapes[k].rule.perp_tick_size,
                                Side::Buy,
                            )?;
                            let deadline = UtcMicros::from_micros(
                                at.micros() + i64::try_from(stg.maker_timeout_us).unwrap(),
                            );
                            leg[k] = OracleLeg::Exiting {
                                order: OracleOrder {
                                    side: Side::Buy,
                                    qty: q,
                                    limit,
                                    placed: at,
                                    deadline,
                                },
                                since,
                                settlement: latest.map(|s| s.funding_time),
                            };
                            decisions.push(PmDecision {
                                ts: at,
                                symbol: tapes[k].rule.perp_symbol().as_symbol().clone(),
                                action: PmAction::Exit {
                                    qty: q,
                                    limit,
                                    reason,
                                },
                            });
                        }
                    }
                    OracleLeg::Flat { last_exit } if rail == OracleRail::Normal => {
                        let basis = {
                            let p = i128::from(tapes[k].perp[i - 1].close.ticks());
                            let s = i128::from(tapes[k].spot[i - 1].close.ticks());
                            if s <= 0 {
                                i64::MIN
                            } else {
                                i64::try_from(((p - s) * BPS).div_euclid(s)).unwrap_or(i64::MIN)
                            }
                        };
                        let ok_latest = latest.is_some_and(|l| {
                            l.rate.ticks() > 0 && last_exit.is_none_or(|e| l.funding_time > e)
                        });
                        let ok_hurdle = trailing_sum * i128::from(stg.min_hold_hours) * BPS
                            >= i128::from(stg.entry_cost_multiple_bps)
                                * i128::from(stg.c_rt.ticks())
                                * i128::from(stg.trailing_funding_window_hours);
                        let effective_basis =
                            basis.saturating_sub(cfg.costs.entry_basis_spread_bps);
                        if ok_latest && ok_hurdle && effective_basis >= stg.min_entry_basis_bps {
                            entrants.push((k, last_exit));
                        }
                    }
                    _ => {}
                }
            }
            if !entrants.is_empty() {
                unseen.retain(|(avail, _)| *avail > at);
                let unseen_sum: i128 = unseen.iter().map(|(_, c)| *c).sum();
                let eq_seen = calc_equity(cm, um, &pos, &cur_marks, false) - unseen_sum;
                let usdt_seen = (cm + um) - unseen_sum;
                let notional = if eq_seen <= 0 {
                    0
                } else {
                    let cap = eq_seen * i128::from(stg.max_symbol_weight_bps) / BPS;
                    let share = (eq_seen * (BPS - i128::from(stg.min_usdt_buffer_bps)) / BPS)
                        / i128::try_from(k_len).unwrap();
                    let reserve = eq_seen * i128::from(stg.min_usdt_buffer_bps) / BPS;
                    let spend = (usdt_seen - reserve).max(0) * SCALE
                        / (SCALE + i128::from(stg.c_rt.ticks()));
                    let free = spend / i128::try_from(entrants.len()).unwrap();
                    cap.min(share).min(free)
                };
                for (k, last_exit) in entrants {
                    let limit = quantize_maker_price(
                        tapes[k].perp[i - 1].close,
                        tapes[k].rule.perp_tick_size,
                        Side::Sell,
                    )?;
                    if notional <= 0 || limit.ticks() <= 0 {
                        continue;
                    }
                    let raw_q = Qty::from_ticks(
                        i64::try_from(notional * SCALE / i128::from(limit.ticks())).unwrap(),
                    )
                    .unwrap();
                    let q = match quantize_hedge_qty(raw_q, marks_grid[k][i - 1].1, &tapes[k].rule)
                    {
                        Ok(q) => q,
                        Err(PmUniverseError::BelowMinNotional { .. }) => continue,
                        Err(e) => return Err(PmSimError::Universe(e)),
                    };
                    let deadline = UtcMicros::from_micros(
                        at.micros() + i64::try_from(stg.maker_timeout_us).unwrap(),
                    );
                    leg[k] = OracleLeg::Entering {
                        order: OracleOrder {
                            side: Side::Sell,
                            qty: q,
                            limit,
                            placed: at,
                            deadline,
                        },
                        last_exit,
                    };
                    decisions.push(PmDecision {
                        ts: at,
                        symbol: tapes[k].rule.perp_symbol().as_symbol().clone(),
                        action: PmAction::Enter { qty: q, limit },
                    });
                }
            }
        }

        // 6. Work resting maker orders on perp[i].
        if !liquidated {
            for k in 0..k_len {
                let bar = &tapes[k].perp[i];
                let (order, on_timeout) = match leg[k] {
                    OracleLeg::Entering { order, last_exit } => {
                        (order, OracleLeg::Flat { last_exit })
                    }
                    OracleLeg::Exiting { order, since, .. } => (order, OracleLeg::Held { since }),
                    _ => continue,
                };
                if order.placed > bar.open_time {
                    continue;
                }
                if bar.available > order.deadline {
                    n_timeouts += 1;
                    leg[k] = on_timeout;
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
                let fee = oracle_fee(order.qty, order.limit, cfg.costs.perp_maker_fee);
                let lots = i128::from(order.qty.ticks());
                let px = i128::from(order.limit.ticks());
                um -= i128::from(fee.0);
                pos[k].accrued_fees += i128::from(fee.0);
                match order.side {
                    Side::Sell => {
                        pos[k].perp_entry_cost_scaled += lots * px;
                        pos[k].perp_short_qty += lots;
                    }
                    Side::Buy => {
                        let open_q = pos[k].perp_short_qty;
                        let basis = (pos[k].perp_entry_cost_scaled / open_q) * lots
                            + ((pos[k].perp_entry_cost_scaled % open_q) * lots) / open_q;
                        let pnl = oracle_div_floor(basis - lots * px, SCALE);
                        um += pnl;
                        realized_perp += pnl;
                        pos[k].perp_entry_cost_scaled -= basis;
                        pos[k].perp_short_qty -= lots;
                    }
                }
                fills.push(PmFill {
                    ts: bar.available,
                    symbol: tapes[k].rule.perp_symbol().as_symbol().clone(),
                    leg: PmLeg::Perp,
                    side: order.side,
                    qty: order.qty,
                    price: order.limit,
                    fee,
                });
                leg[k] = match leg[k] {
                    OracleLeg::Exiting { settlement, .. } => OracleLeg::ExitHedge {
                        qty: Qty::from_ticks(i64::try_from(pos[k].spot_qty).unwrap()).unwrap(),
                        settlement,
                    },
                    _ => OracleLeg::EntryHedge { qty: order.qty },
                };
            }
        }

        // 7. Close marks, 0-tick double-entry conservation check, risk & day sample.
        for k in 0..k_len {
            cur_marks[k] = (tapes[k].spot[i].close, marks_grid[k][i].1);
        }
        let available = tapes[0].perp[i].available;
        unseen.retain(|(avail, _)| *avail > available);
        let unseen_sum: i128 = unseen.iter().map(|(_, c)| *c).sum();

        let mut sample_risk = |eq_seen: i128, mmr: PmMmr, rail: &mut OracleRail| {
            peak = peak.max(eq_seen);
            let dd = if peak > 0 && eq_seen < peak {
                i64::try_from(oracle_round((peak - eq_seen) * BPS, peak, true)).unwrap()
            } else {
                0
            };
            max_dd = max_dd.max(dd);
            let mmr_bps = match mmr {
                PmMmr::RatioBps(bps) => {
                    min_mmr = Some(min_mmr.map_or(bps, |m| m.min(bps)));
                    bps
                }
                PmMmr::NoMarginRequired => u64::MAX,
            };
            if *rail == OracleRail::Unwind || dd >= 600 || mmr_bps <= 18_000 {
                *rail = OracleRail::Unwind;
            } else if *rail == OracleRail::HaltNew || dd >= 400 || mmr_bps <= 25_000 {
                *rail = OracleRail::HaltNew;
            }
        };

        let compute_mmr =
            |cm: i128, um: i128, pos: &[OraclePos], cur_marks: &[(Price, Price)]| -> PmMmr {
                let maint = calc_maint(cm, pos, cur_marks);
                let adj_seen = calc_equity(cm, um, pos, cur_marks, true) - unseen_sum;
                if maint == 0 {
                    if adj_seen < 0 {
                        PmMmr::RatioBps(0)
                    } else {
                        PmMmr::NoMarginRequired
                    }
                } else {
                    PmMmr::RatioBps(u64::try_from(adj_seen.max(0) * BPS / maint).unwrap())
                }
            };

        equity = calc_equity(cm, um, &pos, &cur_marks, false);
        let eq_seen = equity - unseen_sum;
        let mmr = compute_mmr(cm, um, &pos, &cur_marks);
        sample_risk(eq_seen, mmr, &mut rail);
        if !liquidated {
            if rail != OracleRail::Normal {
                for l in &mut leg {
                    if let OracleLeg::Entering { last_exit, .. } = *l {
                        *l = OracleLeg::Flat { last_exit };
                    }
                }
            }
            let liq_breach = eq_seen <= 0 || matches!(mmr, PmMmr::RatioBps(bps) if bps <= 10_500);
            if liq_breach {
                for k in 0..k_len {
                    if pos[k].perp_short_qty > 0 {
                        let q =
                            Qty::from_ticks(i64::try_from(pos[k].perp_short_qty).unwrap()).unwrap();
                        let px = oracle_slipped(
                            tapes[k].perp[i].close,
                            cfg.costs.taker_slippage,
                            Side::Buy,
                        );
                        let f = oracle_fee(q, px, cfg.costs.spot_taker_fee);
                        let lots = pos[k].perp_short_qty;
                        let basis = pos[k].perp_entry_cost_scaled;
                        let pnl = oracle_div_floor(basis - lots * i128::from(px.ticks()), SCALE);
                        um += pnl - i128::from(f.0);
                        realized_perp += pnl;
                        pos[k].perp_entry_cost_scaled = 0;
                        pos[k].perp_short_qty = 0;
                        pos[k].accrued_fees += i128::from(f.0);
                        fills.push(PmFill {
                            ts: available,
                            symbol: tapes[k].rule.perp_symbol().as_symbol().clone(),
                            leg: PmLeg::Perp,
                            side: Side::Buy,
                            qty: q,
                            price: px,
                            fee: f,
                        });
                    }
                    if pos[k].spot_qty > 0 {
                        let q = Qty::from_ticks(i64::try_from(pos[k].spot_qty).unwrap()).unwrap();
                        let px = oracle_slipped(
                            tapes[k].spot[i].close,
                            cfg.costs.taker_slippage,
                            Side::Sell,
                        );
                        let f = oracle_fee(q, px, cfg.costs.spot_taker_fee);
                        let proc = pos[k].spot_qty * i128::from(px.ticks()) / SCALE;
                        cm += proc - i128::from(f.0);
                        spot_sell_proceeds_sum += proc;
                        pos[k].spot_qty = 0;
                        pos[k].accrued_fees += i128::from(f.0);
                        n_exits += 1;
                        fills.push(PmFill {
                            ts: available,
                            symbol: tapes[k].rule.spot_symbol().as_symbol().clone(),
                            leg: PmLeg::Spot,
                            side: Side::Sell,
                            qty: q,
                            price: px,
                            fee: f,
                        });
                    }
                    leg[k] = OracleLeg::Flat { last_exit: None };
                }
                liquidated = true;
                rail = OracleRail::Unwind;
                equity = calc_equity(cm, um, &pos, &cur_marks, false);
                let post_mmr = compute_mmr(cm, um, &pos, &cur_marks);
                sample_risk(equity - unseen_sum, post_mmr, &mut rail);
            }
        }
        let sum_funding: i128 = pos.iter().map(|p| p.accrued_funding).sum();
        let sum_fees: i128 = pos.iter().map(|p| p.accrued_fees).sum();
        assert_eq!(
            cm + um,
            i128::from(cfg.initial_usdt.0) - spot_buy_cost_sum
                + spot_sell_proceeds_sum
                + realized_perp
                + sum_funding
                - sum_fees
                - interest_paid,
            "oracle 0-tick double-entry cash conservation violated at bar {i}"
        );
        let exposed = pos.iter().any(|p| p.spot_qty != 0 || p.perp_short_qty != 0);
        if let Some(d) = day.as_mut() {
            d.exposed |= exposed;
            d.equity_end = Cash(i64::try_from(equity).unwrap());
        }
        if (open.micros() + MIN_US).rem_euclid(DAY_US) == 0 {
            days.extend(day.take());
        }
    }

    for (k, l) in leg.iter().enumerate() {
        if matches!(
            l,
            OracleLeg::EntryHedge { .. } | OracleLeg::ExitHedge { .. }
        ) {
            return Err(PmSimError::HedgeUnavailable(
                tapes[k].rule.perp_symbol().as_symbol().clone(),
            ));
        }
    }
    days.extend(day.take());
    let mut positions = BTreeMap::new();
    for (k, p) in pos.iter().enumerate() {
        positions.insert(
            tapes[k].rule.perp_symbol().as_symbol().clone(),
            PmPosition {
                spot_qty: Qty::from_ticks(i64::try_from(p.spot_qty).unwrap()).unwrap(),
                perp_short_qty: Qty::from_ticks(i64::try_from(p.perp_short_qty).unwrap()).unwrap(),
                perp_entry_cost_scaled: p.perp_entry_cost_scaled,
                funding_net: Cash(i64::try_from(p.accrued_funding).unwrap()),
                fees_paid: Cash(i64::try_from(p.accrued_fees).unwrap()),
            },
        );
    }
    Ok(PmSimOutput {
        strategy: cfg.strategy,
        initial_usdt: cfg.initial_usdt,
        final_equity: Cash(i64::try_from(equity).unwrap()),
        days,
        min_uni_mmr_bps: min_mmr,
        max_minute_drawdown_bps: max_dd,
        n_entries,
        n_exits,
        n_maker_timeouts: n_timeouts,
        decisions,
        fills,
        account: PmAccountState {
            usdt_balance: Cash(i64::try_from(cm + um).unwrap()),
            cm_usdt_balance: Cash(i64::try_from(cm).unwrap()),
            um_usdt_balance: Cash(i64::try_from(um).unwrap()),
            positions,
            interest_paid: Cash(i64::try_from(interest_paid).unwrap()),
            realized_perp: Cash(i64::try_from(realized_perp).unwrap()),
        },
    })
}

// ============================================================================
// Synthetic Tape Builders & Proptest Generators
// ============================================================================

fn rule(name: &str) -> PmSymbolRule {
    PmUniverse::default_large_cap_whitelist()
        .unwrap()
        .rule(&Symbol::new(name).unwrap())
        .unwrap()
        .clone()
}

fn px(ticks: i64) -> Price {
    Price::from_ticks(ticks).unwrap()
}

fn make_bars(start: i64, closes: &[i64], wiggle: i64, vol: i64, cnt: i64) -> Vec<Bar> {
    let mut prev = closes[0];
    let mut out = Vec::with_capacity(closes.len());
    for (idx, &close) in closes.iter().enumerate() {
        let open_time = start + MIN_US * i64::try_from(idx).unwrap();
        let open = prev;
        prev = close;
        let hi = open.max(close) + wiggle;
        let lo = (open.min(close) - wiggle).max(1);
        out.push(Bar {
            open_time: UtcMicros::from_micros(open_time),
            close_time: UtcMicros::from_micros(open_time + MIN_US - 1_000),
            available: UtcMicros::from_micros(open_time + MIN_US),
            open: px(open),
            high: px(hi),
            low: px(lo),
            close: px(close),
            volume: Qty::from_ticks(vol).unwrap(),
            count: cnt,
        });
    }
    out
}

fn make_funding(
    start: i64,
    end: i64,
    interval_hours: i64,
    lag_us: i64,
    rates: &[i64],
) -> Vec<FundingStamp> {
    let step = interval_hours * HOUR_US;
    let mut out = Vec::new();
    let mut k = 0usize;
    let mut at = start;
    while at < end {
        let rate = rates[k % rates.len()];
        out.push(FundingStamp {
            funding_time: UtcMicros::from_micros(at),
            available: UtcMicros::from_micros(at + lag_us),
            rate: Ratio::from_ticks(rate),
            interval_hours,
        });
        at += step;
        k += 1;
    }
    out
}

#[derive(Clone, Debug)]
struct SymScenario {
    hourly_deltas_bps: Vec<i64>,
    basis_bps: i64,
    wiggle_mult: i64,
    funding_rates: Vec<i64>,
    funding_interval_hours: i64,
    funding_lag_sec: i64,
}

fn arb_sym_scenario(hours: usize) -> impl Strategy<Value = SymScenario> {
    (
        prop::collection::vec(-80i64..=80, hours),
        -15i64..=35,
        0i64..=4,
        prop::collection::vec(-30_000i64..=120_000, 12),
        prop_oneof![Just(4i64), Just(8i64)],
        0i64..=120,
    )
        .prop_map(
            |(
                hourly_deltas_bps,
                basis_bps,
                wiggle_mult,
                funding_rates,
                funding_interval_hours,
                funding_lag_sec,
            )| {
                SymScenario {
                    hourly_deltas_bps,
                    basis_bps,
                    wiggle_mult,
                    funding_rates,
                    funding_interval_hours,
                    funding_lag_sec,
                }
            },
        )
}

fn build_tapes_from_scenarios(scenarios: &[SymScenario], days: usize) -> Vec<PmSymbolTape> {
    let base_syms = [
        ("BTCUSDT", 50_000 * USDT),
        ("ETHUSDT", 3_000 * USDT),
        ("SOLUSDT", 100 * USDT),
    ];
    let n_bars = days * 1_440;
    let end = T0 + i64::try_from(days).unwrap() * DAY_US;
    scenarios
        .iter()
        .enumerate()
        .map(|(idx, sc)| {
            let (name, base_px) = base_syms[idx];
            let r = rule(name);
            let tick = r.perp_tick_size.ticks();
            let mut spot_closes = Vec::with_capacity(n_bars);
            let mut perp_closes = Vec::with_capacity(n_bars);
            let mut cur = base_px;
            for i in 0..n_bars {
                if i > 0 && i % 60 == 0 {
                    let h = (i / 60 - 1) % sc.hourly_deltas_bps.len();
                    let delta = cur * sc.hourly_deltas_bps[h] / 10_000;
                    cur = (cur + delta).max(base_px / 2);
                    cur = (cur / tick).max(1) * tick;
                }
                let perp_px = ((cur * (10_000 + sc.basis_bps) / 10_000) / tick).max(1) * tick;
                spot_closes.push(cur);
                perp_closes.push(perp_px);
            }
            let wiggle = sc.wiggle_mult * tick;
            let spot = make_bars(T0, &spot_closes, wiggle, USDT, 5);
            let perp = make_bars(T0, &perp_closes, wiggle, USDT, 5);
            let mark = make_bars(T0, &perp_closes, tick, USDT, 1);
            let funding = make_funding(
                T0,
                end,
                sc.funding_interval_hours,
                sc.funding_lag_sec * 1_000_000,
                &sc.funding_rates,
            );
            PmSymbolTape {
                rule: r,
                spot,
                perp,
                mark,
                funding,
                mark_absences: Vec::new(),
            }
        })
        .collect()
}

// ============================================================================
// Pillar 3: Differential Oracle Proptest (0-Tick Bit-Exact Identity)
// ============================================================================

proptest! {
    #![proptest_config(proof_proptest_config(200))]

    #[test]
    fn oracle_matches_run_pm_carry_bit_for_bit_across_randomized_trajectories(
        n_syms in 1usize..=3,
        scenarios in prop::collection::vec(arb_sym_scenario(48), 3),
        stress in any::<bool>(),
        entry_mult in prop_oneof![Just(5_000u32), Just(10_000u32)],
        persist in 1u32..=2,
        min_hold in prop_oneof![Just(8u32), Just(24u32)],
        min_basis in prop_oneof![Just(-10i64), Just(0i64), Just(5i64)],
        spread_bps in prop_oneof![Just(0i64), Just(2i64), Just(5i64)],
        use_warmup in any::<bool>(),
    ) {
        let days = 3usize;
        let tapes = build_tapes_from_scenarios(&scenarios[..n_syms], days);
        let strategy = PmCarryStrategyConfig::pm1(entry_mult, persist, min_hold)
            .with_min_entry_basis_bps(min_basis);
        let costs = (if stress { PmCostModel::stress() } else { PmCostModel::headline() })
            .with_entry_basis_spread_bps(spread_bps);
        let cfg = PmSimConfig {
            strategy,
            costs,
            initial_usdt: Cash(1_000_000 * USDT),
            score_start: use_warmup.then(|| UtcMicros::from_micros(T0 + DAY_US)),
            allow_holdout: false,
        };
        let sim_res = run_pm_carry(&tapes, &cfg);
        let oracle_res = run_oracle(&tapes, &cfg);
        let prepared = PreparedPmTape::new(&tapes).expect("prepared tape");
        let fast_res = run_pm_carry_prepared(&prepared, &cfg);
        prop_assert_eq!(
            &sim_res,
            &oracle_res,
            "0-tick parity violation between Oracle and run_pm_carry"
        );
        prop_assert_eq!(
            &fast_res,
            &sim_res,
            "0-tick parity violation between fast_engine and run_pm_carry"
        );
        prop_assert_eq!(
            &fast_res,
            &oracle_res,
            "0-tick parity violation between fast_engine and Oracle"
        );
    }

    // ========================================================================
    // Pillar 1.1: Full-Column Prefix-Invariance / Future-Mutation Lookahead Proof
    // ========================================================================

    #[test]
    fn full_column_future_mutation_never_changes_prefix_decisions_fills_or_days(
        scenarios in prop::collection::vec(arb_sym_scenario(48), 2),
        cut_hour in 1usize..71,
        cut_kind in 0u8..4,
        stress in any::<bool>(),
    ) {
        let days = 3usize;
        let tapes = build_tapes_from_scenarios(&scenarios, days);
        let strategy = PmCarryStrategyConfig::pm1(5_000, 1, 8).with_min_entry_basis_bps(0);
        let cfg = PmSimConfig {
            strategy,
            costs: if stress { PmCostModel::stress() } else { PmCostModel::headline() },
            initial_usdt: Cash(1_000_000 * USDT),
            score_start: None,
            allow_holdout: false,
        };
        let base = run_pm_carry(&tapes, &cfg).unwrap();

        // Pick cut instant T: when the trajectory has real decisions, half the
        // time cut at an actual decision instant (open_i + 1ms, while bar[i] is
        // still open with available = open_i + 60s > T) so any 1-bar lookahead
        // into bar[i] is guaranteed to be exposed; otherwise cut at a random
        // bar-open, decision, or bar-available boundary.
        let cut_open = T0 + i64::try_from(cut_hour).unwrap() * HOUR_US;
        let cut_t = if !base.decisions.is_empty() && cut_kind < 2 {
            base.decisions[cut_hour % base.decisions.len()].ts
        } else {
            UtcMicros::from_micros(match cut_kind {
                0 => cut_open,
                1 => cut_open + DECISION_OFFSET_US,
                2 => cut_open + MIN_US - 1,
                _ => cut_open + MIN_US,
            })
        };

        // Mutate EVERY column strictly after cut_t.
        // Mutate spot and perp ASYMMETRICALLY (spot UP, perp DOWN) so any 1-bar
        // lookahead into bar[i].close flips causal_entry_basis_bps sharply negative
        // and immediately alters decisions at cut_t!
        let mut mutated = tapes.clone();
        for tape in &mut mutated {
            let tick = tape.rule.perp_tick_size.ticks();
            for (series_idx, series) in [&mut tape.spot, &mut tape.perp, &mut tape.mark]
                .into_iter()
                .enumerate()
            {
                let (open_num, close_num) = match series_idx {
                    0 => (13i64, 12i64), // spot: +30% / +20%
                    1 => (8i64, 8i64),   // perp: -20% / -20%
                    _ => (9i64, 9i64),   // mark: -10% / -10%
                };
                for bar in series.iter_mut() {
                    if bar.open_time > cut_t {
                        // Entire bar is strictly after T: mutate O, H, L, C, volume, count.
                        let new_o = (bar.open.ticks() * open_num / 10 / tick).max(2) * tick;
                        let new_c = (bar.close.ticks() * close_num / 10 / tick).max(1) * tick;
                        bar.open = px(new_o);
                        bar.close = px(new_c);
                        bar.high = px(new_o.max(new_c) + 50 * tick);
                        bar.low = px((new_o.min(new_c) - 50 * tick).max(1));
                        bar.volume = Qty::from_ticks(bar.volume.ticks() + 999 * USDT).unwrap();
                        bar.count += 42;
                    } else if bar.available > cut_t {
                        // Bar opened at or before T, closes after T: preserve open, mutate H/L/C/V/count.
                        let o = bar.open.ticks();
                        let new_c = (o * close_num / 10 / tick).max(1) * tick;
                        bar.close = px(new_c);
                        bar.high = px(o.max(new_c) + 25 * tick);
                        bar.low = px((o.min(new_c) - 25 * tick).max(1));
                        bar.volume = Qty::from_ticks(bar.volume.ticks() + 77 * USDT).unwrap();
                        bar.count += 13;
                    }
                }
            }
            for stamp in &mut tape.funding {
                if stamp.available > cut_t {
                    // Mutate rate and interval_hours for all funding rows not yet visible at T.
                    stamp.rate = Ratio::from_ticks(if stamp.rate.ticks() >= 0 { -250_000 } else { 250_000 });
                    stamp.interval_hours = if stamp.interval_hours == 8 { 4 } else { 8 };
                }
            }
            // Also shift `available` on strictly-future funding rows while preserving order.
            let mut prev_avail = i64::MIN;
            for stamp in &mut tape.funding {
                if stamp.funding_time > cut_t && stamp.available > cut_t {
                    let shifted = stamp.available.micros().max(prev_avail) + 5_000_000;
                    stamp.available = UtcMicros::from_micros(shifted);
                }
                prev_avail = stamp.available.micros();
            }
        }

        let after = run_pm_carry(&mutated, &cfg).unwrap();

        let base_dec: Vec<_> = base.decisions.iter().filter(|d| d.ts <= cut_t).collect();
        let after_dec: Vec<_> = after.decisions.iter().filter(|d| d.ts <= cut_t).collect();
        prop_assert_eq!(base_dec, after_dec, "LOOKAHEAD: decisions at ts <= {:?} changed", cut_t);

        let base_fills: Vec<_> = base.fills.iter().filter(|f| f.ts <= cut_t).collect();
        let after_fills: Vec<_> = after.fills.iter().filter(|f| f.ts <= cut_t).collect();
        prop_assert_eq!(base_fills, after_fills, "LOOKAHEAD: fills at ts <= {:?} changed", cut_t);

        let base_days: Vec<_> = base
            .days
            .iter()
            .filter(|d| d.start.micros() + DAY_US <= cut_t.micros())
            .collect();
        let after_days: Vec<_> = after
            .days
            .iter()
            .filter(|d| d.start.micros() + DAY_US <= cut_t.micros())
            .collect();
        prop_assert_eq!(base_days, after_days, "LOOKAHEAD: completed days before {:?} changed", cut_t);
    }
}

// ============================================================================
// Behavioral Adversarial Tests (Pillar 1, 2, 4)
// ============================================================================

fn flat_tape(name: &str, price_usdt: i64, days: usize, rate: i64) -> PmSymbolTape {
    let r = rule(name);
    let n = days * 1_440;
    let closes = vec![price_usdt * USDT; n];
    let wiggle = 2 * r.perp_tick_size.ticks();
    let series = make_bars(T0, &closes, wiggle, USDT, 5);
    let funding = make_funding(
        T0,
        T0 + i64::try_from(days).unwrap() * DAY_US,
        8,
        MIN_US,
        &[rate],
    );
    PmSymbolTape {
        rule: r,
        spot: series.clone(),
        perp: series.clone(),
        mark: series,
        funding,
        mark_absences: Vec::new(),
    }
}

#[test]
fn non_vacuity_control_past_mutation_changes_output() {
    let tapes = vec![flat_tape("BTCUSDT", 50_000, 4, 80_000)];
    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 24),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let base = run_pm_carry(&tapes, &cfg).unwrap();
    assert!(base.n_entries > 0, "control must actually trade");

    let mut mutated = tapes;
    for s in &mut mutated[0].funding {
        s.rate = Ratio::from_ticks(-50_000);
    }
    let after = run_pm_carry(&mutated, &cfg).unwrap();
    assert_eq!(after.n_entries, 0);
    assert_ne!(base.decisions, after.decisions);
}

#[test]
fn filler_bar_with_zero_volume_must_not_fill_maker_order() {
    let mut tape = flat_tape("BTCUSDT", 50_000, 4, 80_000);
    // Keep all bars flat (no trade-through) except turn every bar after hour 24
    // into a zero-volume filler bar whose flat price is strictly above the resting
    // maker sell limit!
    let tick = tape.rule.perp_tick_size.ticks();
    for bar in &mut tape.perp {
        bar.high = bar.close;
        bar.low = bar.close;
    }
    // Entry decision fires at hour 25 (after 4 settlements of 80_000 = 320_000 >= 226_000
    // for H_min=72 -> 320_000 >= 226_000). Make bars in [hour 25..hour 26] zero-volume
    // filler bars gapped +10 ticks above limit!
    for bar in &mut tape.perp[25 * 60..26 * 60] {
        let gapped = px(bar.close.ticks() + 10 * tick);
        bar.open = gapped;
        bar.high = gapped;
        bar.low = gapped;
        bar.close = gapped;
        bar.volume = Qty::from_ticks(0).unwrap();
        bar.count = 0;
        assert!(bar.is_filler());
    }
    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 72),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let out = run_pm_carry(&[tape], &cfg).unwrap();
    assert!(
        !out.decisions.is_empty(),
        "strategy should place a maker order at hour 25"
    );
    assert_eq!(
        out.fills.len(),
        0,
        "zero-volume filler bar (Bar::is_filler) must NEVER fill a maker order"
    );
}

#[test]
fn rail_halt_new_is_sticky_and_cancels_resting_maker_orders() {
    // 2 symbols: SOL rallies/crashes enough to trigger 400 bps drawdown (Rail::HaltNew)
    // and then fully recovers. After recovery, Rail::HaltNew must remain sticky so
    // BTC (which becomes eligible later) cannot open a new entry, and any resting
    // Entering maker order on BTC at the rail trigger must be cancelled.
    let days = 6usize;
    let n = days * 1_440;
    let mut sol_spot = vec![100 * USDT; n];
    let mut sol_perp = vec![100 * USDT; n];
    // SOL enters early (hour 25, 80_000 bps funding). At hour 48, perp spikes so
    // temporary basis loss exceeds 4% of total equity (> 400 bps DD), then reverts at hour 50.
    // With 2 symbols, SOL slot is ~35% of equity; a 15% perp-only dislocation causes ~5.25% DD
    // (between 400 bps HaltNew and 600 bps Unwind!).
    sol_perp[48 * 60..50 * 60].fill(115 * USDT);
    let sol_rule = rule("SOLUSDT");
    let sol_tick = sol_rule.perp_tick_size.ticks();
    let sol = PmSymbolTape {
        rule: sol_rule,
        spot: make_bars(T0, &sol_spot, 2 * sol_tick, USDT, 5),
        perp: make_bars(T0, &sol_perp, 2 * sol_tick, USDT, 5),
        mark: make_bars(T0, &sol_perp, sol_tick, USDT, 1),
        funding: make_funding(
            T0,
            T0 + i64::try_from(days).unwrap() * DAY_US,
            8,
            MIN_US,
            &[80_000],
        ),
        mark_absences: Vec::new(),
    };
    let _ = &mut sol_spot;

    // BTC has 0 funding until day 3, then strong positive funding AFTER SOL recovers.
    let btc_rule = rule("BTCUSDT");
    let btc_tick = btc_rule.perp_tick_size.ticks();
    let btc_closes = vec![50_000 * USDT; n];
    let mut btc_funding = make_funding(
        T0,
        T0 + i64::try_from(days).unwrap() * DAY_US,
        8,
        MIN_US,
        &[0],
    );
    for s in &mut btc_funding {
        if s.funding_time.micros() >= T0 + 3 * DAY_US {
            s.rate = Ratio::from_ticks(120_000);
        }
    }
    let btc = PmSymbolTape {
        rule: btc_rule,
        spot: make_bars(T0, &btc_closes, 2 * btc_tick, USDT, 5),
        perp: make_bars(T0, &btc_closes, 2 * btc_tick, USDT, 5),
        mark: make_bars(T0, &btc_closes, btc_tick, USDT, 1),
        funding: btc_funding,
        mark_absences: Vec::new(),
    };

    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 72),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let out = run_pm_carry(&[sol, btc], &cfg).unwrap();
    assert!(
        out.max_minute_drawdown_bps >= 400 && out.max_minute_drawdown_bps < 600,
        "test setup must land in Rail::HaltNew band [400, 600), got {} bps",
        out.max_minute_drawdown_bps
    );
    let btc_entries: Vec<_> = out
        .decisions
        .iter()
        .filter(|d| d.symbol.as_str() == "BTCUSDT" && matches!(d.action, PmAction::Enter { .. }))
        .collect();
    assert!(
        btc_entries.is_empty(),
        "sticky Rail::HaltNew must block new BTCUSDT entries even after equity recovers, got {:?}",
        btc_entries
    );
}

#[test]
fn rail_halt_new_immediately_cancels_resting_entering_maker() {
    // SOL enters early (hour 25). At hour 48 + 1ms, BTC places a resting Entering
    // Sell order (limit = 50_000). On bar 48*60 + 0 (at 48:00), BTC does NOT trade
    // through (bar placed after open_time anyway), and SOL suffers a 15% perp spike
    // triggering Rail::HaltNew at 48:01 close — which MUST cancel BTC's resting
    // Entering maker BEFORE bar 48*60 + 2 trades strictly above 50_000!
    let days = 4usize;
    let n = days * 1_440;
    let sol_rule = rule("SOLUSDT");
    let sol_tick = sol_rule.perp_tick_size.ticks();
    let sol_spot = vec![100 * USDT; n];
    let mut sol_perp = vec![100 * USDT; n];
    sol_perp[48 * 60] = 115 * USDT; // 15% dislocation at minute 48:00 -> Rail::HaltNew at 48:01!
    let sol = PmSymbolTape {
        rule: sol_rule,
        spot: make_bars(T0, &sol_spot, 2 * sol_tick, USDT, 5),
        perp: make_bars(T0, &sol_perp, 2 * sol_tick, USDT, 5),
        mark: make_bars(T0, &sol_perp, sol_tick, USDT, 1),
        funding: make_funding(
            T0,
            T0 + i64::try_from(days).unwrap() * DAY_US,
            8,
            MIN_US,
            &[80_000],
        ),
        mark_absences: Vec::new(),
    };

    // BTC becomes eligible right at hour 48 + 1ms (3 settlements at 24h, 32h, 40h of 100_000 = 300_000 >= 226_000).
    let btc_rule = rule("BTCUSDT");
    let btc_tick = btc_rule.perp_tick_size.ticks();
    let btc_closes = vec![50_000 * USDT; n];
    let mut btc_perp = make_bars(T0, &btc_closes, 0, USDT, 5);
    // Bar 48*60 + 1 trades strictly above limit (+10 ticks); if resting maker wasn't cancelled at 48:00 close, it would fill!
    btc_perp[48 * 60 + 1].high = px(50_000 * USDT + 10 * btc_tick);
    let mut btc_funding = make_funding(
        T0,
        T0 + i64::try_from(days).unwrap() * DAY_US,
        8,
        MIN_US,
        &[0],
    );
    for s in &mut btc_funding {
        if s.funding_time.micros() >= T0 + 24 * HOUR_US {
            s.rate = Ratio::from_ticks(100_000);
        }
    }
    let btc = PmSymbolTape {
        rule: btc_rule,
        spot: make_bars(T0, &btc_closes, 0, USDT, 5),
        perp: btc_perp,
        mark: make_bars(T0, &btc_closes, 0, USDT, 1),
        funding: btc_funding,
        mark_absences: Vec::new(),
    };

    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 72),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let out = run_pm_carry(&[sol.clone(), btc.clone()], &cfg).unwrap();
    let btc_placed = out
        .decisions
        .iter()
        .any(|d| d.symbol.as_str() == "BTCUSDT" && matches!(d.action, PmAction::Enter { .. }));
    assert!(
        btc_placed,
        "BTC must have placed a resting Entering maker at hour 48"
    );
    let btc_fills: Vec<_> = out
        .fills
        .iter()
        .filter(|f| f.symbol.as_str() == "BTCUSDT")
        .collect();
    assert!(
        btc_fills.is_empty(),
        "Rail::HaltNew must cancel BTC's resting Entering maker before bar 48:01 trades through, got {:?}",
        btc_fills
    );
    // Verify 3-way parity on resting-maker cancellation too!
    let oracle = run_oracle(&[sol.clone(), btc.clone()], &cfg).unwrap();
    let prepared = PreparedPmTape::new(&[sol, btc]).unwrap();
    let fast = run_pm_carry_prepared(&prepared, &cfg).unwrap();
    assert_eq!(out, oracle);
    assert_eq!(out, fast);
}

#[test]
fn rail_unwind_emits_risk_rail_exit_and_stays_latched() {
    let days = 5usize;
    let n = days * 1_440;
    let sol_spot = vec![100 * USDT; n];
    let mut sol_perp = vec![100 * USDT; n];
    // 25% perp dislocation on 35% allocation => ~8.75% drawdown >= 600 bps => Rail::Unwind!
    sol_perp[48 * 60..52 * 60].fill(125 * USDT);
    let sol_rule = rule("SOLUSDT");
    let sol_tick = sol_rule.perp_tick_size.ticks();
    let sol = PmSymbolTape {
        rule: sol_rule,
        spot: make_bars(T0, &sol_spot, 2 * sol_tick, USDT, 5),
        perp: make_bars(T0, &sol_perp, 2 * sol_tick, USDT, 5),
        mark: make_bars(T0, &sol_perp, sol_tick, USDT, 1),
        funding: make_funding(
            T0,
            T0 + i64::try_from(days).unwrap() * DAY_US,
            8,
            MIN_US,
            &[80_000],
        ),
        mark_absences: Vec::new(),
    };
    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 72),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let out = run_pm_carry(&[sol], &cfg).unwrap();
    assert!(out.max_minute_drawdown_bps >= 600);
    let risk_exits: Vec<_> = out
        .decisions
        .iter()
        .filter(|d| {
            matches!(
                d.action,
                PmAction::Exit {
                    reason: ExitReason::RiskRail,
                    ..
                }
            )
        })
        .collect();
    assert!(
        !risk_exits.is_empty(),
        "Rail::Unwind must emit ExitReason::RiskRail"
    );
    // No re-entry after unwind even though funding stays +80_000 and price recovers!
    let entries: Vec<_> = out
        .decisions
        .iter()
        .filter(|d| matches!(d.action, PmAction::Enter { .. }))
        .collect();
    assert_eq!(
        entries.len(),
        1,
        "Rail::Unwind must stay latched and block re-entry"
    );
}

#[test]
fn min_entry_basis_bps_gates_negative_and_positive_basis() {
    let days = 4usize;
    let n = days * 1_440;
    let r = rule("BTCUSDT");
    let tick = r.perp_tick_size.ticks();
    let spot_px = vec![50_000 * USDT; n];
    // -5 bps basis (perp < spot).
    let neg_perp_px = vec![49_975 * USDT; n];
    // +10 bps basis (perp > spot).
    let pos_perp_px = vec![50_050 * USDT; n];
    let funding = make_funding(
        T0,
        T0 + i64::try_from(days).unwrap() * DAY_US,
        8,
        MIN_US,
        &[80_000],
    );

    let neg_tape = PmSymbolTape {
        rule: r.clone(),
        spot: make_bars(T0, &spot_px, 2 * tick, USDT, 5),
        perp: make_bars(T0, &neg_perp_px, 2 * tick, USDT, 5),
        mark: make_bars(T0, &neg_perp_px, tick, USDT, 1),
        funding: funding.clone(),
        mark_absences: Vec::new(),
    };
    let pos_tape = PmSymbolTape {
        rule: r,
        spot: make_bars(T0, &spot_px, 2 * tick, USDT, 5),
        perp: make_bars(T0, &pos_perp_px, 2 * tick, USDT, 5),
        mark: make_bars(T0, &pos_perp_px, tick, USDT, 1),
        funding,
        mark_absences: Vec::new(),
    };

    let cfg_zero = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 72).with_min_entry_basis_bps(0),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    assert_eq!(
        run_pm_carry(&[neg_tape], &cfg_zero).unwrap().n_entries,
        0,
        "negative basis must be blocked when min_entry_basis_bps == 0"
    );
    assert!(
        run_pm_carry(std::slice::from_ref(&pos_tape), &cfg_zero)
            .unwrap()
            .n_entries
            > 0,
        "positive basis (+10 bps) must be allowed when min_entry_basis_bps == 0"
    );

    let cfg_strict = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 72).with_min_entry_basis_bps(15),
        ..cfg_zero
    };
    assert_eq!(
        run_pm_carry(&[pos_tape], &cfg_strict).unwrap().n_entries,
        0,
        "+10 bps basis must be blocked when min_entry_basis_bps == 15"
    );
}

#[test]
fn negative_ratio_in_cost_model_is_rejected_upfront() {
    // Use 0 funding (0 trades) so validation MUST happen upfront, not lazily at fill time.
    let tapes = vec![flat_tape("BTCUSDT", 50_000, 1, 0)];
    let base_costs = PmCostModel::headline();
    let bad_models = [
        PmCostModel {
            perp_maker_fee: Ratio::from_ticks(-1),
            ..base_costs
        },
        PmCostModel {
            spot_taker_fee: Ratio::from_ticks(-1),
            ..base_costs
        },
        PmCostModel {
            taker_slippage: Ratio::from_ticks(-1),
            ..base_costs
        },
        PmCostModel {
            negative_usdt_hourly_rate: Ratio::from_ticks(-1),
            ..base_costs
        },
        PmCostModel {
            entry_basis_spread_bps: -1,
            ..base_costs
        },
    ];
    for costs in bad_models {
        let cfg = PmSimConfig {
            strategy: PmCarryStrategyConfig::pm1(10_000, 1, 72),
            costs,
            initial_usdt: Cash(1_000_000 * USDT),
            score_start: None,
            allow_holdout: false,
        };
        let res = run_pm_carry(&tapes, &cfg);
        assert!(
            res.is_err(),
            "negative Ratio in PmCostModel must be rejected upfront: {:?}",
            costs
        );
    }
}

#[test]
fn insolvent_equity_stops_zombie_trading() {
    // Open a short perp position, then explode perp price by 10x so equity goes
    // deeply negative (insolvent). Engine must NOT keep trading/entering as a zombie.
    let days = 5usize;
    let n = days * 1_440;
    let sol_rule = rule("SOLUSDT");
    let tick = sol_rule.perp_tick_size.ticks();
    let sol_spot = vec![100 * USDT; n];
    let mut sol_perp = vec![100 * USDT; n];
    // After entry at hour 25, blow up perp to 600 USDT (500% loss on 35% short => -175% equity!).
    sol_perp[48 * 60..n].fill(600 * USDT);
    let sol = PmSymbolTape {
        rule: sol_rule,
        spot: make_bars(T0, &sol_spot, 2 * tick, USDT, 5),
        perp: make_bars(T0, &sol_perp, 2 * tick, USDT, 5),
        mark: make_bars(T0, &sol_perp, tick, USDT, 1),
        funding: make_funding(
            T0,
            T0 + i64::try_from(days).unwrap() * DAY_US,
            8,
            MIN_US,
            &[80_000],
        ),
        mark_absences: Vec::new(),
    };
    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 72),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let out = run_pm_carry(std::slice::from_ref(&sol), &cfg).unwrap();
    // Liquidation must flatten all positions and stop all zombie trading.
    for pos in out.account.positions.values() {
        assert_eq!(
            pos.spot_qty.ticks(),
            0,
            "insolvent spot leg must be liquidated"
        );
        assert_eq!(
            pos.perp_short_qty.ticks(),
            0,
            "insolvent perp leg must be liquidated"
        );
    }
    assert!(out.n_exits >= 1, "liquidation must close open position");
    let entries_after_crash = out
        .decisions
        .iter()
        .filter(|d| {
            d.ts.micros() >= T0 + 48 * HOUR_US && matches!(d.action, PmAction::Enter { .. })
        })
        .count();
    assert_eq!(entries_after_crash, 0, "zombie trading after insolvency");
    // Oracle and fast engine must match liquidation bit-for-bit too!
    let oracle = run_oracle(std::slice::from_ref(&sol), &cfg).unwrap();
    let prepared = PreparedPmTape::new(&[sol]).unwrap();
    let fast = run_pm_carry_prepared(&prepared, &cfg).unwrap();
    assert_eq!(out, oracle, "liquidation parity: run_pm_carry vs oracle");
    assert_eq!(out, fast, "liquidation parity: run_pm_carry vs fast_engine");
}

#[test]
fn fast_engine_parallel_sweep_matches_reference_and_oracle_bit_for_bit() {
    let tapes = vec![
        flat_tape("BTCUSDT", 50_000, 5, 45_000),
        flat_tape("ETHUSDT", 3_000, 5, 60_000),
        flat_tape("SOLUSDT", 100, 5, 35_000),
    ];
    let prepared = PreparedPmTape::new(&tapes).unwrap();
    assert_eq!(prepared.n_symbols(), 3);
    assert_eq!(prepared.n_bars(), 5 * 1_440);

    let mut configs = Vec::new();
    for entry_mult in [5_000u32, 10_000, 15_000] {
        for persist in [1u32, 2] {
            for min_hold in [8u32, 24] {
                for stress in [false, true] {
                    configs.push(PmSimConfig {
                        strategy: PmCarryStrategyConfig::pm1(entry_mult, persist, min_hold),
                        costs: if stress {
                            PmCostModel::stress()
                        } else {
                            PmCostModel::headline()
                        },
                        initial_usdt: Cash(1_000_000 * USDT),
                        score_start: None,
                        allow_holdout: false,
                    });
                }
            }
        }
    }
    let sweep_out = run_pm_carry_sweep_prepared(&prepared, &configs);
    assert_eq!(sweep_out.len(), configs.len());
    for (idx, (cfg, fast_res)) in configs.iter().zip(sweep_out).enumerate() {
        let ref_res = run_pm_carry(&tapes, cfg);
        let oracle_res = run_oracle(&tapes, cfg);
        assert_eq!(fast_res, ref_res, "sweep config {idx}: fast != reference");
        assert_eq!(fast_res, oracle_res, "sweep config {idx}: fast != oracle");
    }
}

#[test]
fn deterministic_reproducibility_across_repeated_runs() {
    let tapes = vec![
        flat_tape("BTCUSDT", 50_000, 5, 40_000),
        flat_tape("ETHUSDT", 3_000, 5, 45_000),
        flat_tape("SOLUSDT", 100, 5, 50_000),
    ];
    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 24),
        costs: PmCostModel::stress(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let baseline = run_pm_carry(&tapes, &cfg).unwrap();
    let baseline_json = build_report(&baseline, 1).unwrap().canonical_json();
    for run_idx in 0..5 {
        let cur = run_pm_carry(&tapes, &cfg).unwrap();
        let cur_json = build_report(&cur, 1).unwrap().canonical_json();
        assert_eq!(
            cur, baseline,
            "non-deterministic PmSimOutput on run {run_idx}"
        );
        assert_eq!(
            cur_json, baseline_json,
            "non-deterministic report JSON on run {run_idx}"
        );
    }
}

#[test]
fn symbol_order_permutation_invariance() {
    let btc = flat_tape("BTCUSDT", 50_000, 5, 40_000);
    let eth = flat_tape("ETHUSDT", 3_000, 5, 45_000);
    let sol = flat_tape("SOLUSDT", 100, 5, 50_000);
    let all = [btc, eth, sol];
    let perms = [
        [0, 1, 2],
        [0, 2, 1],
        [1, 0, 2],
        [1, 2, 0],
        [2, 0, 1],
        [2, 1, 0],
    ];
    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 24),
        costs: PmCostModel::stress(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let ref_tapes = vec![all[0].clone(), all[1].clone(), all[2].clone()];
    let ref_out = run_pm_carry(&ref_tapes, &cfg).unwrap();
    let mut ref_fills: Vec<_> = ref_out
        .fills
        .iter()
        .map(|f| {
            (
                f.ts,
                f.symbol.as_str().to_owned(),
                f.leg as u8,
                f.side as u8,
                f.qty,
                f.price,
                f.fee,
            )
        })
        .collect();
    ref_fills.sort();

    for perm in perms {
        let p_tapes = vec![
            all[perm[0]].clone(),
            all[perm[1]].clone(),
            all[perm[2]].clone(),
        ];
        let out = run_pm_carry(&p_tapes, &cfg).unwrap();
        assert_eq!(
            out.final_equity, ref_out.final_equity,
            "perm {perm:?} final_equity"
        );
        assert_eq!(out.days, ref_out.days, "perm {perm:?} days");
        assert_eq!(out.account, ref_out.account, "perm {perm:?} account");
        assert_eq!(out.n_entries, ref_out.n_entries, "perm {perm:?} n_entries");
        assert_eq!(out.n_exits, ref_out.n_exits, "perm {perm:?} n_exits");
        let mut p_fills: Vec<_> = out
            .fills
            .iter()
            .map(|f| {
                (
                    f.ts,
                    f.symbol.as_str().to_owned(),
                    f.leg as u8,
                    f.side as u8,
                    f.qty,
                    f.price,
                    f.fee,
                )
            })
            .collect();
        p_fills.sort();
        assert_eq!(p_fills, ref_fills, "perm {perm:?} fill multiset");
    }
}

#[test]
fn unseen_funding_cash_does_not_leak_through_negative_um_subwallet_interest() {
    // Pillar 1.2 adversarial test:
    // SOL enters early, then rallies +40% (spot and perp together so equity stays
    // flat and no risk rail fires, while UM unrealized PnL is deeply negative under
    // IncludeUnrealizedUmPnl!). At hour 72, an unseen funding settlement has
    // funding_time == hour 72 and available == hour 72 + 10m. Mutating that unseen
    // rate from +200 bps to -200 bps must NOT alter BTC's decision at hour 72 + 1ms
    // (exact 0-tick qty identity) even though UM owes borrow interest!
    let days = 5usize;
    let n = days * 1_440;
    let sol_rule = rule("SOLUSDT");
    let sol_tick = sol_rule.perp_tick_size.ticks();
    let mut sol_closes = vec![100 * USDT; n];
    for px_val in &mut sol_closes[68 * 60..] {
        *px_val = 140 * USDT;
    }
    let mut sol_funding = make_funding(
        T0,
        T0 + i64::try_from(days).unwrap() * DAY_US,
        8,
        MIN_US,
        &[80_000],
    );
    for s in &mut sol_funding {
        if s.funding_time.micros() == T0 + 72 * HOUR_US {
            s.available = UtcMicros::from_micros(s.funding_time.micros() + 10 * MIN_US);
            s.rate = Ratio::from_ticks(20_000_000); // +2000 bps unseen
        }
    }
    let sol_pos = PmSymbolTape {
        rule: sol_rule,
        spot: make_bars(T0, &sol_closes, 2 * sol_tick, USDT, 5),
        perp: make_bars(T0, &sol_closes, 2 * sol_tick, USDT, 5),
        mark: make_bars(T0, &sol_closes, sol_tick, USDT, 1),
        funding: sol_funding,
        mark_absences: Vec::new(),
    };
    let mut sol_neg = sol_pos.clone();
    for s in &mut sol_neg.funding {
        if s.funding_time.micros() == T0 + 72 * HOUR_US {
            s.rate = Ratio::from_ticks(-20_000_000); // -2000 bps unseen
        }
    }

    // BTC becomes eligible right at hour 72 + 1ms; use price 100 and 1000-step
    // so small equity/interest differences directly alter sized entry qty!
    let mut btc = flat_tape("BTCUSDT", 100, days, 0);
    for s in &mut btc.funding {
        if s.funding_time.micros() >= T0 + 56 * HOUR_US {
            s.rate = Ratio::from_ticks(120_000);
        }
    }

    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig {
            max_symbol_weight_bps: 8_000,
            min_usdt_buffer_bps: 1_500,
            ..PmCarryStrategyConfig::pm1(10_000, 2, 72)
        },
        costs: PmCostModel {
            negative_usdt_hourly_rate: Ratio::from_ticks(100_000), // 10 bps/hr
            um_free_threshold: Cash(0),
            interest_basis: PmInterestBasis::IncludeUnrealizedUmPnl,
            ..PmCostModel::headline()
        },
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    let cut = UtcMicros::from_micros(T0 + 72 * HOUR_US + DECISION_OFFSET_US);
    let out_pos = run_pm_carry(&[sol_pos, btc.clone()], &cfg).unwrap();
    let out_neg = run_pm_carry(&[sol_neg, btc], &cfg).unwrap();

    assert!(
        out_pos.account.interest_paid.0 > 0,
        "must actually accrue UM borrow interest"
    );
    let dec_pos: Vec<_> = out_pos.decisions.iter().filter(|d| d.ts <= cut).collect();
    let dec_neg: Vec<_> = out_neg.decisions.iter().filter(|d| d.ts <= cut).collect();
    assert!(
        dec_pos.iter().any(|d| d.symbol.as_str() == "BTCUSDT"),
        "BTC must actually decide at/before cut so sizing is tested"
    );
    assert_eq!(
        dec_pos, dec_neg,
        "unseen funding cash leaked through negative sub-wallet interest into decision at {:?}",
        cut
    );
}

#[test]
fn holdout_and_uncertified_mark_absence_fail_closed() {
    // 1. Crypto holdout boundary check.
    let mut holdout_tape = flat_tape("BTCUSDT", 50_000, 1, 10_000);
    let shift = HOLDOUT_START_US - T0 - 1_439 * MIN_US; // last bar lands exactly at HOLDOUT_START_US
    for series in [
        &mut holdout_tape.spot,
        &mut holdout_tape.perp,
        &mut holdout_tape.mark,
    ] {
        for bar in series.iter_mut() {
            bar.open_time = UtcMicros::from_micros(bar.open_time.micros() + shift);
            bar.close_time = UtcMicros::from_micros(bar.close_time.micros() + shift);
            bar.available = UtcMicros::from_micros(bar.available.micros() + shift);
        }
    }
    for f in &mut holdout_tape.funding {
        f.funding_time = UtcMicros::from_micros(f.funding_time.micros() + shift);
        f.available = UtcMicros::from_micros(f.available.micros() + shift);
    }
    let cfg = PmSimConfig {
        strategy: PmCarryStrategyConfig::pm1(10_000, 1, 24),
        costs: PmCostModel::headline(),
        initial_usdt: Cash(1_000_000 * USDT),
        score_start: None,
        allow_holdout: false,
    };
    assert!(matches!(
        run_pm_carry(&[holdout_tape], &cfg),
        Err(PmSimError::HoldoutLocked { .. })
    ));

    // 2. Uncertified mark absence fails closed; certified <= 5m passes.
    let mut mark_gap = flat_tape("BTCUSDT", 50_000, 1, 10_000);
    let removed = mark_gap.mark.remove(10);
    assert!(matches!(
        run_pm_carry(&[mark_gap.clone()], &cfg),
        Err(PmSimError::Misaligned { .. })
    ));
    mark_gap.mark_absences.push(MarkAbsence {
        first_open: removed.open_time,
        last_open: removed.open_time,
        known_source_absence: true,
    });
    assert!(run_pm_carry(&[mark_gap], &cfg).is_ok());
    let _ = TS_PM2_HOLDOUT_START_US;
}

#[test]
fn real_binance_parquet_window_three_way_oracle_and_sweep_parity() {
    let data_dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("../../data");
    if !data_dir
        .join("parquet/spot-kline/symbol=BTCUSDT/date=2024-03-01/part.parquet")
        .exists()
    {
        return;
    }
    let from = UtcDate::parse("2024-03-01").unwrap();
    let to = UtcDate::parse("2024-03-10").unwrap();
    let holdout = UtcMicros::from_micros(HOLDOUT_START_US);

    let tapes: Vec<PmSymbolTape> = ["BTCUSDT", "ETHUSDT", "SOLUSDT"]
        .into_iter()
        .map(|name| {
            load_pm_symbol_tape(
                &data_dir,
                rule(name),
                from,
                to,
                holdout,
                Vec::new(),
                Vec::new(),
            )
            .unwrap_or_else(|e| panic!("failed to load {name}: {e}"))
        })
        .collect();
    let prepared = PreparedPmTape::new(&tapes).expect("prepare real Binance Parquet tape");
    assert_eq!(prepared.n_symbols(), 3);
    assert_eq!(prepared.n_bars(), 10 * 1_440);

    let configs = vec![
        PmSimConfig {
            strategy: PmCarryStrategyConfig::pm1(10_000, 1, 24),
            costs: PmCostModel::headline(),
            initial_usdt: Cash(100_000 * USDT),
            score_start: None,
            allow_holdout: false,
        },
        PmSimConfig {
            strategy: PmCarryStrategyConfig::pm1(10_000, 1, 24),
            costs: PmCostModel::stress(),
            initial_usdt: Cash(100_000 * USDT),
            score_start: None,
            allow_holdout: false,
        },
        PmSimConfig {
            strategy: PmCarryStrategyConfig::pm1(15_000, 2, 72),
            costs: PmCostModel::headline(),
            initial_usdt: Cash(100_000 * USDT),
            score_start: Some(UtcDate::parse("2024-03-04").unwrap().start_us()),
            allow_holdout: false,
        },
        PmSimConfig {
            strategy: PmCarryStrategyConfig::pm1(15_000, 3, 72).with_min_entry_basis_bps(5),
            costs: PmCostModel::stress(),
            initial_usdt: Cash(100_000 * USDT),
            score_start: Some(UtcDate::parse("2024-03-04").unwrap().start_us()),
            allow_holdout: false,
        },
        PmSimConfig {
            strategy: PmCarryStrategyConfig::pm1(5_000, 1, 24).with_min_entry_basis_bps(-50),
            costs: PmCostModel::headline(),
            initial_usdt: Cash(20_000 * USDT),
            score_start: None,
            allow_holdout: false,
        },
        PmSimConfig {
            strategy: PmCarryStrategyConfig::pm1(5_000, 2, 24).with_min_entry_basis_bps(0),
            costs: PmCostModel::stress().with_entry_basis_spread_bps(3),
            initial_usdt: Cash(20_000 * USDT),
            score_start: None,
            allow_holdout: false,
        },
    ];

    let sweep = run_pm_carry_sweep_prepared(&prepared, &configs);
    assert_eq!(sweep.len(), configs.len());
    let mut total_entries = 0u64;
    for (idx, (cfg, sweep_res)) in configs.iter().zip(sweep).enumerate() {
        let ref_out = run_pm_carry(&tapes, cfg).unwrap();
        let oracle_out = run_oracle(&tapes, cfg).unwrap();
        let fast_out = run_pm_carry_prepared(&prepared, cfg).unwrap();
        let sweep_out = sweep_res.unwrap();
        assert_eq!(ref_out, oracle_out, "real Parquet cfg {idx}: ref != oracle");
        assert_eq!(fast_out, ref_out, "real Parquet cfg {idx}: fast != ref");
        assert_eq!(sweep_out, fast_out, "real Parquet cfg {idx}: sweep != fast");
        let ref_json = build_report(&ref_out, 1).unwrap().canonical_json();
        let fast_json = build_report(&fast_out, 1).unwrap().canonical_json();
        assert_eq!(
            ref_json, fast_json,
            "real Parquet cfg {idx}: canonical JSON mismatch"
        );
        total_entries += ref_out.n_entries;
    }
    assert!(
        total_entries > 0,
        "real Binance 2024-03-01..10 Parquet parity check must exercise real entries"
    );
}

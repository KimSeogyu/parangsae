use parangsae_core::{Price, Qty, Side, Symbol, UtcDate, SCALE};
use parangsae_pit::SplitRatio;
use parangsae_sim::Cash;

use crate::ledger::{PortfolioLedger, TaxLot};
use crate::orders::adjust_resting_order_for_split;
use crate::types::{BacktestError, CorpActionRecord, FillRecord, Order, OrderId, SignedQty};

/// Supported corporate actions applied in Phase 1 of the bar loop.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum CorporateAction {
    Split {
        symbol: Symbol,
        ex_date: UtcDate,
        ratio: SplitRatio,
    },
    CashDividend {
        symbol: Symbol,
        ex_date: UtcDate,
        pay_date: UtcDate,
        amount_per_share_ticks: i64,
    },
    Delisting {
        symbol: Symbol,
        delist_date: UtcDate,
        terminal_price: Price,
        is_bankruptcy: bool,
    },
}

impl CorporateAction {
    pub fn effective_date(&self) -> UtcDate {
        match self {
            Self::Split { ex_date, .. } | Self::CashDividend { ex_date, .. } => *ex_date,
            Self::Delisting { delist_date, .. } => *delist_date,
        }
    }

    pub fn symbol(&self) -> &Symbol {
        match self {
            Self::Split { symbol, .. }
            | Self::CashDividend { symbol, .. }
            | Self::Delisting { symbol, .. } => symbol,
        }
    }
}

/// Outcome returned after executing a corporate action.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CorpActionOutcome {
    pub record: CorpActionRecord,
    pub delisted: bool,
}

/// Applies one corporate action deterministically to ledger positions, cash, and resting orders.
pub fn apply_corporate_action(
    action: &CorporateAction,
    ledger: &mut PortfolioLedger,
    working_orders: &mut [Order],
    reference_price: Option<Price>,
) -> Result<CorpActionOutcome, BacktestError> {
    match action {
        CorporateAction::Split {
            symbol,
            ex_date,
            ratio,
        } => {
            let num = i128::from(ratio.numerator());
            let den = i128::from(ratio.denominator());
            let mut cash_in_lieu_ticks: i128 = 0;

            if let Some(pos) = ledger.positions.get_mut(symbol) {
                if !pos.qty.is_zero() {
                    let old_q = i128::from(pos.qty.0);
                    let raw_new_q = old_q
                        .checked_mul(num)
                        .ok_or(BacktestError::ArithmeticOverflow)?;
                    // Whole-share lot floor preserves fractional remainder as cash-in-lieu.
                    let sign = if raw_new_q >= 0 { 1i128 } else { -1i128 };
                    let abs_raw = raw_new_q.abs();
                    let whole_units_scaled = (abs_raw / den) / SCALE * SCALE;
                    let new_q_ticks = if den == 1 || abs_raw % (den * SCALE) == 0 {
                        raw_new_q / den
                    } else {
                        if let Some(ref_px) = reference_price {
                            // Exact cancellation: (rem / den) * (ref_px * den / num) = rem * ref_px / num.
                            let rem_scaled = abs_raw
                                .checked_sub(
                                    whole_units_scaled
                                        .checked_mul(den)
                                        .ok_or(BacktestError::ArithmeticOverflow)?,
                                )
                                .ok_or(BacktestError::ArithmeticOverflow)?;
                            let cil_num = rem_scaled
                                .checked_mul(i128::from(ref_px.ticks()))
                                .ok_or(BacktestError::ArithmeticOverflow)?;
                            let cil = cil_num / (num * SCALE);
                            cash_in_lieu_ticks = sign * cil;
                            sign * whole_units_scaled
                        } else {
                            raw_new_q / den
                        }
                    };

                    pos.qty = SignedQty(
                        i64::try_from(new_q_ticks)
                            .map_err(|_| BacktestError::ArithmeticOverflow)?,
                    );
                    pos.avg_cost_ticks = pos
                        .avg_cost_ticks
                        .checked_mul(den)
                        .ok_or(BacktestError::ArithmeticOverflow)?
                        / num;
                    let mut adjusted_lots = std::collections::VecDeque::new();
                    for lot in pos.lots.drain(..) {
                        let lq = i128::from(lot.signed_qty.0)
                            .checked_mul(num)
                            .ok_or(BacktestError::ArithmeticOverflow)?
                            / den;
                        let lp = i128::from(lot.unit_cost.ticks())
                            .checked_mul(den)
                            .ok_or(BacktestError::ArithmeticOverflow)?
                            / num;
                        if lq != 0 {
                            adjusted_lots.push_back(TaxLot {
                                signed_qty: SignedQty(
                                    i64::try_from(lq)
                                        .map_err(|_| BacktestError::ArithmeticOverflow)?,
                                ),
                                unit_cost: Price::from_ticks(
                                    i64::try_from(lp.max(1))
                                        .map_err(|_| BacktestError::ArithmeticOverflow)?,
                                )
                                .map_err(|_| BacktestError::ArithmeticOverflow)?,
                                open_date: lot.open_date,
                            });
                        }
                    }
                    pos.lots = adjusted_lots;
                    // Reconcile lot sum with post-cash-in-lieu whole-share position quantity
                    // so `sum(pos.lots) == pos.qty` remains an exact invariant.
                    let lots_abs: i128 = pos
                        .lots
                        .iter()
                        .map(|lot| i128::from(lot.signed_qty.0).abs())
                        .sum();
                    let target_abs = new_q_ticks.abs();
                    if lots_abs > target_abs {
                        crate::lots::consume_lots(
                            &mut pos.lots,
                            lots_abs - target_abs,
                            ledger.lot_accounting,
                        )?;
                    }
                }
            }

            let cil_cash = Cash(
                i64::try_from(cash_in_lieu_ticks).map_err(|_| BacktestError::ArithmeticOverflow)?,
            );
            if cil_cash.0 != 0 {
                ledger.apply_cash_delta(cil_cash, None)?;
                ledger.total_cash_in_lieu = Cash(
                    ledger
                        .total_cash_in_lieu
                        .0
                        .checked_add(cil_cash.0)
                        .ok_or(BacktestError::ArithmeticOverflow)?,
                );
            }

            for order in working_orders.iter_mut() {
                if &order.symbol == symbol && order.status.is_working() {
                    adjust_resting_order_for_split(order, *ratio)?;
                }
            }

            Ok(CorpActionOutcome {
                record: CorpActionRecord {
                    date: *ex_date,
                    symbol: symbol.clone(),
                    kind: "split",
                    cash_delta: cil_cash,
                },
                delisted: false,
            })
        }
        CorporateAction::CashDividend {
            symbol,
            ex_date,
            pay_date,
            amount_per_share_ticks,
        } => {
            if *amount_per_share_ticks < 0 {
                return Err(BacktestError::InvalidConfig("negative dividend amount"));
            }
            let qty = ledger.position_qty(symbol);
            let div_ticks = i128::from(qty.0)
                .checked_mul(i128::from(*amount_per_share_ticks))
                .ok_or(BacktestError::ArithmeticOverflow)?
                / SCALE;
            let div_cash =
                Cash(i64::try_from(div_ticks).map_err(|_| BacktestError::ArithmeticOverflow)?);
            if div_cash.0 != 0 {
                let settle = if *pay_date > *ex_date {
                    Some(*pay_date)
                } else {
                    None
                };
                ledger.apply_cash_delta(div_cash, settle)?;
                ledger.total_dividends = Cash(
                    ledger
                        .total_dividends
                        .0
                        .checked_add(div_cash.0)
                        .ok_or(BacktestError::ArithmeticOverflow)?,
                );
            }
            Ok(CorpActionOutcome {
                record: CorpActionRecord {
                    date: *ex_date,
                    symbol: symbol.clone(),
                    kind: "cash_dividend",
                    cash_delta: div_cash,
                },
                delisted: false,
            })
        }
        CorporateAction::Delisting {
            symbol,
            delist_date,
            terminal_price,
            is_bankruptcy,
        } => {
            let effective_price = if *is_bankruptcy {
                Price::from_ticks(0).map_err(|_| BacktestError::ArithmeticOverflow)?
            } else {
                *terminal_price
            };
            let pos_qty = ledger.position_qty(symbol);
            let mut cash_delta = Cash(0);
            if !pos_qty.is_zero() {
                let side = if pos_qty.is_long() {
                    Side::Sell
                } else {
                    Side::Buy
                };
                let abs_q = pos_qty.abs_qty()?;
                let fill = FillRecord {
                    order_id: OrderId(0),
                    symbol: symbol.clone(),
                    date: *delist_date,
                    bar_idx: 0,
                    side,
                    qty: abs_q,
                    raw_price: effective_price,
                    fill_price: effective_price,
                    slippage_cost: Cash(0),
                    fee: Cash(0),
                    is_maker: false,
                };
                let cash_before = ledger.total_cash()?;
                ledger.apply_fill(&fill)?;
                let cash_after = ledger.total_cash()?;
                cash_delta = Cash(
                    cash_after
                        .0
                        .checked_sub(cash_before.0)
                        .ok_or(BacktestError::ArithmeticOverflow)?,
                );
            }

            // Cancel all working orders on the delisted symbol.
            for order in working_orders.iter_mut() {
                if &order.symbol == symbol && order.status.is_working() {
                    order.status = crate::types::OrderStatus::Canceled;
                    order.reject_reason = Some("delisted");
                }
            }
            let _ = Qty::ZERO;

            Ok(CorpActionOutcome {
                record: CorpActionRecord {
                    date: *delist_date,
                    symbol: symbol.clone(),
                    kind: if *is_bankruptcy {
                        "delisting_bankruptcy"
                    } else {
                        "delisting"
                    },
                    cash_delta,
                },
                delisted: true,
            })
        }
    }
}

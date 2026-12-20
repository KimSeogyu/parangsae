use std::collections::VecDeque;

use parangsae_core::{Price, UtcDate, SCALE};

use crate::types::{BacktestError, SignedQty};

/// Tax-lot cost-basis accounting method.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum LotAccounting {
    AverageCost,
    Fifo,
    Lifo,
}

/// One open tax lot (used by FIFO/LIFO accounting).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct TaxLot {
    /// Positive for long lots, negative for short lots.
    pub signed_qty: SignedQty,
    pub unit_cost: Price,
    pub open_date: UtcDate,
}

/// Consumes `take` absolute ticks from the front (FIFO) or back (LIFO) of `lots`.
pub fn consume_lots(
    lots: &mut VecDeque<TaxLot>,
    mut take: i128,
    accounting: LotAccounting,
) -> Result<(), BacktestError> {
    let front = !matches!(accounting, LotAccounting::Lifo);
    while take > 0 {
        let lot_opt = if front {
            lots.front_mut()
        } else {
            lots.back_mut()
        };
        let Some(lot) = lot_opt else {
            break;
        };
        let lot_abs = i128::from(lot.signed_qty.0).abs();
        let used = take.min(lot_abs);
        if used == lot_abs {
            if front {
                lots.pop_front();
            } else {
                lots.pop_back();
            }
        } else {
            let sign = if lot.signed_qty.0 > 0 { 1i64 } else { -1i64 };
            let left =
                i64::try_from(lot_abs - used).map_err(|_| BacktestError::ArithmeticOverflow)?;
            lot.signed_qty = SignedQty(sign * left);
        }
        take -= used;
    }
    Ok(())
}

/// Computes weighted average cost in ticks across all remaining open lots.
pub fn weighted_avg_cost(lots: &VecDeque<TaxLot>) -> Result<i128, BacktestError> {
    let mut cost_sum: i128 = 0;
    let mut qty_sum: i128 = 0;
    for lot in lots {
        let q = i128::from(lot.signed_qty.0).abs();
        let term = q
            .checked_mul(i128::from(lot.unit_cost.ticks()))
            .ok_or(BacktestError::ArithmeticOverflow)?;
        cost_sum = cost_sum
            .checked_add(term)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        qty_sum = qty_sum
            .checked_add(q)
            .ok_or(BacktestError::ArithmeticOverflow)?;
    }
    Ok(if qty_sum > 0 { cost_sum / qty_sum } else { 0 })
}

/// Realizes PnL closing `close_abs` ticks against `lots` in FIFO or LIFO order.
pub fn realize_lots(
    lots: &mut VecDeque<TaxLot>,
    old_is_long: bool,
    close_abs: i128,
    fill_price_ticks: i128,
    accounting: LotAccounting,
) -> Result<i128, BacktestError> {
    let front = matches!(accounting, LotAccounting::Fifo);
    let mut rem = close_abs;
    let mut realized: i128 = 0;
    while rem > 0 {
        let lot_opt = if front {
            lots.front_mut()
        } else {
            lots.back_mut()
        };
        let Some(lot) = lot_opt else {
            break;
        };
        let lot_abs = i128::from(lot.signed_qty.0).abs();
        let take = rem.min(lot_abs);
        let cost = i128::from(lot.unit_cost.ticks());
        let pnl_per_unit = if old_is_long {
            fill_price_ticks - cost
        } else {
            cost - fill_price_ticks
        };
        let delta = pnl_per_unit
            .checked_mul(take)
            .ok_or(BacktestError::ArithmeticOverflow)?
            / SCALE;
        realized = realized
            .checked_add(delta)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        if take == lot_abs {
            if front {
                lots.pop_front();
            } else {
                lots.pop_back();
            }
        } else {
            let sign = if lot.signed_qty.0 > 0 { 1i64 } else { -1i64 };
            let left =
                i64::try_from(lot_abs - take).map_err(|_| BacktestError::ArithmeticOverflow)?;
            lot.signed_qty = SignedQty(sign * left);
        }
        rem -= take;
    }
    Ok(realized)
}

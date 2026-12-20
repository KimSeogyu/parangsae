use parangsae_core::{Price, Qty, Side, SCALE};
use parangsae_sim::{round_against_trader, Cash};

use crate::types::{BacktestError, QuoteTick};

const BPS_I128: i128 = 10_000;

/// Slippage model evaluated strictly in integer `i128` fixed-point arithmetic.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SlippageModel {
    Zero,
    FixedBps(u32),
    /// Crosses the bid-ask spread (uses ask for buy, bid for sell).
    SpreadCrossing,
    /// Zipline-parity quadratic volume-share slippage:
    /// `impact_bps = impact_bps_at_full * (fill_qty / bar_volume)^2`.
    VolumeShareQuadratic {
        max_participation_bps: u32,
        impact_bps_at_full: u32,
    },
}

/// Commission model evaluated strictly in integer `i128` fixed-point arithmetic.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum CommissionModel {
    Zero,
    Bps {
        maker_bps: u32,
        taker_bps: u32,
    },
    PerShare {
        per_share_ticks: i64,
        min_fee_ticks: i64,
        max_fee_bps_of_notional: Option<u32>,
    },
    PerTrade {
        flat_ticks: i64,
    },
}

/// Explicit trading friction configuration. Intentionally does NOT implement `Default`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct FrictionConfig {
    pub slippage: SlippageModel,
    pub commission: CommissionModel,
}

impl FrictionConfig {
    pub const fn explicit_zero() -> Self {
        Self {
            slippage: SlippageModel::Zero,
            commission: CommissionModel::Zero,
        }
    }

    pub const fn fixed_bps(slippage_bps: u32, taker_fee_bps: u32) -> Self {
        Self {
            slippage: SlippageModel::FixedBps(slippage_bps),
            commission: CommissionModel::Bps {
                maker_bps: taker_fee_bps,
                taker_bps: taker_fee_bps,
            },
        }
    }
}

/// Computes slipped fill price and adverse slippage cash cost (`>= 0`).
/// Always rounds against the trader (`Buy` rounds UP, `Sell` rounds DOWN).
pub fn apply_slippage(
    model: SlippageModel,
    side: Side,
    raw_price: Price,
    fill_qty: Qty,
    bar_volume: Qty,
    quote: Option<&QuoteTick>,
) -> Result<(Price, Cash), BacktestError> {
    let raw = i128::from(raw_price.ticks());
    let qty = i128::from(fill_qty.ticks());

    let fill_ticks: i128 = match model {
        SlippageModel::Zero => raw,
        SlippageModel::FixedBps(bps) => {
            let num = raw
                .checked_mul(i128::from(bps))
                .ok_or(BacktestError::ArithmeticOverflow)?;
            let delta = round_against_trader(num, BPS_I128, true)?;
            match side {
                Side::Buy => raw
                    .checked_add(delta)
                    .ok_or(BacktestError::ArithmeticOverflow)?,
                Side::Sell => raw
                    .checked_sub(delta)
                    .ok_or(BacktestError::ArithmeticOverflow)?,
            }
        }
        SlippageModel::SpreadCrossing => match quote {
            Some(q) => match side {
                Side::Buy => i128::from(q.ask.ticks()).max(raw),
                Side::Sell => i128::from(q.bid.ticks()).min(raw),
            },
            None => raw,
        },
        SlippageModel::VolumeShareQuadratic {
            impact_bps_at_full, ..
        } => {
            let vol = i128::from(bar_volume.ticks());
            if vol <= 0 || impact_bps_at_full == 0 {
                raw
            } else {
                // ratio = qty / vol (clamped at 1)
                let q_eff = qty.min(vol);
                // price_delta = ceil(raw * impact_bps_at_full * q_eff^2 / (10_000 * vol^2))
                // Computed via intermediate fixed-point scaling to prevent i128 overflow:
                let share_bps = (q_eff
                    .checked_mul(BPS_I128)
                    .ok_or(BacktestError::ArithmeticOverflow)?
                    + vol
                    - 1)
                    / vol;
                let share_bps_sq = share_bps
                    .checked_mul(share_bps)
                    .ok_or(BacktestError::ArithmeticOverflow)?;
                let impact_num = raw
                    .checked_mul(i128::from(impact_bps_at_full))
                    .ok_or(BacktestError::ArithmeticOverflow)?;
                let delta_scaled = impact_num
                    .checked_mul(share_bps_sq)
                    .ok_or(BacktestError::ArithmeticOverflow)?;
                let denom = BPS_I128 * BPS_I128 * BPS_I128;
                let delta = round_against_trader(delta_scaled, denom, true)?;
                match side {
                    Side::Buy => raw
                        .checked_add(delta)
                        .ok_or(BacktestError::ArithmeticOverflow)?,
                    Side::Sell => raw
                        .checked_sub(delta)
                        .ok_or(BacktestError::ArithmeticOverflow)?,
                }
            }
        }
    };

    if fill_ticks <= 0 {
        return Err(BacktestError::InvalidOrder("non-positive slipped price"));
    }
    let fill_i64 = i64::try_from(fill_ticks).map_err(|_| BacktestError::ArithmeticOverflow)?;
    let fill_price = Price::from_ticks(fill_i64).map_err(|_| BacktestError::ArithmeticOverflow)?;

    let diff = match side {
        Side::Buy => fill_ticks
            .checked_sub(raw)
            .ok_or(BacktestError::ArithmeticOverflow)?,
        Side::Sell => raw
            .checked_sub(fill_ticks)
            .ok_or(BacktestError::ArithmeticOverflow)?,
    }
    .max(0);
    let cost_num = diff
        .checked_mul(qty)
        .ok_or(BacktestError::ArithmeticOverflow)?;
    let cost = round_against_trader(cost_num, SCALE, true)?;
    let cost_i64 = i64::try_from(cost).map_err(|_| BacktestError::ArithmeticOverflow)?;
    Ok((fill_price, Cash(cost_i64)))
}

/// Computes commission fee rounded upward against the trader (`>= 0`).
pub fn compute_commission(
    model: CommissionModel,
    fill_price: Price,
    fill_qty: Qty,
    is_maker: bool,
) -> Result<Cash, BacktestError> {
    if fill_qty.ticks() <= 0 {
        return Ok(Cash(0));
    }
    let notional_num = i128::from(fill_price.ticks())
        .checked_mul(i128::from(fill_qty.ticks()))
        .ok_or(BacktestError::ArithmeticOverflow)?;
    let notional_ticks = round_against_trader(notional_num, SCALE, true)?;

    let fee_ticks: i128 = match model {
        CommissionModel::Zero => 0,
        CommissionModel::Bps {
            maker_bps,
            taker_bps,
        } => {
            let bps = if is_maker { maker_bps } else { taker_bps };
            if bps == 0 {
                0
            } else {
                let num = notional_ticks
                    .checked_mul(i128::from(bps))
                    .ok_or(BacktestError::ArithmeticOverflow)?;
                round_against_trader(num, BPS_I128, true)?
            }
        }
        CommissionModel::PerShare {
            per_share_ticks,
            min_fee_ticks,
            max_fee_bps_of_notional,
        } => {
            if per_share_ticks < 0 || min_fee_ticks < 0 {
                return Err(BacktestError::InvalidConfig("negative per-share fee"));
            }
            let base_num = i128::from(fill_qty.ticks())
                .checked_mul(i128::from(per_share_ticks))
                .ok_or(BacktestError::ArithmeticOverflow)?;
            let mut fee = round_against_trader(base_num, SCALE, true)?;
            if fee < i128::from(min_fee_ticks) {
                fee = i128::from(min_fee_ticks);
            }
            if let Some(max_bps) = max_fee_bps_of_notional {
                let cap_num = notional_ticks
                    .checked_mul(i128::from(max_bps))
                    .ok_or(BacktestError::ArithmeticOverflow)?;
                let cap = round_against_trader(cap_num, BPS_I128, true)?;
                if fee > cap {
                    fee = cap;
                }
            }
            fee
        }
        CommissionModel::PerTrade { flat_ticks } => {
            if flat_ticks < 0 {
                return Err(BacktestError::InvalidConfig("negative flat fee"));
            }
            i128::from(flat_ticks)
        }
    };

    let fee_i64 = i64::try_from(fee_ticks).map_err(|_| BacktestError::ArithmeticOverflow)?;
    Ok(Cash(fee_i64))
}

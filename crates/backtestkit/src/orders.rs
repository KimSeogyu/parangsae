use parangsae_core::{Price, Qty, Side};
use parangsae_pit::SplitRatio;

use crate::types::{BacktestError, MarketBar, Order, OrderStatus, OrderType, TimeInForce};

const BPS_I128: i128 = 10_000;

/// Adaptive intrabar OHLC traversal order (NautilusTrader parity).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum BarOhlcPath {
    /// Bullish/flat bar (`close >= open`): `Open -> Low -> High -> Close`.
    OpenLowHighClose,
    /// Bearish bar (`close < open`): `Open -> High -> Low -> Close`.
    OpenHighLowClose,
}

impl BarOhlcPath {
    pub const fn from_bar(bar: &MarketBar) -> Self {
        if bar.close.ticks() >= bar.open.ticks() {
            Self::OpenLowHighClose
        } else {
            Self::OpenHighLowClose
        }
    }
}

/// Validates order lifecycle transitions (strict finite-state machine).
pub fn transition_status(from: OrderStatus, to: OrderStatus) -> Result<OrderStatus, BacktestError> {
    let allowed = matches!(
        (from, to),
        (OrderStatus::PendingNew, OrderStatus::Accepted)
            | (OrderStatus::PendingNew, OrderStatus::Rejected)
            | (OrderStatus::PendingNew, OrderStatus::Canceled)
            | (OrderStatus::Accepted, OrderStatus::PartiallyFilled)
            | (OrderStatus::Accepted, OrderStatus::Filled)
            | (OrderStatus::Accepted, OrderStatus::PendingCancel)
            | (OrderStatus::Accepted, OrderStatus::Canceled)
            | (OrderStatus::Accepted, OrderStatus::Replaced)
            | (OrderStatus::Accepted, OrderStatus::Expired)
            | (OrderStatus::PartiallyFilled, OrderStatus::PartiallyFilled)
            | (OrderStatus::PartiallyFilled, OrderStatus::Filled)
            | (OrderStatus::PartiallyFilled, OrderStatus::PendingCancel)
            | (OrderStatus::PartiallyFilled, OrderStatus::Canceled)
            | (OrderStatus::PartiallyFilled, OrderStatus::Replaced)
            | (OrderStatus::PartiallyFilled, OrderStatus::Expired)
            | (OrderStatus::PendingCancel, OrderStatus::Canceled)
            | (OrderStatus::PendingCancel, OrderStatus::Filled)
            | (OrderStatus::PendingCancel, OrderStatus::PartiallyFilled)
            | (OrderStatus::Replaced, OrderStatus::Accepted)
            | (OrderStatus::Replaced, OrderStatus::PartiallyFilled)
    );
    if allowed {
        Ok(to)
    } else {
        Err(BacktestError::InvalidTransition { from, to })
    }
}

/// Result of attempting to match one order against one market bar.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum MatchOutcome {
    Fill {
        qty: Qty,
        raw_price: Price,
        is_maker: bool,
    },
    NoFill {
        stop_triggered: bool,
    },
    Expired,
}

fn bar_fill_cap(bar_volume: Qty, remaining: Qty, max_participation_bps: Option<u32>) -> Qty {
    match max_participation_bps {
        None => remaining,
        Some(bps) => {
            let cap = i128::from(bar_volume.ticks()).saturating_mul(i128::from(bps)) / BPS_I128;
            let cap_i64 = i64::try_from(cap).unwrap_or(i64::MAX).max(0);
            Qty::from_ticks(remaining.ticks().min(cap_i64)).unwrap_or(Qty::ZERO)
        }
    }
}

/// Matches a working order against a single OHLCV bar.
///
/// Covers:
/// - halted / zero-volume bar deferral
/// - `Market`, `MarketOnOpen`, `MarketOnClose`
/// - `Limit` with favorable gap-through price improvement
/// - `Stop` with adverse gap-through fill at open
/// - `StopLimit` trigger + gap-past-limit no-fill
/// - `IOC` (expires unfilled residual) and `FOK` (all-or-nothing against bar cap)
/// - `DAY` (expires at bar end if unfilled) and `GTD(date)` (expires after `date`)
pub fn match_order_on_bar(
    order: &Order,
    bar: &MarketBar,
    max_participation_bps: Option<u32>,
) -> Result<MatchOutcome, BacktestError> {
    if bar.is_halted || bar.volume.ticks() <= 0 {
        return Ok(MatchOutcome::NoFill {
            stop_triggered: order.stop_triggered,
        });
    }
    if let TimeInForce::Gtd(exp) = order.tif {
        if bar.date > exp {
            return Ok(MatchOutcome::Expired);
        }
    }

    let remaining = order.remaining_qty()?;
    if remaining.ticks() <= 0 {
        return Ok(MatchOutcome::NoFill {
            stop_triggered: order.stop_triggered,
        });
    }
    let fillable = bar_fill_cap(bar.volume, remaining, max_participation_bps);
    if fillable.ticks() <= 0 {
        return Ok(match order.tif {
            TimeInForce::Ioc | TimeInForce::Fok | TimeInForce::Day => MatchOutcome::Expired,
            TimeInForce::Gtc | TimeInForce::Gtd(_) => MatchOutcome::NoFill {
                stop_triggered: order.stop_triggered,
            },
        });
    }
    if order.tif == TimeInForce::Fok && fillable.ticks() < remaining.ticks() {
        return Ok(MatchOutcome::Expired);
    }

    let open = bar.open.ticks();
    let high = bar.high.ticks();
    let low = bar.low.ticks();
    let close = bar.close.ticks();

    let (fill_raw, is_maker, stop_triggered) = match order.order_type {
        OrderType::Market | OrderType::MarketOnOpen => (Some(open), false, false),
        OrderType::MarketOnClose => (Some(close), false, false),
        OrderType::Limit(limit) => {
            let lim = limit.ticks();
            let px = match order.side {
                Side::Buy => {
                    if open <= lim {
                        Some(open) // favorable gap improvement
                    } else if low <= lim {
                        Some(lim)
                    } else {
                        None
                    }
                }
                Side::Sell => {
                    if open >= lim {
                        Some(open) // favorable gap improvement
                    } else if high >= lim {
                        Some(lim)
                    } else {
                        None
                    }
                }
            };
            (px, true, false)
        }
        OrderType::Stop(stop) => {
            let stp = stop.ticks();
            let px = match order.side {
                Side::Buy => {
                    if open >= stp {
                        Some(open) // adverse gap-through fill
                    } else if high >= stp {
                        Some(stp)
                    } else {
                        None
                    }
                }
                Side::Sell => {
                    if open <= stp {
                        Some(open) // adverse gap-through fill
                    } else if low <= stp {
                        Some(stp)
                    } else {
                        None
                    }
                }
            };
            (px, false, px.is_some())
        }
        OrderType::StopLimit { stop, limit } => {
            let stp = stop.ticks();
            let lim = limit.ticks();
            let triggered_now = order.stop_triggered
                || match order.side {
                    Side::Buy => high >= stp,
                    Side::Sell => low <= stp,
                };
            if !triggered_now {
                (None, false, false)
            } else {
                // If already triggered before this bar, act like a resting limit order.
                // If newly triggered on this bar, verify price did not gap past limit.
                let px = match order.side {
                    Side::Buy => {
                        if order.stop_triggered || open >= stp {
                            if open <= lim {
                                Some(open)
                            } else if low <= lim {
                                Some(lim)
                            } else {
                                None
                            }
                        } else if stp <= lim {
                            Some(stp)
                        } else {
                            None
                        }
                    }
                    Side::Sell => {
                        if order.stop_triggered || open <= stp {
                            if open >= lim {
                                Some(open)
                            } else if high >= lim {
                                Some(lim)
                            } else {
                                None
                            }
                        } else if stp >= lim {
                            Some(stp)
                        } else {
                            None
                        }
                    }
                };
                (px, false, true)
            }
        }
    };

    match fill_raw {
        Some(px_ticks) => {
            let raw_price =
                Price::from_ticks(px_ticks).map_err(|_| BacktestError::InvalidOrder("bad fill"))?;
            Ok(MatchOutcome::Fill {
                qty: fillable,
                raw_price,
                is_maker,
            })
        }
        None => Ok(match order.tif {
            TimeInForce::Day | TimeInForce::Ioc | TimeInForce::Fok => MatchOutcome::Expired,
            TimeInForce::Gtc | TimeInForce::Gtd(_) => MatchOutcome::NoFill { stop_triggered },
        }),
    }
}

/// Evaluates whether a bracket `(stop_order, limit_order)` triggers stop or take-profit first
/// using the adaptive intrabar OHLC path when both touch inside the same bar.
pub fn bracket_first_hit(
    entry_side: Side,
    stop_price: Price,
    take_profit_price: Price,
    bar: &MarketBar,
) -> Option<OrderType> {
    let path = BarOhlcPath::from_bar(bar);
    let o = bar.open.ticks();
    let h = bar.high.ticks();
    let l = bar.low.ticks();
    let c = bar.close.ticks();
    let stp = stop_price.ticks();
    let tp = take_profit_price.ticks();

    let stop_hit = |px: i64| match entry_side {
        Side::Buy => px <= stp,
        Side::Sell => px >= stp,
    };
    let tp_hit = |px: i64| match entry_side {
        Side::Buy => px >= tp,
        Side::Sell => px <= tp,
    };

    let points = match path {
        BarOhlcPath::OpenLowHighClose => [o, l, h, c],
        BarOhlcPath::OpenHighLowClose => [o, h, l, c],
    };

    for px in points {
        // Conservative tie-break: check stop before take-profit at same touch point.
        if stop_hit(px) {
            return Some(OrderType::Stop(stop_price));
        }
        if tp_hit(px) {
            return Some(OrderType::Limit(take_profit_price));
        }
    }
    None
}

/// Adjusts a resting working order's quantity and price(s) for a corporate stock split.
///
/// Quantity scales by `ratio` (truncating toward zero); prices scale inversely by `1/ratio`.
pub fn adjust_resting_order_for_split(
    order: &mut Order,
    ratio: SplitRatio,
) -> Result<(), BacktestError> {
    let num = i128::from(ratio.numerator());
    let den = i128::from(ratio.denominator());

    let scale_qty = |q: Qty| -> Result<Qty, BacktestError> {
        let v = i128::from(q.ticks())
            .checked_mul(num)
            .ok_or(BacktestError::ArithmeticOverflow)?
            / den;
        let vi = i64::try_from(v).map_err(|_| BacktestError::ArithmeticOverflow)?;
        Qty::from_ticks(vi).map_err(|_| BacktestError::ArithmeticOverflow)
    };

    let scale_price = |p: Price| -> Result<Price, BacktestError> {
        let v = i128::from(p.ticks())
            .checked_mul(den)
            .ok_or(BacktestError::ArithmeticOverflow)?
            / num;
        let vi = i64::try_from(v.max(1)).map_err(|_| BacktestError::ArithmeticOverflow)?;
        Price::from_ticks(vi).map_err(|_| BacktestError::ArithmeticOverflow)
    };

    order.qty = scale_qty(order.qty)?;
    order.filled_qty = scale_qty(order.filled_qty)?;
    order.order_type = match order.order_type {
        OrderType::Market => OrderType::Market,
        OrderType::MarketOnOpen => OrderType::MarketOnOpen,
        OrderType::MarketOnClose => OrderType::MarketOnClose,
        OrderType::Limit(p) => OrderType::Limit(scale_price(p)?),
        OrderType::Stop(p) => OrderType::Stop(scale_price(p)?),
        OrderType::StopLimit { stop, limit } => OrderType::StopLimit {
            stop: scale_price(stop)?,
            limit: scale_price(limit)?,
        },
    };
    Ok(())
}

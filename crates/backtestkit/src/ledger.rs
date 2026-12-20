use std::collections::{BTreeMap, VecDeque};

use parangsae_core::{Price, Qty, Side, Symbol, UtcDate, SCALE};
use parangsae_sim::{round_against_trader, Cash};

use crate::rational::Rational128;
use crate::types::{BacktestError, FillRecord, SignedQty};

/// Tax-lot cost-basis accounting method.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum LotAccounting {
    AverageCost,
    Fifo,
    Lifo,
}

/// Trade settlement cycle.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SettlementRule {
    T0,
    T1,
    T2,
}

impl SettlementRule {
    pub const fn calendar_days(self) -> i64 {
        match self {
            Self::T0 => 0,
            Self::T1 => 1,
            Self::T2 => 2,
        }
    }
}

/// One open tax lot (used by FIFO/LIFO accounting).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct TaxLot {
    /// Positive for long lots, negative for short lots.
    pub signed_qty: SignedQty,
    pub unit_cost: Price,
    pub open_date: UtcDate,
}

/// Pending unsettled sale proceeds or dividend cash bucket.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct UnsettledBucket {
    pub settle_date: UtcDate,
    pub amount: Cash,
}

/// Per-symbol position and cost-basis state.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PositionState {
    pub qty: SignedQty,
    /// Exact average cost in ticks (`10^8` scale) for AverageCost mode.
    pub avg_cost_ticks: i128,
    pub lots: VecDeque<TaxLot>,
    pub realized_pnl: Cash,
}

impl PositionState {
    pub fn flat() -> Self {
        Self {
            qty: SignedQty::ZERO,
            avg_cost_ticks: 0,
            lots: VecDeque::new(),
            realized_pnl: Cash(0),
        }
    }

    pub fn avg_entry_price(&self) -> i128 {
        self.avg_cost_ticks
    }
}

/// Exact multi-asset portfolio ledger paired with an independent `Rational128` shadow oracle.
#[derive(Clone, Debug)]
pub struct PortfolioLedger {
    pub initial_cash: Cash,
    pub settled_cash: Cash,
    pub unsettled_buckets: Vec<UnsettledBucket>,
    pub positions: BTreeMap<Symbol, PositionState>,
    pub total_fees: Cash,
    pub total_slippage: Cash,
    pub total_dividends: Cash,
    pub total_borrow_fees: Cash,
    pub total_margin_interest: Cash,
    pub total_cash_credit: Cash,
    pub total_short_rebate: Cash,
    pub total_cash_in_lieu: Cash,
    pub lot_accounting: LotAccounting,
    pub settlement: SettlementRule,
    pub enforce_cash_account: bool,
    shadow_cash: Rational128,
    shadow_total_cash_flows: Rational128,
}

impl PortfolioLedger {
    pub fn new(
        initial_cash: Cash,
        lot_accounting: LotAccounting,
        settlement: SettlementRule,
        enforce_cash_account: bool,
    ) -> Result<Self, BacktestError> {
        let shadow_init = Rational128::from_ticks(i128::from(initial_cash.0))?;
        Ok(Self {
            initial_cash,
            settled_cash: initial_cash,
            unsettled_buckets: Vec::new(),
            positions: BTreeMap::new(),
            total_fees: Cash(0),
            total_slippage: Cash(0),
            total_dividends: Cash(0),
            total_borrow_fees: Cash(0),
            total_margin_interest: Cash(0),
            total_cash_credit: Cash(0),
            total_short_rebate: Cash(0),
            total_cash_in_lieu: Cash(0),
            lot_accounting,
            settlement,
            enforce_cash_account,
            shadow_cash: shadow_init,
            shadow_total_cash_flows: Rational128::ZERO,
        })
    }

    pub fn unsettled_cash(&self) -> Result<Cash, BacktestError> {
        let mut sum: i128 = 0;
        for b in &self.unsettled_buckets {
            sum = sum
                .checked_add(i128::from(b.amount.0))
                .ok_or(BacktestError::ArithmeticOverflow)?;
        }
        i64::try_from(sum)
            .map(Cash)
            .map_err(|_| BacktestError::ArithmeticOverflow)
    }

    pub fn total_cash(&self) -> Result<Cash, BacktestError> {
        let unsettled = self.unsettled_cash()?;
        self.settled_cash
            .0
            .checked_add(unsettled.0)
            .map(Cash)
            .ok_or(BacktestError::ArithmeticOverflow)
    }

    pub fn position_qty(&self, symbol: &Symbol) -> SignedQty {
        self.positions
            .get(symbol)
            .map(|p| p.qty)
            .unwrap_or(SignedQty::ZERO)
    }

    pub fn total_realized_pnl(&self) -> Result<Cash, BacktestError> {
        let mut sum: i128 = 0;
        for p in self.positions.values() {
            sum = sum
                .checked_add(i128::from(p.realized_pnl.0))
                .ok_or(BacktestError::ArithmeticOverflow)?;
        }
        i64::try_from(sum)
            .map(Cash)
            .map_err(|_| BacktestError::ArithmeticOverflow)
    }

    /// Settles all unsettled buckets with `settle_date <= date`.
    pub fn settle_due(&mut self, date: UtcDate) -> Result<Cash, BacktestError> {
        let mut settled_now: i128 = 0;
        let mut remaining = Vec::with_capacity(self.unsettled_buckets.len());
        for b in self.unsettled_buckets.drain(..) {
            if b.settle_date <= date {
                settled_now = settled_now
                    .checked_add(i128::from(b.amount.0))
                    .ok_or(BacktestError::ArithmeticOverflow)?;
            } else {
                remaining.push(b);
            }
        }
        self.unsettled_buckets = remaining;
        let new_settled = i128::from(self.settled_cash.0)
            .checked_add(settled_now)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        self.settled_cash =
            Cash(i64::try_from(new_settled).map_err(|_| BacktestError::ArithmeticOverflow)?);
        Ok(Cash(
            i64::try_from(settled_now).map_err(|_| BacktestError::ArithmeticOverflow)?,
        ))
    }

    /// Checks whether a cash-account buy is funded by `settled_cash` (anti-freeriding / GFV guard).
    pub fn check_cash_account_buy(&self, notional: Cash, fee: Cash) -> Result<(), BacktestError> {
        if !self.enforce_cash_account {
            return Ok(());
        }
        let needed = i128::from(notional.0)
            .checked_add(i128::from(fee.0))
            .ok_or(BacktestError::ArithmeticOverflow)?;
        if i128::from(self.settled_cash.0) < needed {
            return Err(BacktestError::InsufficientSettledCash);
        }
        Ok(())
    }

    /// Applies an executed fill atomically to cash, lots, realized PnL, fees, and shadow oracle.
    pub fn apply_fill(&mut self, fill: &FillRecord) -> Result<(), BacktestError> {
        let signed_delta = SignedQty::from_side_qty(fill.side, fill.qty)?;
        let notional_num = i128::from(fill.fill_price.ticks())
            .checked_mul(i128::from(fill.qty.ticks()))
            .ok_or(BacktestError::ArithmeticOverflow)?;
        let notional_ticks =
            round_against_trader(notional_num, SCALE, matches!(fill.side, Side::Buy))?;
        let fee_ticks = i128::from(fill.fee.0);

        if fill.side == Side::Buy {
            let cash_needed =
                Cash(i64::try_from(notional_ticks).map_err(|_| BacktestError::ArithmeticOverflow)?);
            self.check_cash_account_buy(cash_needed, fill.fee)?;
        }

        // Exact cash delta in integer ticks and Rational128 shadow oracle.
        let (cash_delta_ticks, shadow_delta) = match fill.side {
            Side::Buy => {
                let d = -(notional_ticks
                    .checked_add(fee_ticks)
                    .ok_or(BacktestError::ArithmeticOverflow)?);
                let exact_notional = Rational128::from_ticks(i128::from(fill.fill_price.ticks()))?
                    .checked_mul(Rational128::from_ticks(i128::from(fill.qty.ticks()))?)?;
                let exact_fee = Rational128::from_ticks(fee_ticks)?;
                (
                    d,
                    exact_notional
                        .checked_add(exact_fee)?
                        .checked_mul(Rational128::from_int(-1))?,
                )
            }
            Side::Sell => {
                let d = notional_ticks
                    .checked_sub(fee_ticks)
                    .ok_or(BacktestError::ArithmeticOverflow)?;
                let exact_notional = Rational128::from_ticks(i128::from(fill.fill_price.ticks()))?
                    .checked_mul(Rational128::from_ticks(i128::from(fill.qty.ticks()))?)?;
                let exact_fee = Rational128::from_ticks(fee_ticks)?;
                (d, exact_notional.checked_sub(exact_fee)?)
            }
        };

        let settle_days = self.settlement.calendar_days();
        if fill.side == Side::Sell && settle_days > 0 {
            let settle_date = fill
                .date
                .add_days(settle_days)
                .ok_or(BacktestError::ArithmeticOverflow)?;
            let bucket_amt =
                i64::try_from(cash_delta_ticks).map_err(|_| BacktestError::ArithmeticOverflow)?;
            self.unsettled_buckets.push(UnsettledBucket {
                settle_date,
                amount: Cash(bucket_amt),
            });
        } else {
            let next = i128::from(self.settled_cash.0)
                .checked_add(cash_delta_ticks)
                .ok_or(BacktestError::ArithmeticOverflow)?;
            self.settled_cash =
                Cash(i64::try_from(next).map_err(|_| BacktestError::ArithmeticOverflow)?);
        }

        self.shadow_cash = self.shadow_cash.checked_add(shadow_delta)?;
        self.shadow_total_cash_flows = self.shadow_total_cash_flows.checked_add(shadow_delta)?;

        // Update fee and slippage totals.
        self.total_fees = Cash(
            self.total_fees
                .0
                .checked_add(fill.fee.0)
                .ok_or(BacktestError::ArithmeticOverflow)?,
        );
        self.total_slippage = Cash(
            self.total_slippage
                .0
                .checked_add(fill.slippage_cost.0)
                .ok_or(BacktestError::ArithmeticOverflow)?,
        );

        // Update position and realized PnL according to LotAccounting.
        let pos = self
            .positions
            .entry(fill.symbol.clone())
            .or_insert_with(PositionState::flat);
        Self::update_position_and_lots(
            pos,
            signed_delta,
            fill.fill_price,
            fill.date,
            self.lot_accounting,
        )?;
        Ok(())
    }

    fn update_position_and_lots(
        pos: &mut PositionState,
        delta: SignedQty,
        fill_price: Price,
        date: UtcDate,
        accounting: LotAccounting,
    ) -> Result<(), BacktestError> {
        let old_q = i128::from(pos.qty.0);
        let d_q = i128::from(delta.0);
        let new_q = old_q
            .checked_add(d_q)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        let px = i128::from(fill_price.ticks());

        let same_dir = old_q == 0 || (old_q > 0 && d_q > 0) || (old_q < 0 && d_q < 0);
        if same_dir {
            let old_abs = old_q.abs();
            let d_abs = d_q.abs();
            let total_abs = old_abs + d_abs;
            pos.avg_cost_ticks = (old_abs
                .checked_mul(pos.avg_cost_ticks)
                .and_then(|a| d_abs.checked_mul(px).and_then(|b| a.checked_add(b)))
                .ok_or(BacktestError::ArithmeticOverflow)?)
                / total_abs;
            pos.lots.push_back(TaxLot {
                signed_qty: delta,
                unit_cost: fill_price,
                open_date: date,
            });
            pos.qty =
                SignedQty(i64::try_from(new_q).map_err(|_| BacktestError::ArithmeticOverflow)?);
            return Ok(());
        }

        // Closing part or all of existing position (and possibly flipping).
        let close_abs = old_q.abs().min(d_q.abs());
        let mut realized_delta: i128 = 0;

        match accounting {
            LotAccounting::AverageCost => {
                let pnl_per_unit = if old_q > 0 {
                    px - pos.avg_cost_ticks
                } else {
                    pos.avg_cost_ticks - px
                };
                realized_delta = pnl_per_unit
                    .checked_mul(close_abs)
                    .ok_or(BacktestError::ArithmeticOverflow)?
                    / SCALE;
                // Maintain lots roughly consistent by consuming FIFO.
                Self::consume_lots(&mut pos.lots, close_abs, accounting)?;
            }
            LotAccounting::Fifo | LotAccounting::Lifo => {
                let mut rem = close_abs;
                while rem > 0 {
                    let front = matches!(accounting, LotAccounting::Fifo);
                    let lot_opt = if front {
                        pos.lots.front_mut()
                    } else {
                        pos.lots.back_mut()
                    };
                    let Some(lot) = lot_opt else {
                        break;
                    };
                    let lot_abs = i128::from(lot.signed_qty.0).abs();
                    let take = rem.min(lot_abs);
                    let cost = i128::from(lot.unit_cost.ticks());
                    let pnl_per_unit = if old_q > 0 { px - cost } else { cost - px };
                    realized_delta = realized_delta
                        .checked_add(
                            pnl_per_unit
                                .checked_mul(take)
                                .ok_or(BacktestError::ArithmeticOverflow)?
                                / SCALE,
                        )
                        .ok_or(BacktestError::ArithmeticOverflow)?;
                    if take == lot_abs {
                        if front {
                            pos.lots.pop_front();
                        } else {
                            pos.lots.pop_back();
                        }
                    } else {
                        let sign = if lot.signed_qty.0 > 0 { 1i64 } else { -1i64 };
                        let left = i64::try_from(lot_abs - take)
                            .map_err(|_| BacktestError::ArithmeticOverflow)?;
                        lot.signed_qty = SignedQty(sign * left);
                    }
                    rem -= take;
                }
            }
        }

        let new_realized = i128::from(pos.realized_pnl.0)
            .checked_add(realized_delta)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        pos.realized_pnl =
            Cash(i64::try_from(new_realized).map_err(|_| BacktestError::ArithmeticOverflow)?);

        if new_q == 0 {
            pos.avg_cost_ticks = 0;
            pos.lots.clear();
        } else if (old_q > 0 && new_q < 0) || (old_q < 0 && new_q > 0) {
            // Position flipped: residual opens a new lot at fill_price.
            let residual = i64::try_from(new_q).map_err(|_| BacktestError::ArithmeticOverflow)?;
            pos.avg_cost_ticks = px;
            pos.lots.clear();
            pos.lots.push_back(TaxLot {
                signed_qty: SignedQty(residual),
                unit_cost: fill_price,
                open_date: date,
            });
        } else if !matches!(accounting, LotAccounting::AverageCost) {
            // Recompute weighted avg cost from remaining lots.
            let mut cost_sum: i128 = 0;
            let mut qty_sum: i128 = 0;
            for lot in &pos.lots {
                let q = i128::from(lot.signed_qty.0).abs();
                cost_sum = cost_sum
                    .checked_add(q * i128::from(lot.unit_cost.ticks()))
                    .ok_or(BacktestError::ArithmeticOverflow)?;
                qty_sum += q;
            }
            pos.avg_cost_ticks = if qty_sum > 0 { cost_sum / qty_sum } else { 0 };
        }

        pos.qty = SignedQty(i64::try_from(new_q).map_err(|_| BacktestError::ArithmeticOverflow)?);
        Ok(())
    }

    fn consume_lots(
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

    /// Credits or debits cash directly (for dividends, borrow fees, interest, cash-in-lieu).
    pub fn apply_cash_delta(
        &mut self,
        delta: Cash,
        settle_date: Option<UtcDate>,
    ) -> Result<(), BacktestError> {
        if let Some(d) = settle_date {
            self.unsettled_buckets.push(UnsettledBucket {
                settle_date: d,
                amount: delta,
            });
        } else {
            let next = i128::from(self.settled_cash.0)
                .checked_add(i128::from(delta.0))
                .ok_or(BacktestError::ArithmeticOverflow)?;
            self.settled_cash =
                Cash(i64::try_from(next).map_err(|_| BacktestError::ArithmeticOverflow)?);
        }
        let exact = Rational128::from_ticks(i128::from(delta.0))?;
        self.shadow_cash = self.shadow_cash.checked_add(exact)?;
        self.shadow_total_cash_flows = self.shadow_total_cash_flows.checked_add(exact)?;
        Ok(())
    }

    /// Computes total mark-to-market equity (`total_cash + sum(pos_qty * mark_price)`).
    pub fn mark_equity(&self, marks: &BTreeMap<Symbol, Price>) -> Result<Cash, BacktestError> {
        let mut eq = i128::from(self.total_cash()?.0);
        for (sym, pos) in &self.positions {
            if pos.qty.is_zero() {
                continue;
            }
            let mark = marks
                .get(sym)
                .ok_or_else(|| BacktestError::UnknownInstrument(sym.clone()))?;
            let mv = i128::from(pos.qty.0)
                .checked_mul(i128::from(mark.ticks()))
                .ok_or(BacktestError::ArithmeticOverflow)?
                / SCALE;
            eq = eq
                .checked_add(mv)
                .ok_or(BacktestError::ArithmeticOverflow)?;
        }
        i64::try_from(eq)
            .map(Cash)
            .map_err(|_| BacktestError::ArithmeticOverflow)
    }

    /// Computes gross market value across all open positions.
    pub fn gross_market_value(
        &self,
        marks: &BTreeMap<Symbol, Price>,
    ) -> Result<Cash, BacktestError> {
        let mut gmv: i128 = 0;
        for (sym, pos) in &self.positions {
            if pos.qty.is_zero() {
                continue;
            }
            let mark = marks
                .get(sym)
                .ok_or_else(|| BacktestError::UnknownInstrument(sym.clone()))?;
            let mv = i128::from(pos.qty.0)
                .abs()
                .checked_mul(i128::from(mark.ticks()))
                .ok_or(BacktestError::ArithmeticOverflow)?
                / SCALE;
            gmv = gmv
                .checked_add(mv)
                .ok_or(BacktestError::ArithmeticOverflow)?;
        }
        i64::try_from(gmv)
            .map(Cash)
            .map_err(|_| BacktestError::ArithmeticOverflow)
    }

    /// Verifies fixed-point `total_cash` agrees with the independent `Rational128`
    /// shadow cash oracle within `max_drift_ticks` (rounding tolerance from fills).
    pub fn assert_shadow_cash_conservation(
        &self,
        max_drift_ticks: i128,
    ) -> Result<i128, BacktestError> {
        let actual = i128::from(self.total_cash()?.0);
        let expected = self.shadow_cash.to_ticks_trunc()?;
        let drift = (actual - expected).abs();
        if drift > max_drift_ticks {
            return Err(BacktestError::ConservationViolation {
                expected_ticks: expected,
                actual_ticks: actual,
            });
        }
        Ok(drift)
    }

    /// Exact helper returning the independent shadow oracle cash ticks.
    pub fn shadow_cash_ticks(&self) -> Result<i128, BacktestError> {
        self.shadow_cash.to_ticks_trunc()
    }

    /// Helper computing a lot-consistent sell-side notional cap using `Qty`.
    pub fn abs_position_qty(&self, symbol: &Symbol) -> Result<Qty, BacktestError> {
        self.position_qty(symbol).abs_qty()
    }
}

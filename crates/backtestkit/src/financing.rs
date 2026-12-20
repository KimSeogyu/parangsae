use std::collections::BTreeMap;

use parangsae_core::{Price, Qty, Side, Symbol, UtcDate, BPS_I128, SCALE};
use parangsae_sim::{round_against_trader, Cash};

use crate::ledger::PortfolioLedger;
use crate::types::{BacktestError, FinancingRecord, InstrumentConfig, SignedQty};

/// Account margin and cash-interest regime.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum AccountRegime {
    /// Fully funded cash account: zero leverage, zero cash credit, zero short rebate.
    CashZeroRebate,
    /// RegT-style margin account with explicit annual financing rates.
    IbkrProMargin {
        initial_margin_bps: u32,
        maintenance_margin_bps: u32,
        margin_debit_bps_annual: u32,
        cash_credit_bps_annual: u32,
        short_rebate_bps_annual: u32,
        day_count: u32,
    },
}

impl AccountRegime {
    pub const fn reg_t_standard(
        margin_debit_bps_annual: u32,
        cash_credit_bps_annual: u32,
        short_rebate_bps_annual: u32,
    ) -> Self {
        Self::IbkrProMargin {
            initial_margin_bps: 5_000,     // 50%
            maintenance_margin_bps: 2_500, // 25%
            margin_debit_bps_annual,
            cash_credit_bps_annual,
            short_rebate_bps_annual,
            day_count: 360,
        }
    }
}

/// Returns true iff executing `(side, qty)` strictly reduces or closes an existing position.
pub fn is_risk_reducing(current_pos: SignedQty, side: Side, qty: Qty) -> bool {
    let q = qty.ticks();
    if q <= 0 {
        return false;
    }
    match (current_pos.0, side) {
        (pos, Side::Sell) if pos > 0 => q <= pos,
        (pos, Side::Buy) if pos < 0 => q <= pos.saturating_abs(),
        _ => false,
    }
}

/// HTB (hard-to-borrow) locate gate.
///
/// Blocks NEW short opens or increases exceeding `available_short_locate`, while
/// **NEVER blocking buy-to-cover exits**.
pub fn check_htb_locate(
    inst: &InstrumentConfig,
    current_pos: SignedQty,
    side: Side,
    qty: Qty,
) -> Result<(), BacktestError> {
    if side == Side::Buy || !inst.is_htb {
        return Ok(());
    }
    let current = i128::from(current_pos.0);
    let sell = i128::from(qty.ticks());
    let projected = current - sell;
    if projected >= 0 {
        return Ok(());
    }
    let existing_short = (-current).max(0);
    let new_short_added = (-projected) - existing_short;
    if new_short_added > i128::from(inst.available_short_locate.ticks()) {
        Err(BacktestError::HtbLocateExceeded)
    } else {
        Ok(())
    }
}

/// Initial margin admission check.
///
/// Risk-reducing orders are always permitted even when account equity is below
/// the initial margin requirement.
pub fn check_initial_margin(
    regime: AccountRegime,
    ledger: &PortfolioLedger,
    marks: &BTreeMap<Symbol, Price>,
    symbol: &Symbol,
    side: Side,
    qty: Qty,
    price: Price,
) -> Result<(), BacktestError> {
    let current_pos = ledger.position_qty(symbol);
    if is_risk_reducing(current_pos, side, qty) {
        return Ok(());
    }
    let AccountRegime::IbkrProMargin {
        initial_margin_bps, ..
    } = regime
    else {
        return Ok(());
    };
    let equity = i128::from(ledger.mark_equity(marks)?.0);
    let existing_gmv = i128::from(ledger.gross_market_value(marks)?.0);
    let delta_notional = i128::from(qty.ticks())
        .checked_mul(i128::from(price.ticks()))
        .ok_or(BacktestError::ArithmeticOverflow)?
        / SCALE;
    let projected_gmv = existing_gmv
        .checked_add(delta_notional)
        .ok_or(BacktestError::ArithmeticOverflow)?;
    let required = projected_gmv
        .checked_mul(i128::from(initial_margin_bps))
        .ok_or(BacktestError::ArithmeticOverflow)?
        / BPS_I128;
    if equity < required {
        Err(BacktestError::InsufficientMargin)
    } else {
        Ok(())
    }
}

/// Returns `(is_compliant, equity, maintenance_required)`.
pub fn check_maintenance_margin(
    regime: AccountRegime,
    ledger: &PortfolioLedger,
    marks: &BTreeMap<Symbol, Price>,
) -> Result<(bool, Cash, Cash), BacktestError> {
    let equity = ledger.mark_equity(marks)?;
    let AccountRegime::IbkrProMargin {
        maintenance_margin_bps,
        ..
    } = regime
    else {
        return Ok((true, equity, Cash(0)));
    };
    let gmv = i128::from(ledger.gross_market_value(marks)?.0);
    let req = round_against_trader(
        gmv.checked_mul(i128::from(maintenance_margin_bps))
            .ok_or(BacktestError::ArithmeticOverflow)?,
        BPS_I128,
        true,
    )?;
    let req_cash = Cash(i64::try_from(req).map_err(|_| BacktestError::ArithmeticOverflow)?);
    Ok((equity.0 >= req_cash.0, equity, req_cash))
}

/// Accrues multi-calendar-day short borrow fees, margin debit interest, cash credit,
/// and short-proceeds rebate. Always rounds charges against the trader and credits
/// conservatively toward zero.
pub fn accrue_daily_financing(
    date: UtcDate,
    days_accrued: u32,
    regime: AccountRegime,
    ledger: &mut PortfolioLedger,
    instruments: &BTreeMap<Symbol, InstrumentConfig>,
    marks: &BTreeMap<Symbol, Price>,
) -> Result<FinancingRecord, BacktestError> {
    if days_accrued == 0 {
        return Ok(FinancingRecord {
            date,
            days_accrued: 0,
            borrow_fee: Cash(0),
            margin_interest: Cash(0),
            cash_credit: Cash(0),
            short_rebate: Cash(0),
        });
    }
    let days = i128::from(days_accrued);
    let day_count = match regime {
        AccountRegime::CashZeroRebate => 360i128,
        AccountRegime::IbkrProMargin { day_count, .. } => i128::from(day_count.max(1)),
    };

    // Short borrow fees apply on short positions whenever borrow_rate_bps_annual > 0.
    let mut borrow_total: i128 = 0;
    let mut short_proceeds: i128 = 0;
    for (sym, pos) in &ledger.positions {
        if !pos.qty.is_short() {
            continue;
        }
        let Some(mark) = marks.get(sym) else {
            continue;
        };
        let short_mv = i128::from(pos.qty.0)
            .abs()
            .checked_mul(i128::from(mark.ticks()))
            .ok_or(BacktestError::ArithmeticOverflow)?
            / SCALE;
        short_proceeds = short_proceeds
            .checked_add(short_mv)
            .ok_or(BacktestError::ArithmeticOverflow)?;
        if let Some(inst) = instruments.get(sym) {
            if inst.borrow_rate_bps_annual > 0 {
                let num = short_mv
                    .checked_mul(i128::from(inst.borrow_rate_bps_annual))
                    .and_then(|v| v.checked_mul(days))
                    .ok_or(BacktestError::ArithmeticOverflow)?;
                let fee = round_against_trader(num, BPS_I128 * day_count, true)?;
                borrow_total = borrow_total
                    .checked_add(fee)
                    .ok_or(BacktestError::ArithmeticOverflow)?;
            }
        }
    }

    let mut margin_interest: i128 = 0;
    let mut cash_credit: i128 = 0;
    let mut short_rebate: i128 = 0;

    if let AccountRegime::IbkrProMargin {
        margin_debit_bps_annual,
        cash_credit_bps_annual,
        short_rebate_bps_annual,
        ..
    } = regime
    {
        let settled = i128::from(ledger.settled_cash.0);
        // Margin debit occurs on negative cash balance (free cash excludes short proceeds).
        if settled < 0 && margin_debit_bps_annual > 0 {
            let num = (-settled)
                .checked_mul(i128::from(margin_debit_bps_annual))
                .and_then(|v| v.checked_mul(days))
                .ok_or(BacktestError::ArithmeticOverflow)?;
            margin_interest = round_against_trader(num, BPS_I128 * day_count, true)?;
        }
        // Free cash credit only on cash above short proceeds.
        let free_cash = (settled - short_proceeds).max(0);
        if free_cash > 0 && cash_credit_bps_annual > 0 {
            let num = free_cash
                .checked_mul(i128::from(cash_credit_bps_annual))
                .and_then(|v| v.checked_mul(days))
                .ok_or(BacktestError::ArithmeticOverflow)?;
            cash_credit = num / (BPS_I128 * day_count);
        }
        if short_proceeds > 0 && short_rebate_bps_annual > 0 {
            let num = short_proceeds
                .checked_mul(i128::from(short_rebate_bps_annual))
                .and_then(|v| v.checked_mul(days))
                .ok_or(BacktestError::ArithmeticOverflow)?;
            short_rebate = num / (BPS_I128 * day_count);
        }
    }

    let net_delta = cash_credit + short_rebate - borrow_total - margin_interest;
    let net_cash = Cash(i64::try_from(net_delta).map_err(|_| BacktestError::ArithmeticOverflow)?);
    if net_cash.0 != 0 {
        ledger.apply_cash_delta(net_cash, None)?;
    }

    let borrow_fee =
        Cash(i64::try_from(borrow_total).map_err(|_| BacktestError::ArithmeticOverflow)?);
    let margin_interest_cash =
        Cash(i64::try_from(margin_interest).map_err(|_| BacktestError::ArithmeticOverflow)?);
    let cash_credit_cash =
        Cash(i64::try_from(cash_credit).map_err(|_| BacktestError::ArithmeticOverflow)?);
    let short_rebate_cash =
        Cash(i64::try_from(short_rebate).map_err(|_| BacktestError::ArithmeticOverflow)?);

    ledger.total_borrow_fees = Cash(
        ledger
            .total_borrow_fees
            .0
            .checked_add(borrow_fee.0)
            .ok_or(BacktestError::ArithmeticOverflow)?,
    );
    ledger.total_margin_interest = Cash(
        ledger
            .total_margin_interest
            .0
            .checked_add(margin_interest_cash.0)
            .ok_or(BacktestError::ArithmeticOverflow)?,
    );
    ledger.total_cash_credit = Cash(
        ledger
            .total_cash_credit
            .0
            .checked_add(cash_credit_cash.0)
            .ok_or(BacktestError::ArithmeticOverflow)?,
    );
    ledger.total_short_rebate = Cash(
        ledger
            .total_short_rebate
            .0
            .checked_add(short_rebate_cash.0)
            .ok_or(BacktestError::ArithmeticOverflow)?,
    );

    Ok(FinancingRecord {
        date,
        days_accrued,
        borrow_fee,
        margin_interest: margin_interest_cash,
        cash_credit: cash_credit_cash,
        short_rebate: short_rebate_cash,
    })
}
